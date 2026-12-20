package meta

import (
	"strings"
	"testing"
)

func TestEncodeDecodeRoundtrip(t *testing.T) {
	m := Meta{
		Version: Version,
		Project: "/home/u/proj",
		Mounts: []Mount{
			{Src: "/home/u/proj", Mode: "rw"},
			{Src: "/home/u/shared", Mode: "ro"},
		},
		Packages: []string{"curl", "jq"},
	}
	s, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "\n") {
		t.Errorf("Encode produced newlines: %q", s)
	}
	got, err := Decode(s)
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != m.Version || got.Project != m.Project ||
		len(got.Mounts) != 2 || got.Mounts[0] != m.Mounts[0] || got.Mounts[1] != m.Mounts[1] ||
		len(got.Packages) != 2 || got.Packages[0] != "curl" {
		t.Errorf("roundtrip = %+v, want %+v", got, m)
	}
}

func TestDecodeRejects(t *testing.T) {
	cases := []struct{ name, in string }{
		{"podman no-value", "<no value>"},
		{"empty", ""},
		{"not json", "hello"},
		{"wrong version", `{"v":2,"project":"/x"}`},
		{"missing version", `{"project":"/x"}`},
		{"missing project", `{"v":1,"mounts":[]}`},
	}
	for _, c := range cases {
		if _, err := Decode(c.in); err == nil {
			t.Errorf("%s: Decode(%q) succeeded, want error", c.name, c.in)
		}
	}
}

func TestEncodeOmitsEmptyPackages(t *testing.T) {
	s, err := Encode(Meta{Version: Version, Project: "/x", Mounts: []Mount{{Src: "/x", Mode: "rw"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "packages") {
		t.Errorf("Encode = %q, want packages omitted when empty", s)
	}
}
