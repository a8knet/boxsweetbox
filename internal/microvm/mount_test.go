package microvm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"bsb/internal/meta"
)

func TestResolveMounts(t *testing.T) {
	root := t.TempDir()
	makeDir := func(name string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	projectRW := makeDir("project-rw")
	projectRO := makeDir("project-ro")
	ro := makeDir("ro")
	rw := makeDir("rw")
	tryRW := makeDir("try-rw")
	tryRO := makeDir("try-ro")
	missingRW := filepath.Join(root, "missing-rw")
	missingRO := filepath.Join(root, "missing-ro")

	s := testMicrovmSpec()
	s.MountsRO = []string{ro + ":/home/user/.config/vibe"}
	s.MountsRW = []string{rw}
	s.MountsTry = []string{tryRW + ":/mnt/try-rw", missingRW + ":/mnt/missing-rw"}
	s.MountsTryRO = []string{tryRO + ":/mnt/try-ro", missingRO + ":/mnt/missing-ro"}
	projects := []meta.Mount{{Src: projectRW, Mode: "rw"}, {Src: projectRO, Mode: "ro"}}
	mounts, logical, err := ResolveMounts(s, projects)
	if err != nil {
		t.Fatal(err)
	}
	wantTargets := []string{projectRW, projectRO, "/home/user/.config/vibe", rw, "/mnt/try-rw", "/mnt/try-ro"}
	wantModes := []string{"rw", "ro", "ro", "rw", "rw", "ro"}
	if len(mounts) != len(wantTargets) {
		t.Fatalf("ResolveMounts() returned %d mounts, want %d: %+v", len(mounts), len(wantTargets), mounts)
	}
	for i, mount := range mounts {
		if mount.Target != wantTargets[i] || mount.Mode != wantModes[i] {
			t.Errorf("mount %d = %+v, want target %q mode %q", i, mount, wantTargets[i], wantModes[i])
		}
		if mount.Tag != mountTag(i) {
			t.Errorf("mount %d tag = %q, want %q", i, mount.Tag, mountTag(i))
		}
		if mount.Source == "" || !filepath.IsAbs(mount.Source) {
			t.Errorf("mount %d has invalid realized source %q", i, mount.Source)
		}
	}
	wantLogical := []string{
		projectRW + ":" + projectRW + ":rw",
		projectRO + ":" + projectRO + ":ro",
		ro + ":/home/user/.config/vibe:ro",
		rw + ":" + rw + ":rw",
		tryRW + ":/mnt/try-rw:rw",
		tryRO + ":/mnt/try-ro:ro",
	}
	if !slices.Equal(logical, wantLogical) {
		t.Fatalf("logical mounts = %q, want %q", logical, wantLogical)
	}
}

func TestPrepareMountsCreatesMissingRW(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "one", "two")
	s := testMicrovmSpec()
	s.MountsRW = []string{missing}
	mounts, _, err := ResolveMounts(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(mounts) != 1 || mounts[0].Source != missing {
		t.Fatalf("planned mounts = %+v, want missing source %q", mounts, missing)
	}
	if _, err := os.Stat(missing); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ResolveMounts created the missing source: %v", err)
	}
	if err := prepareMounts(mounts); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(missing)
	if err != nil {
		t.Fatal(err)
	}
	if !info.IsDir() {
		t.Fatalf("created source %q is not a directory", missing)
	}

	missingRO := filepath.Join(root, "missing-ro")
	roMounts := []Mount{{Source: missingRO, Target: "/mnt/ro", Mode: "ro", Tag: "bsbmount0"}}
	if err := prepareMounts(roMounts); err == nil {
		t.Fatal("prepareMounts accepted a missing RO source")
	}
	if _, err := os.Stat(missingRO); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("prepareMounts created the RO source: %v", err)
	}
}

