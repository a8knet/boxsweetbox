package meta

import (
	"encoding/json"
	"errors"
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
		Revision: strings.Repeat("a", 64),
		Shell:    "bash",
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
		len(got.Packages) != 2 || got.Packages[0] != "curl" || got.Shell != m.Shell {
		t.Errorf("roundtrip = %+v, want %+v", got, m)
	}
	if got.Revision != m.Revision {
		t.Errorf("roundtrip revision = %q, want %q", got.Revision, m.Revision)
	}
}

func TestDecodeLegacyWithoutShell(t *testing.T) {
	m, err := Decode(`{"v":1,"project":"/x","mounts":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	if m.Shell != "" {
		t.Errorf("Shell = %q, want empty for legacy metadata", m.Shell)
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

func TestRevisionDeterministic(t *testing.T) {
	value := struct {
		Project  string   `json:"project"`
		Packages []string `json:"packages"`
	}{
		Project:  "/home/u/proj",
		Packages: []string{"curl", "jq"},
	}
	first, err := Revision(value)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Revision(value)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Errorf("equal content revisions = %q and %q, want equal", first, second)
	}
}

func TestRevisionDifferentContent(t *testing.T) {
	first, err := Revision(map[string]string{"project": "/home/u/proj-a"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := Revision(map[string]string{"project": "/home/u/proj-b"})
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Errorf("different content produced the same revision %q", first)
	}
}

func TestRevisionDigest(t *testing.T) {
	got, err := Revision(struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 64 {
		t.Errorf("revision length = %d, want 64", len(got))
	}
	const want = "44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a"
	if got != want {
		t.Errorf("Revision(struct{}{}) = %q, want full lowercase SHA256 %q", got, want)
	}
}

func TestRevisionMarshalError(t *testing.T) {
	_, err := Revision(make(chan int))
	if err == nil {
		t.Fatal("Revision(chan) succeeded, want error")
	}
	var typeErr *json.UnsupportedTypeError
	if !errors.As(err, &typeErr) {
		t.Errorf("Revision(chan) error = %v, want wrapped *json.UnsupportedTypeError", err)
	}
}
