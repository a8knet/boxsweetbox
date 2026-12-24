// Package naming computes the deterministic sandbox container name from the
// CLI directory arguments, so re-running with the same project set lands in
// the same container and differently named ones can never clash.
package naming

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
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

// ValidBox reports whether box is a valid box name. "all" and "boxes" are
// reserved for root subcommands and can never be boxes.
func ValidBox(box string) bool {
	if box == "all" || box == "boxes" {
		return false
	}
	return boxRe.MatchString(box)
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
// be resolved (e.g. a nonexistent path); the empty entry still participates
// in the digest.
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

// Name joins the parts as "bsb-<box>-<slug|home>-<digest>".
func Name(box, slug, digest string) string {
	if slug == "" {
		slug = "home"
	}
	return "bsb-" + box + "-" + slug + "-" + digest
}

// Resolve computes the container name from the raw CLI dir arguments: every
// argument must exist and is realpath'ed, and with no arguments it fails -
// there is no implicit default directory. digestExtra holds additional
// realpath'ed dirs (e.g. --unsafe-bind) that join the name digest without
// becoming project dirs. It returns the container name, the working directory
// (the first argument before sorting) and the sorted unique project list.
func Resolve(box string, args, digestExtra []string) (name, project string, projects []string, err error) {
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
	name = Name(box, Slug(filepath.Base(project)), Digest(SortUnique(slices.Concat(projects, digestExtra))))
	return name, project, projects, nil
}
