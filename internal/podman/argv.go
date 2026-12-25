package podman

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"bsb/internal/entrypoint"
	"bsb/internal/meta"
	"bsb/internal/naming"
	"bsb/internal/spec"
)

// AppLabel marks every bsb-managed container for global queries and operations.
const AppLabel = "app=bsb"

// Labels returns the labels every bsb container carries: the app label plus
// the box name, flat so podman label filters (global operations and box
// listing) can match them, plus the JSON meta payload under bsb.meta, which
// filters cannot see inside.
func Labels(box, metaJSON string) []string {
	return []string{AppLabel, "box=" + box, meta.Label + "=" + metaJSON}
}

// ImageExistsArgs checks whether the sandbox image is already loaded.
func ImageExistsArgs(image string) []string {
	return []string{"image", "exists", image}
}

// LoadArgs receives the image tarball on stdin.
func LoadArgs() []string {
	return []string{"load", "-q"}
}

// ContainerExistsArgs checks whether the sandbox container exists.
func ContainerExistsArgs(name string) []string {
	return []string{"container", "exists", name}
}

// InspectRunningArgs reports whether the container is currently running.
func InspectRunningArgs(name string) []string {
	return []string{"container", "inspect", name, "--format", "{{.State.Running}}"}
}

// InspectMetaArgs reads the bsb.meta label of one container; a missing
// label makes podman print "<no value>", which meta.Decode rejects.
func InspectMetaArgs(name string) []string {
	return []string{"container", "inspect", name, "--format", `{{index .Config.Labels "` + meta.Label + `"}}`}
}

// RemoveArgs force-removes the container.
func RemoveArgs(name string) []string {
	return []string{"rm", "-f", name}
}

// ListArgs lists containers matching label filters, one per line in the given
// format. Additional labels are ANDed with the first. -a includes stopped
// ones: "started" boxes, not just running.
func ListArgs(label, format string, additionalLabels ...string) []string {
	args := []string{"container", "ls", "-a", "--filter", "label=" + label}
	for _, additional := range additionalLabels {
		args = append(args, "--filter", "label="+additional)
	}
	return append(args, "--format", format)
}

// RunArgs builds the detached sandbox start: identity flags, the fixed
// runtime env, the /nix bind, the passed env, the mounts, then workdir,
// image and the idle command. The sandbox idles in the background; stdin
// belongs to the exec attach, not to this command.
func RunArgs(s spec.Spec, box, name, project string, envs, mounts []string, uid, metaJSON string) []string {
	args := []string{
		"run", "-d", "--pull=never",
		"--name", name,
	}
	for _, l := range Labels(box, metaJSON) {
		args = append(args, "--label", l)
	}
	// idling on a bare sleep leaves pid 1 without a SIGTERM handler, and
	// the kernel drops those for a pid namespace init, so every stop ran
	// the stop timeout out and ended in SIGKILL; the init binary handles
	// the signal instead
	args = append(args, "--init", "--init-path", s.Init)
	args = append(args, s.ContainerFlags...)
	args = append(args,
		"-e", "XDG_RUNTIME_DIR=/run/user/"+uid,
		"-e", "SHELL_PROMPT_SUFFIX="+s.PromptSuffix,
		"-v", "/nix:/nix:ro",
	)
	for _, e := range envs {
		args = append(args, "-e", e)
	}
	for _, m := range mounts {
		args = append(args, "-v", m)
	}
	return append(args, "-w", project, s.Image, s.Sleep, "infinity")
}

// EnterArgs opens the default shell in the running sandbox. The binary
// re-executes itself with the entrypoint subcommand inside the container
// through the /nix bind and receives the cooperative launcher marker.
// A tty is only added when stdout is one, so non-interactive runs stay pipeable.
func EnterArgs(name, project string, tty bool, self string) []string {
	args := []string{"exec", "-i"}
	if tty {
		args = append(args, "-t")
	}
	args = append(args, "-e", entrypoint.EnvName+"="+entrypoint.EnvValue)
	return append(args, "-w", project, name, self, entrypoint.Command)
}

// ExecArgs runs an arbitrary command in the running container. Input and TTY
// allocation are opt-in, matching podman exec defaults. Podman stops parsing
// its own flags at the container argument, so everything after name is command
// argv. Do not insert a separator here: podman would execute it.
func ExecArgs(name string, interactive, tty bool, command []string) []string {
	args := []string{"exec"}
	if interactive {
		args = append(args, "-i")
	}
	if tty {
		args = append(args, "-t")
	}
	args = append(args, name)
	return append(args, command...)
}

