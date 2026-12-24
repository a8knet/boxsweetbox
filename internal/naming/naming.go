// Package naming computes the deterministic sandbox container name from the
// canonical primary project directory. Secondary project dirs are mounts only:
// they do not affect the container name.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// ErrUsage marks a command-line usage error in the dir arguments.
var ErrUsage = errors.New("usage error")

// boxRe constrains box names: they land in container names and labels, so
// only lowercase alphanumerics and dashes are allowed, starting with an
// alphanumeric so a box name can never be mistaken for a flag.
var boxRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// ValidBox reports whether box is valid for container names, labels, and
// positional CLI use. "all" is reserved for the global ls and down selectors;
// root command names are unambiguous when used as positional box arguments.
func ValidBox(box string) bool {
	return box != "all" && boxRe.MatchString(box)
}

// Slug folds a directory basename into a podman-safe slug: lowercase A-Z,
// runs of non-alphanumerics become one "-", leading "-" stripped, truncated
// to 12 bytes, trailing "-" stripped. An empty result means the caller
// falls back to "home".
func Slug(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	s := b.String()

	out := make([]byte, 0, len(s))
	dash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			out = append(out, c)
			dash = false
		} else if !dash {
			out = append(out, '-')
			dash = true
		}
	}
	s = strings.TrimLeft(string(out), "-")
	if len(s) > 12 {
		s = s[:12]
	}
	return strings.TrimRight(s, "-")
}

// Digest is the first 8 hex chars of sha256 over the newline-joined paths.
func Digest(paths []string) string {
	h := sha256.New()
	// printf '%s\n' "${paths[@]}" also prints one newline for an empty array
	h.Write([]byte(strings.Join(paths, "\n") + "\n"))
	return hex.EncodeToString(h.Sum(nil))[:8]
}

// SortUnique sorts byte-wise and removes duplicates.
func SortUnique(paths []string) []string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	return slices.Compact(sorted)
}

// Realpath returns the canonical absolute path of dir, or "" when it cannot
// be resolved (e.g. a nonexistent path).
func Realpath(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return ""
	}
	return real
}

// RealpathAllowMissing returns the canonical absolute path even when the
// final components do not exist. It resolves the nearest existing parent and
// appends the missing components without creating them.
func RealpathAllowMissing(dir string) string {
	if dir == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	real, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return real
	}
	if !errors.Is(err, os.ErrNotExist) {
		return ""
	}

	current := abs
	var missing []string
	for {
		parent := filepath.Dir(current)
		if parent == current {
			return ""
		}
		missing = append([]string{filepath.Base(current)}, missing...)
		current = parent
		real, err = filepath.EvalSymlinks(current)
		if err == nil {
			return filepath.Join(append([]string{real}, missing...)...)
		}
		if !errors.Is(err, os.ErrNotExist) {
			return ""
		}
	}
}

// Name joins the parts as "bsb-<box>-<slug|home>-<digest>".
func Name(box, slug, digest string) string {
	if slug == "" {
		slug = "home"
	}
	return "bsb-" + box + "-" + slug + "-" + digest
}

// Resolve returns the container name, the canonical primary project (the
// first argument), and the sorted unique canonical project list for mounts.
// Every argument must exist. The primary project is always explicit: Resolve
// never defaults to the process cwd; an empty argument list is a usage error.
// Only the primary project affects the container name. Secondary project dirs
// remain in the project list but do not affect it.
func Resolve(box string, args []string) (name, project string, projects []string, err error) {
	if !ValidBox(box) {
		return "", "", nil, fmt.Errorf("%w: invalid box name %q", ErrUsage, box)
	}
	if len(args) == 0 {
		return "", "", nil, fmt.Errorf("%w: no project dir given", ErrUsage)
	}
	raw := make([]string, 0, len(args))
	for _, a := range args {
		real := Realpath(a)
		if real == "" {
			return "", "", nil, fmt.Errorf("%w: cannot resolve dir %q", ErrUsage, a)
		}
		raw = append(raw, real)
	}
	project = raw[0]
	projects = SortUnique(raw)
	name = Name(box, Slug(filepath.Base(project)), Digest([]string{project}))
	return name, project, projects, nil
}
