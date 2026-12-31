package microvm

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"bsb/internal/meta"
	"bsb/internal/naming"
	"bsb/internal/spec"
)

// Mount is one realized host export and its guest mount point. Process is
// populated after the corresponding virtiofsd starts.
type Mount struct {
	Source  string     `json:"source"`
	Target  string     `json:"target"`
	Mode    string     `json:"mode"`
	Tag     string     `json:"tag"`
	Process ProcessRef `json:"process"`
}

type mountDeclaration struct {
	source   string
	target   string
	mode     string
	optional bool
}

// Leave PCI slots for the store, networking, and other runner devices.
const maxMounts = 16

// ResolveMounts parses Podman-style source[:target] entries and resolves
// existing sources without creating directories. Missing mandatory RW sources
// remain in the plan for prepareMounts; missing optional sources are omitted.
// The logical list uses sources as written for stable revision hashing.
func ResolveMounts(s spec.Spec, projects []meta.Mount) (mounts []Mount, logical []string, err error) {
	declarations := make([]mountDeclaration, 0, len(projects)+len(s.MountsRO)+len(s.MountsRW)+len(s.MountsTry)+len(s.MountsTryRO))
	for _, project := range projects {
		declarations = append(declarations, mountDeclaration{source: project.Src, target: project.Src, mode: project.Mode})
	}
	groups := []struct {
		entries  []string
		mode     string
		optional bool
	}{
		{entries: s.MountsRO, mode: "ro"},
		{entries: s.MountsRW, mode: "rw"},
		{entries: s.MountsTry, mode: "rw", optional: true},
		{entries: s.MountsTryRO, mode: "ro", optional: true},
	}
	for _, group := range groups {
		for _, entry := range group.entries {
			source, target, _ := strings.Cut(entry, ":")
			if target == "" {
				target = source
			}
			declarations = append(declarations, mountDeclaration{source: source, target: target, mode: group.mode, optional: group.optional})
		}
	}
	if err := validateMountDeclarations(s, declarations); err != nil {
		return nil, nil, err
	}

	mounts = make([]Mount, 0, len(declarations))
	logical = make([]string, 0, len(declarations))
	for _, declaration := range declarations {
		info, statErr := os.Stat(declaration.source)
		missing := errors.Is(statErr, os.ErrNotExist)
		if declaration.optional && missing {
			continue
		}
		if statErr != nil && !missing {
			return nil, nil, fmt.Errorf("microvm: inspect mount source %q: %w", declaration.source, statErr)
		}

		var source string
		if missing {
			if declaration.mode == "ro" {
				return nil, nil, fmt.Errorf("microvm: read-only mount source %q does not exist", declaration.source)
			}
			source = naming.RealpathAllowMissing(declaration.source)
		} else {
			if !info.IsDir() {
				return nil, nil, fmt.Errorf("microvm: mount source %q is not a directory", declaration.source)
			}
			source = naming.Realpath(declaration.source)
		}
		if source == "" {
			return nil, nil, fmt.Errorf("microvm: cannot resolve mount source %q", declaration.source)
		}
		if source == "/" {
			return nil, nil, errors.New("microvm: refusing to export host root")
		}
		mounts = append(mounts, Mount{Source: source, Target: declaration.target, Mode: declaration.mode})
		logical = append(logical, declaration.source+":"+declaration.target+":"+declaration.mode)
	}
	for i := range mounts {
		mounts[i].Tag = mountTag(i)
	}
	if err := validateMounts(s, mounts); err != nil {
		return nil, nil, err
	}
	return mounts, logical, nil
}

func mountTag(index int) string {
	return fmt.Sprintf("bsbmount%d", index)
}

func mountSocket(tag string) string {
	return tag + ".sock"
}

