package naming

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Golden values for the slug folding rules.
func TestSlugGolden(t *testing.T) {
	cases := []struct{ in, want string }{
		{"opencode", "opencode"},
		{"My Project Dir", "my-project-d"},
		{"../../etc/passwd", "etc-passwd"},
		{"ABCDEFGHIJKLMNOPQRSTUVWXYZ", "abcdefghijkl"},
		{"abcdefghijklmnopqrstuvwxyz0123456789", "abcdefghijkl"},
		{"--leading--dashes--", "leading-dash"},
		{"trailing---", "trailing"},
		{"!!!", ""},
		{"___", ""},
		{"a-b-c", "a-b-c"},
		{"12 chars ok", "12-chars-ok"},
		{"123456789012345", "123456789012"},
		{"über-cool", "ber-cool"},
		{"ünïcödé", "n-c-d"},
		{"x", "x"},
		{"--", ""},
		{"-", ""},
		{"", ""},
	}
	for _, c := range cases {
		if got := Slug(c.in); got != c.want {
			t.Errorf("Slug(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// Golden digests of the newline-joined input (first 8 hex of sha256).
func TestDigestGolden(t *testing.T) {
	cases := []struct {
		paths []string
		want  string
	}{
		{[]string{"/home/u/proj-a", "/home/u/proj-b"}, "15059913"},
		{SortUnique([]string{"/b", "", "/a"}), "d5fd687a"},
		{nil, "01ba4719"}, // empty input list still hashes as one empty line
	}
	for _, c := range cases {
		if got := Digest(c.paths); got != c.want {
			t.Errorf("Digest(%q) = %q, want %q", c.paths, got, c.want)
		}
	}
}

func TestSortUnique(t *testing.T) {
	got := SortUnique([]string{"/b", "", "/a", "/b", "/a"})
	want := []string{"", "/a", "/b"}
	if len(got) != len(want) {
		t.Fatalf("SortUnique = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SortUnique = %q, want %q", got, want)
		}
	}
}

func TestRealpathNonexistent(t *testing.T) {
	if got := Realpath(filepath.Join(t.TempDir(), "does-not-exist")); got != "" {
		t.Errorf("Realpath(nonexistent) = %q, want empty", got)
	}
	if got := Realpath(""); got != "" {
		t.Errorf("Realpath(\"\") = %q, want empty", got)
	}
}

func TestResolve(t *testing.T) {
	dir := t.TempDir()
	proj := filepath.Join(dir, "My Project")
	if err := os.Mkdir(proj, 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}

	name, project, projects, err := Resolve("opencode", []string{proj, home}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := Realpath(proj); project != want {
		t.Errorf("project = %q, want %q", project, want)
	}
	wantProjects := SortUnique([]string{Realpath(proj), Realpath(home)})
	if len(projects) != len(wantProjects) {
		t.Fatalf("projects = %q, want %q", projects, wantProjects)
	}
	for i := range wantProjects {
		if projects[i] != wantProjects[i] {
			t.Fatalf("projects = %q, want %q", projects, wantProjects)
		}
	}
	wantName := "bsb-opencode-" + Slug("My Project") + "-" + Digest(projects)
	if name != wantName {
		t.Errorf("name = %q, want %q", name, wantName)
	}
	if name != "bsb-opencode-my-project-"+Digest(projects) {
		t.Errorf("unexpected slug in name %q", name)
	}

	// digestExtra (e.g. --unsafe-bind dirs) joins the name digest without
	// becoming a project dir
	nameExtra, projectExtra, projectsExtra, err := Resolve("opencode", []string{proj}, []string{Realpath(home)})
	if err != nil {
		t.Fatal(err)
	}
	if projectExtra != Realpath(proj) || len(projectsExtra) != 1 {
		t.Errorf("project/projects = %q/%q, want only the arg", projectExtra, projectsExtra)
	}
	wantExtra := "bsb-opencode-" + Slug("My Project") + "-" + Digest(SortUnique([]string{Realpath(proj), Realpath(home)}))
	if nameExtra != wantExtra {
		t.Errorf("name with digestExtra = %q, want %q", nameExtra, wantExtra)
	}

	// no args: usage error, there is no implicit default directory
	if _, _, _, err := Resolve("opencode", nil, nil); !errors.Is(err, ErrUsage) {
		t.Errorf("Resolve(nil) err = %v, want ErrUsage", err)
	}

	// nonexistent dir: usage error instead of an empty digest entry
	if _, _, _, err := Resolve("opencode", []string{filepath.Join(dir, "nope")}, nil); !errors.Is(err, ErrUsage) {
		t.Errorf("Resolve(nonexistent) err = %v, want ErrUsage", err)
	}

	// invalid box name: usage error
	if _, _, _, err := Resolve("Bad_Box", []string{proj}, nil); !errors.Is(err, ErrUsage) {
		t.Errorf("Resolve(Bad_Box) err = %v, want ErrUsage", err)
	}
}

func TestValidBox(t *testing.T) {
	valid := []string{"example", "a", "a-b-c", "box2", "0-1"}
	for _, b := range valid {
		if !ValidBox(b) {
			t.Errorf("ValidBox(%q) = false, want true", b)
		}
	}
	invalid := []string{"", "A", "Box", "a_b", "a b", "a/b", "-", "..", "café", "all", "boxes"}
	for _, b := range invalid {
		if ValidBox(b) {
			t.Errorf("ValidBox(%q) = true, want false", b)
		}
	}
}
