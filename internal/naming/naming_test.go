package naming

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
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

func TestRealpathAllowMissing(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	missing := filepath.Join(link, "a", "b")
	want := filepath.Join(real, "a", "b")
	if got := RealpathAllowMissing(missing); got != want {
		t.Errorf("RealpathAllowMissing(%q) = %q, want %q", missing, got, want)
	}
	if _, err := os.Stat(filepath.Join(real, "a")); !os.IsNotExist(err) {
		t.Errorf("RealpathAllowMissing created a path component: %v", err)
	}
	if got := RealpathAllowMissing(real); got != Realpath(real) {
		t.Errorf("existing path = %q, want %q", got, Realpath(real))
	}
	if got := RealpathAllowMissing(""); got != "" {
		t.Errorf("empty path = %q, want empty", got)
	}

	loop := filepath.Join(root, "loop")
	if err := os.Symlink("loop", loop); err != nil {
		t.Fatal(err)
	}
	if got := RealpathAllowMissing(loop); got != "" {
		t.Errorf("symlink loop = %q, want empty on resolution failure", got)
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

	name, project, projects, err := Resolve("opencode", []string{proj, home})
	if err != nil {
		t.Fatal(err)
	}
	if want := Realpath(proj); project != want {
		t.Errorf("project = %q, want %q", project, want)
	}
	wantProjects := SortUnique([]string{Realpath(proj), Realpath(home)})
	if !slices.Equal(projects, wantProjects) {
		t.Fatalf("projects = %q, want %q", projects, wantProjects)
	}
	wantName := "bsb-opencode-my-project-" + Digest([]string{project})
	if name != wantName {
		t.Errorf("name = %q, want %q", name, wantName)
	}

	// The secondary home dir is in projects above, but removing it leaves the
	// name unchanged.
	primaryName, primaryProject, primaryProjects, err := Resolve("opencode", []string{proj})
	if err != nil {
		t.Fatal(err)
	}
	if primaryName != name {
		t.Errorf("name with secondary dir = %q, want primary-only name %q", name, primaryName)
	}
	if primaryProject != Realpath(proj) {
		t.Errorf("primary project = %q, want %q", primaryProject, Realpath(proj))
	}
	if want := []string{Realpath(proj)}; !slices.Equal(primaryProjects, want) {
		t.Errorf("primary projects = %q, want %q", primaryProjects, want)
	}

	// Changing which dir is primary changes the name, while the mount list
	// remains the same sorted unique set.
	reversedName, reversedProject, reversedProjects, err := Resolve("opencode", []string{home, proj})
	if err != nil {
		t.Fatal(err)
	}
	if reversedProject != Realpath(home) {
		t.Errorf("reversed project = %q, want %q", reversedProject, Realpath(home))
	}
	if !slices.Equal(reversedProjects, wantProjects) {
		t.Errorf("reversed projects = %q, want %q", reversedProjects, wantProjects)
	}
	if reversedName == name {
		t.Errorf("changing primary dir left name unchanged at %q", reversedName)
	}
	wantReversedName := "bsb-opencode-home-" + Digest([]string{reversedProject})
	if reversedName != wantReversedName {
		t.Errorf("reversed name = %q, want %q", reversedName, wantReversedName)
	}

	// no args: usage error; cwd is never an implicit project
	if _, _, _, err := Resolve("opencode", nil); !errors.Is(err, ErrUsage) {
		t.Errorf("Resolve(nil) err = %v, want ErrUsage", err)
	}

	// nonexistent dir: usage error instead of an empty digest entry
	if _, _, _, err := Resolve("opencode", []string{filepath.Join(dir, "nope")}); !errors.Is(err, ErrUsage) {
		t.Errorf("Resolve(nonexistent) err = %v, want ErrUsage", err)
	}

	// invalid box name: usage error
	if _, _, _, err := Resolve("Bad_Box", []string{proj}); !errors.Is(err, ErrUsage) {
		t.Errorf("Resolve(Bad_Box) err = %v, want ErrUsage", err)
	}
}

func TestValidBox(t *testing.T) {
	valid := []string{
		"example", "a", "a-b-c", "box2", "0-1",
		"boxes", "up", "down", "enter", "exec", "ls", "entrypoint", "help", "completion",
	}
	for _, b := range valid {
		if !ValidBox(b) {
			t.Errorf("ValidBox(%q) = false, want true", b)
		}
	}
	invalid := []string{"", "A", "Box", "a_b", "a b", "a/b", "-", "..", "café", "all"}
	for _, b := range invalid {
		if ValidBox(b) {
			t.Errorf("ValidBox(%q) = true, want false", b)
		}
	}
}