func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validateMountTarget(s spec.Spec, target string) error {
	if target == "" || !filepath.IsAbs(target) || filepath.Clean(target) != target {
		return fmt.Errorf("microvm: invalid guest mount target %q", target)
	}
	if strings.IndexFunc(target, unicode.IsControl) >= 0 {
		return fmt.Errorf("microvm: guest mount target %q contains a control character", target)
	}
	if strings.Contains(target, ":") {
		return fmt.Errorf("microvm: guest mount target %q contains a colon", target)
	}
	reservedPrefixes := []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/nix", "/proc", "/root", "/run", "/sbin", "/sys", "/usr"}
	for _, prefix := range reservedPrefixes {
		if pathContains(prefix, target) {
			return fmt.Errorf("microvm: guest mount target %q is reserved", target)
		}
	}
	reservedExact := []string{"/", "/home", "/tmp"}
	for _, reserved := range reservedExact {
		if target == reserved {
			return fmt.Errorf("microvm: guest mount target %q is reserved", target)
		}
	}
	if pathContains("/var", target) && !pathContains("/var/tmp", target) {
		return fmt.Errorf("microvm: guest mount target %q is reserved", target)
	}
	if s.Microvm != nil {
		guestHome := "/home/" + s.Microvm.User
		guestSSHDir := guestHome + "/.ssh"
		if pathContains("/home", target) && !pathContains(guestHome, target) {
			return fmt.Errorf("microvm: guest mount target %q is outside the guest login home", target)
		}
		if pathContains(target, guestHome) || pathContains(guestSSHDir, target) {
			return fmt.Errorf("microvm: guest mount target %q overlaps the guest login home", target)
		}
	}
	return nil
}

func validateMountDeclarations(s spec.Spec, declarations []mountDeclaration) error {
	for i, declaration := range declarations {
		if declaration.source == "" {
			return errors.New("microvm: empty mount source")
		}
		if declaration.mode != "ro" && declaration.mode != "rw" {
			return fmt.Errorf("microvm: invalid mode %q for mount target %q", declaration.mode, declaration.target)
		}
		if err := validateMountTarget(s, declaration.target); err != nil {
			return err
		}
		for j := 0; j < i; j++ {
			other := declarations[j]
			if pathContains(declaration.target, other.target) || pathContains(other.target, declaration.target) {
				return fmt.Errorf("microvm: guest mount targets %q and %q are duplicate or overlapping", other.target, declaration.target)
			}
		}
	}
	return nil
}

func validateMounts(s spec.Spec, mounts []Mount) error {
	if len(mounts) > maxMounts {
		return fmt.Errorf("microvm: too many realized mounts: %d (maximum %d)", len(mounts), maxMounts)
	}
	declarations := make([]mountDeclaration, len(mounts))
	for i, mount := range mounts {
		if mount.Source == "" || !filepath.IsAbs(mount.Source) || filepath.Clean(mount.Source) != mount.Source {
			return fmt.Errorf("microvm: invalid mount source %q", mount.Source)
		}
		if mount.Tag != mountTag(i) {
			return fmt.Errorf("microvm: invalid tag %q for mount target %q", mount.Tag, mount.Target)
		}
		declarations[i] = mountDeclaration{source: mount.Source, target: mount.Target, mode: mount.Mode}
	}
	return validateMountDeclarations(s, declarations)
}

// prepareMounts creates missing mandatory RW directories and revalidates every
// source immediately before any instance process is replaced or started.
func prepareMounts(mounts []Mount) error {
	for i := range mounts {
		info, err := os.Stat(mounts[i].Source)
		if errors.Is(err, os.ErrNotExist) && mounts[i].Mode == "rw" {
			if err := os.MkdirAll(mounts[i].Source, 0o755); err != nil {
				return fmt.Errorf("microvm: create mount source %q: %w", mounts[i].Source, err)
			}
			info, err = os.Stat(mounts[i].Source)
		}
		if err != nil {
			return fmt.Errorf("microvm: inspect mount source %q: %w", mounts[i].Source, err)
		}
		if !info.IsDir() {
			return fmt.Errorf("microvm: mount source %q is not a directory", mounts[i].Source)
		}
		source := naming.Realpath(mounts[i].Source)
		if source == "" {
			return fmt.Errorf("microvm: cannot resolve mount source %q", mounts[i].Source)
		}
		if source == "/" {
			return errors.New("microvm: refusing to export host root")
		}
		mounts[i].Source = source
	}
	return nil
}

// writeMountFile writes the tab-separated mount table consumed by the guest
// oneshot service. Targets are validated to exclude tabs and newlines.
func writeMountFile(path string, mounts []Mount) error {
	var contents strings.Builder
	for _, mount := range mounts {
		contents.WriteString(mount.Tag)
		contents.WriteByte('\t')
		contents.WriteString(mount.Target)
		contents.WriteByte('\t')
		contents.WriteString(mount.Mode)
		contents.WriteByte('\n')
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(contents.String()); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