// Mounts builds realized -v arguments and logical mounts for revision hashing.
// Spec entries use native podman volume syntax src[:dst]. Realized arguments
// resolve sources to their realpaths; logical mounts keep the sources as
// written so generation-specific symlink targets do not change the revision.
// Both forms include optional binds only when they exist and use canonical
// project mounts. Read-write spec binds whose source is missing are created
// when createMissing is set; resolved project dirs already exist.
func Mounts(ro, rw, try, tryRO []string, projects []meta.Mount, createMissing bool) (args, logical []string, err error) {
	add := func(opts, entry string) {
		src, dst, _ := strings.Cut(entry, ":")
		if dst == "" {
			dst = src
		}
		logical = append(logical, src+":"+dst+":"+opts)
		realpath := naming.Realpath
		if opts == "rw" {
			// Only rw mounts may be created later, so only they need a
			// canonical path for a currently missing source.
			realpath = naming.RealpathAllowMissing
		}
		args = append(args, realpath(src)+":"+dst+":"+opts)
	}
	srcOf := func(entry string) string {
		src, _, _ := strings.Cut(entry, ":")
		return src
	}
	for _, entry := range ro {
		add("ro", entry)
	}
	for _, entry := range rw {
		if _, err := os.Stat(srcOf(entry)); os.IsNotExist(err) && createMissing {
			if err := os.MkdirAll(srcOf(entry), 0o755); err != nil {
				return nil, nil, err
			}
		}
		add("rw", entry)
	}
	for _, entry := range try {
		if _, err := os.Stat(srcOf(entry)); err == nil {
			add("rw", entry)
		}
	}
	for _, entry := range tryRO {
		if _, err := os.Stat(srcOf(entry)); err == nil {
			add("ro", entry)
		}
	}
	for _, project := range projects {
		mount := project.Src + ":" + project.Src + ":" + project.Mode
		args = append(args, mount)
		logical = append(logical, mount)
	}
	return args, logical, nil
}

// ExtraROMounts builds realized and logical mounts for extra read-only binds
// given on the command line, silently skipping dirs missing on the host.
func ExtraROMounts(dirs []string) (args, logical []string) {
	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		args = append(args, naming.Realpath(dir)+":"+dir+":ro")
		logical = append(logical, dir+":"+dir+":ro")
	}
	return args, logical
}

// ValidateUnsafeBinds resolves each --unsafe-bind dir to its realpath and
// rejects dirs that do not exist or that are "/" ("/" is never mounted).
func ValidateUnsafeBinds(dirs []string) ([]string, error) {
	var out []string
	for _, dir := range dirs {
		real := naming.Realpath(dir)
		if real == "" {
			return nil, fmt.Errorf("%w: cannot resolve --unsafe-bind dir %q", naming.ErrUsage, dir)
		}
		if real == "/" {
			return nil, fmt.Errorf("%w: refusing to mount / into the sandbox", naming.ErrUsage)
		}
		out = append(out, real)
	}
	return out, nil
}

// CheckBlockedProjects refuses project dirs on the unsafe blocklist - "/",
// the home dir and the XDG config dir - unless the same realpath was also
// passed via --unsafe-bind.
func CheckBlockedProjects(projects, unsafe []string, home, xdgConfig string) error {
	if xdgConfig == "" {
		xdgConfig = filepath.Join(home, ".config")
	}
	blocked := []string{"/", naming.Realpath(home), naming.Realpath(xdgConfig)}
	for _, p := range projects {
		if !slices.Contains(blocked, p) || slices.Contains(unsafe, p) {
			continue
		}
		return fmt.Errorf("%w: refusing to mount %s as a project dir; pass it via --unsafe-bind to allow it", naming.ErrUsage, p)
	}
	return nil
}

// UnsafeMounts builds realized and logical read-write mounts for --unsafe-bind
// dirs. Callers validate the dirs first, so missing ones are skipped
// defensively.
func UnsafeMounts(dirs []string) (args, logical []string) {
	for _, dir := range dirs {
		if real := naming.Realpath(dir); real != "" {
			args = append(args, real+":"+dir+":rw")
			logical = append(logical, dir+":"+dir+":rw")
		}
	}
	return args, logical
}

// PrintArgs writes one --dry-run command line: "podman" plus the args,
// single-quoted where they contain characters outside the safe set.
func PrintArgs(w io.Writer, args []string) {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	fmt.Fprintln(w, "podman "+strings.Join(quoted, " "))
}

func shellQuote(s string) string {
	safe := func(r rune) bool {
		return strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) == -1 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