func TestResolveMountsRejectsInvalidDeclarations(t *testing.T) {
	tests := []struct {
		name     string
		entries  func(string) []string
		projects []meta.Mount
		mode     string
		want     string
	}{
		{
			name: "relative target",
			entries: func(dir string) []string {
				return []string{dir + ":relative"}
			},
			want: "invalid guest mount target",
		},
		{
			name: "non-clean target",
			entries: func(dir string) []string {
				return []string{dir + ":/mnt/../etc"}
			},
			want: "invalid guest mount target",
		},
		{
			name: "control character in target",
			entries: func(dir string) []string {
				return []string{dir + ":/mnt/a\tb"}
			},
			want: "control character",
		},
		{
			name: "mode suffix in target",
			entries: func(dir string) []string {
				return []string{dir + ":/mnt/data:ro"}
			},
			want: "contains a colon",
		},
		{
			name: "duplicate targets",
			entries: func(dir string) []string {
				return []string{dir + ":/mnt/same", dir + ":/mnt/same"}
			},
			want: "duplicate or overlapping",
		},
		{
			name: "overlapping targets",
			entries: func(dir string) []string {
				return []string{dir + ":/home/user/a", dir + ":/home/user/a/b"}
			},
			want: "duplicate or overlapping",
		},
		{
			name: "host root",
			entries: func(string) []string {
				return []string{"/:/mnt/root"}
			},
			want: "refusing to export host root",
		},
		{
			name: "file source",
			entries: func(dir string) []string {
				return []string{filepath.Join(dir, "file") + ":/mnt/file"}
			},
			want: "not a directory",
		},
		{
			name: "missing RO source",
			entries: func(dir string) []string {
				return []string{filepath.Join(dir, "missing") + ":/mnt/missing"}
			},
			mode: "ro",
			want: "does not exist",
		},
		{
			name: "empty source",
			entries: func(string) []string {
				return []string{":/mnt/empty"}
			},
			want: "empty mount source",
		},
		{
			name:     "invalid project mode",
			projects: []meta.Mount{{Src: "/work", Mode: "invalid"}},
			want:     "invalid mode",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			s := testMicrovmSpec()
			var entries []string
			if tc.entries != nil {
				entries = tc.entries(dir)
			}
			if tc.mode == "ro" {
				s.MountsRO = entries
			} else {
				s.MountsRW = entries
			}
			_, _, err := ResolveMounts(s, tc.projects)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ResolveMounts() error = %v, want text %q", err, tc.want)
			}
		})
	}
}

func TestResolveMountsRejectsReservedTargets(t *testing.T) {
	targets := []string{
		"/",
		"/bin",
		"/bin/sh",
		"/boot",
		"/boot/efi",
		"/dev",
		"/dev/null",
		"/etc",
		"/etc/ssh",
		"/home",
		"/home/user",
		"/home/user/.ssh",
		"/home/user/.ssh/authorized_keys",
		"/home/user2",
		"/lib",
		"/nix",
		"/nix/store",
		"/proc",
		"/proc/self",
		"/root",
		"/root/.ssh",
		"/run",
		"/run/credentials",
		"/sbin",
		"/sys",
		"/sys/kernel",
		"/tmp",
		"/usr",
		"/usr/local",
		"/var",
		"/var/lib/foo",
	}
	for _, target := range targets {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			s := testMicrovmSpec()
			s.MountsRW = []string{dir + ":" + target}
			_, _, err := ResolveMounts(s, nil)
			if err == nil || !strings.Contains(err.Error(), "reserved") &&
				!strings.Contains(err.Error(), "login home") && !strings.Contains(err.Error(), "outside") {
				t.Fatalf("ResolveMounts(target %q) error = %v, want reserved-target error", target, err)
			}
		})
	}
}

func TestResolveMountsAllowsTemporaryTargets(t *testing.T) {
	for _, target := range []string{"/tmp/project", "/var/tmp/project"} {
		t.Run(target, func(t *testing.T) {
			dir := t.TempDir()
			s := testMicrovmSpec()
			s.MountsRW = []string{dir + ":" + target}
			mounts, _, err := ResolveMounts(s, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(mounts) != 1 || mounts[0].Target != target {
				t.Fatalf("ResolveMounts() mounts = %+v, want target %q", mounts, target)
			}
		})
	}
}

func TestValidateMountsRejectsInvalidTag(t *testing.T) {
	s := testMicrovmSpec()
	mounts := []Mount{{Source: "/work", Target: "/work", Mode: "rw", Tag: "wrong"}}
	if err := validateMounts(s, mounts); err == nil || !strings.Contains(err.Error(), "invalid tag") {
		t.Fatalf("validateMounts() error = %v, want invalid tag", err)
	}
}

func TestValidateMountsRejectsTooMany(t *testing.T) {
	s := testMicrovmSpec()
	mounts := make([]Mount, maxMounts+1)
	for i := range mounts {
		mounts[i] = Mount{
			Source: fmt.Sprintf("/src%d", i),
			Target: fmt.Sprintf("/mnt/mount%d", i),
			Mode:   "rw",
			Tag:    mountTag(i),
		}
	}
	if err := validateMounts(s, mounts); err == nil || !strings.Contains(err.Error(), "too many realized mounts") {
		t.Fatalf("validateMounts() error = %v, want mount-count error", err)
	}
}

func TestWriteMountFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mounts")
	mounts := []Mount{
		{Source: "/private/project", Target: "/work space", Mode: "rw", Tag: "bsbmount0"},
		{Source: "/private/shared", Target: "/mnt/shared", Mode: "ro", Tag: "bsbmount1"},
	}
	if err := writeMountFile(path, mounts); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "bsbmount0\t/work space\trw\nbsbmount1\t/mnt/shared\tro\n"
	if string(contents) != want {
		t.Fatalf("mount file = %q, want %q", contents, want)
	}
	if strings.Contains(string(contents), "/private") {
		t.Fatal("mount file exposed host sources")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mount file mode = %o, want 600", info.Mode().Perm())
	}
	if err := writeMountFile(path, mounts); !errors.Is(err, os.ErrExist) {
		t.Fatalf("second writeMountFile() error = %v, want os.ErrExist", err)
	}
}
