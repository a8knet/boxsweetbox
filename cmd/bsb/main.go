package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"bsb/internal/inner"
	"bsb/internal/naming"
	"bsb/internal/nix"
	"bsb/internal/podman"
	"bsb/internal/spec"
)

var (
	errUnknownOption  = errors.New("unknown option")
	errUsage          = errors.New("usage error")
	errNotImplemented = errors.New("not implemented yet")
)

// exitError carries a process exit code through RunE.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

func main() {
	os.Exit(run(os.Args[1:]))
}

// cli is the parsed command line: a box name or "all", a subcommand and the
// project dirs.
type cli struct {
	box  string
	sub  string
	dirs []string
}

// parseCLI validates args against the embedded box names. Subcommands are
// explicit: a bare "bsb <box> dir..." is a usage error. "all" only supports
// stop and ls, and those take no dirs.
func parseCLI(args, boxes []string) (cli, error) {
	box := args[0]
	if box != "all" {
		if !naming.ValidBox(box) {
			return cli{}, fmt.Errorf("%w: invalid box name %q (want ^[a-z0-9][a-z0-9-]*$)", errUsage, box)
		}
		if !slices.Contains(boxes, box) {
			return cli{}, fmt.Errorf("%w: unknown box %q (known boxes: %s)", errUsage, box, strings.Join(boxes, ", "))
		}
	}
	if len(args) < 2 {
		return cli{}, fmt.Errorf("%w: missing command (start|stop|exec|ls)", errUsage)
	}
	c := cli{box: box, sub: args[1], dirs: args[2:]}
	switch c.sub {
	case "start", "exec":
		if box == "all" {
			return cli{}, fmt.Errorf("%w: \"all\" does not support %q", errUsage, c.sub)
		}
	case "stop":
		if box == "all" && len(c.dirs) > 0 {
			return cli{}, fmt.Errorf("%w: \"all stop\" takes no dirs", errUsage)
		}
	case "ls":
		if len(c.dirs) > 0 {
			return cli{}, fmt.Errorf("%w: ls takes no dirs", errUsage)
		}
	default:
		return cli{}, fmt.Errorf("%w: unknown command %q (start|stop|exec|ls)", errUsage, c.sub)
	}
	return c, nil
}

// completeArgs provides dynamic shell completion for the positional args:
// box names come from the embedded specs (runtime data, not cobra
// subcommands), so every generated shell script asks the binary via
// __complete. Position 0 is the box (or "all"), position 1 the subcommand,
// the rest are project dirs left to the shell's file completion.
func completeArgs(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	filter := func(cands []string) []string {
		var out []string
		for _, c := range cands {
			if strings.HasPrefix(c, toComplete) {
				out = append(out, c)
			}
		}
		return out
	}
	switch len(args) {
	case 0:
		return filter(append(spec.Boxes(), "all")), cobra.ShellCompDirectiveNoFileComp
	case 1:
		if args[0] == "all" {
			return filter([]string{"stop", "ls"}), cobra.ShellCompDirectiveNoFileComp
		}
		return filter([]string{"start", "stop", "exec", "ls"}), cobra.ShellCompDirectiveNoFileComp
	default:
		return nil, cobra.ShellCompDirectiveDefault
	}
}

func run(args []string) int {
	prog := "bsb"

	var dryRun, verbose, showSpec, innerMode bool
	var roBinds, unsafeBinds, packages []string

	root := &cobra.Command{
		Use:               prog + " <box|all> <start|stop|exec|ls> [dir...]",
		Short:             "Podman sandbox launcher",
		Long:              prog + " manages the podman sandboxes of the embedded boxes (" + strings.Join(spec.Boxes(), ", ") + "): start creates and starts a box container for the given project dirs without attaching, exec attaches to the running container, stop removes it, ls lists started boxes.",
		SilenceUsage:      true,
		SilenceErrors:     true,
		Args:              cobra.ArbitraryArgs,
		ValidArgsFunction: completeArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if innerMode {
				if err := inner.Run(); err != nil {
					fmt.Fprintln(os.Stderr, prog+":", err)
					return errNotImplemented
				}
				return nil
			}
			if showSpec {
				if len(args) == 0 || args[0] == "all" {
					fmt.Fprintln(os.Stderr, prog+": --show-spec needs a box name")
					return errUsage
				}
				data, err := spec.JSON(args[0])
				if err != nil {
					fmt.Fprintln(os.Stderr, prog+":", err)
					return err
				}
				fmt.Print(string(data))
				return nil
			}
			boxes := spec.Boxes()
			if len(args) == 0 {
				printHelp(os.Stdout, boxes)
				return nil
			}
			c, err := parseCLI(args, boxes)
			if err != nil {
				fmt.Fprintln(os.Stderr, prog+":", err)
				return errUsage
			}
			var s spec.Spec
			if c.box != "all" {
				s, err = spec.Load(c.box)
				if err != nil {
					fmt.Fprintln(os.Stderr, prog+": cannot load spec of box "+c.box+":", err)
					return err
				}
				exportAppName(s)
			}
			switch c.sub {
			case "start":
				return exitCodeErr(runStart(prog, c.box, s, c.dirs, roBinds, unsafeBinds, packages, dryRun, verbose, os.Stdout))
			case "exec":
				return exitCodeErr(runExec(prog, c.box, s, c.dirs, unsafeBinds, dryRun, verbose, os.Stdout))
			case "stop":
				if c.box == "all" {
					return exitCodeErr(runStopAll(prog, dryRun, verbose, os.Stdout))
				}
				return exitCodeErr(runStop(prog, c.box, s, c.dirs, unsafeBinds, dryRun, verbose, os.Stdout))
			case "ls":
				if c.box == "all" {
					return exitCodeErr(runLsAll(prog, dryRun, verbose, os.Stdout))
				}
				return exitCodeErr(runLs(prog, c.box, dryRun, verbose, os.Stdout))
			}
			return nil
		},
	}
	root.Flags().BoolVar(&dryRun, "dry-run", false, "print the podman commands that would run, one per line, and exit")
	root.Flags().BoolVar(&verbose, "verbose", false, "print each podman command before running it and its exit code after (ignored with --dry-run)")
	root.Flags().BoolVar(&showSpec, "show-spec", false, "print the embedded spec JSON of the given box and exit")
	root.Flags().BoolVar(&innerMode, "inner", false, "in-container entry point (internal)")
	root.Flags().StringArrayVar(&roBinds, "ro-bind", nil, "bind an extra host directory read-only into the sandbox (repeatable, skipped when missing on the host)")
	root.Flags().StringArrayVar(&unsafeBinds, "unsafe-bind", nil, "bind a host directory read-write into the sandbox explicitly (repeatable); required to mount blocked dirs like $HOME or $XDG_CONFIG_HOME as project args")
	root.Flags().StringArrayVar(&packages, "package", nil, "add a nixpkgs package to the sandbox PATH (repeatable; NAME is a top-level attr of the pinned nixpkgs, resolved on the host with nix build)")
	_ = root.Flags().MarkHidden("inner")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		fmt.Fprintf(os.Stderr, "%s: unknown option %s\n", prog, optionName(err))
		return errUnknownOption
	})

	root.SetArgs(args)
	switch err := root.Execute(); {
	case err == nil:
		return 0
	case errors.Is(err, errUnknownOption), errors.Is(err, errUsage):
		return 2
	default:
		var ee exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		return 1
	}
}

// printHelp writes the bare-invocation help, including the embedded box names.
func printHelp(w io.Writer, boxes []string) {
	fmt.Fprint(w, `bsb - podman sandbox launcher

usage: bsb [flags] <box|all> <start|stop|exec|ls> [dir...]

commands:
  start   create (if needed) and start the box container, without attaching
  stop    remove the box container
  exec    attach to the running box container
  ls      list started box containers (box and container name)

boxes:
`)
	for _, b := range boxes {
		fmt.Fprintf(w, "  %s\n", b)
	}
	fmt.Fprint(w, `
"all" instead of a box name makes stop and ls act on every bsb container.
`)
}

// exportAppName puts the spec app name into the launcher's own environment.
// Helpers podman spawns (e.g. the pasta netns helper) inherit the podman
// process env, not the container -e env, so the variable must be exported
// here to reach them.
func exportAppName(s spec.Spec) {
	os.Setenv("APP_NAME", s.AppName)
}

func exitCodeErr(code int) error {
	if code == 0 {
		return nil
	}
	return exitError{code}
}

// runner executes podman commands, honoring the output modes: --dry-run
// prints each command to out and runs nothing; --verbose prints each command
// to stderr before running it and its exit code after. Dry-run wins if both
// are set.
type runner struct {
	dryRun  bool
	verbose bool
	out     io.Writer
}

func (r *runner) show(args []string) {
	switch {
	case r.dryRun:
		printBlock(r.out, args)
	case r.verbose:
		podman.PrintArgs(os.Stderr, args)
	}
}

func (r *runner) showLoad(stream string) {
	if r.dryRun {
		fmt.Fprintf(r.out, "%s | podman load -q\n\n", stream)
	} else if r.verbose {
		fmt.Fprintf(os.Stderr, "%s | podman load -q\n", stream)
	}
}

func (r *runner) report(code int) {
	if r.verbose && !r.dryRun {
		fmt.Fprintf(os.Stderr, "  -> exit %d\n", code)
	}
}

// run executes a mutating command with stdio wired through.
func (r *runner) run(args ...string) int {
	r.show(args)
	if r.dryRun {
		return 0
	}
	code := podman.RunExit(args...)
	r.report(code)
	return code
}

// silent executes a command discarding its output (prune, stale rm).
func (r *runner) silent(args ...string) int {
	r.show(args)
	if r.dryRun {
		return 0
	}
	code := podman.RunSilent(args...)
	r.report(code)
	return code
}

// query runs a read-only command and returns its trimmed stdout.
func (r *runner) query(args ...string) (string, error) {
	r.show(args)
	out, err := podman.Query(args...)
	r.report(podman.ExitCode(err))
	return out, err
}

// loadImage streams the image tarball into podman load.
func (r *runner) loadImage(stream string) int {
	r.showLoad(stream)
	if r.dryRun {
		return 0
	}
	code := podman.LoadImage(stream)
	r.report(code)
	return code
}

// printBlock writes one podman command line for --dry-run, followed by a
// blank line separating it from the next command.
func printBlock(w io.Writer, args []string) {
	podman.PrintArgs(w, args)
	fmt.Fprintln(w)
}

func stdoutIsTTY() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func runStop(prog, box string, s spec.Spec, dirs, unsafeBinds []string, dryRun, verbose bool, out io.Writer) int {
	r := &runner{dryRun: dryRun, verbose: verbose, out: out}
	unsafe, err := podman.ValidateUnsafeBinds(unsafeBinds)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	name, _, _, err := naming.Resolve(box, dirs, unsafe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	if _, err := r.query(podman.ContainerExistsArgs(name)...); err != nil {
		fmt.Fprintf(os.Stderr, "%s: no container %s\n", prog, name)
		return 1
	}
	return r.run(podman.RemoveArgs(name)...)
}

// runStopAll removes every bsb-managed container (label app=bsb).
func runStopAll(prog string, dryRun, verbose bool, out io.Writer) int {
	r := &runner{dryRun: dryRun, verbose: verbose, out: out}
	names, err := r.query(podman.ListArgs(podman.AppLabel, "{{.Names}}")...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 1
	}
	for _, name := range strings.Fields(names) {
		if code := r.run(podman.RemoveArgs(name)...); code != 0 {
			return code
		}
	}
	return 0
}

// runLs lists the started containers of one box as "box container" lines.
func runLs(prog, box string, dryRun, verbose bool, out io.Writer) int {
	r := &runner{dryRun: dryRun, verbose: verbose, out: out}
	names, err := r.query(podman.ListArgs("box="+box, "{{.Names}}")...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 1
	}
	for _, name := range strings.Fields(names) {
		fmt.Fprintf(out, "%s %s\n", box, name)
	}
	return 0
}

// runLsAll lists every bsb-managed container as "box container" lines, the
// box taken from each container's box label.
func runLsAll(prog string, dryRun, verbose bool, out io.Writer) int {
	r := &runner{dryRun: dryRun, verbose: verbose, out: out}
	lines, err := r.query(podman.ListArgs(podman.AppLabel, `{{.Label "box"}} {{.Names}}`)...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 1
	}
	fmt.Fprint(out, lines)
	if lines != "" {
		fmt.Fprintln(out)
	}
	return 0
}

// runExec attaches to the running box container derived from dirs.
func runExec(prog, box string, s spec.Spec, dirs, unsafeBinds []string, dryRun, verbose bool, out io.Writer) int {
	r := &runner{dryRun: dryRun, verbose: verbose, out: out}
	unsafe, err := podman.ValidateUnsafeBinds(unsafeBinds)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	name, project, _, err := naming.Resolve(box, dirs, unsafe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	if _, err := r.query(podman.ContainerExistsArgs(name)...); err != nil {
		fmt.Fprintf(os.Stderr, "%s: no container %s\n", prog, name)
		return 1
	}
	if running, err := r.query(podman.InspectRunningArgs(name)...); err != nil || running != "true" {
		fmt.Fprintf(os.Stderr, "%s: container %s is not running\n", prog, name)
		return 1
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, prog+":", err)
		return 1
	}
	return r.run(podman.ExecArgs(name, project, stdoutIsTTY(), self)...)
}

func runStart(prog, box string, s spec.Spec, dirs, roBinds, unsafeBinds, packages []string, dryRun, verbose bool, out io.Writer) int {
	r := &runner{dryRun: dryRun, verbose: verbose, out: out}
	unsafe, err := podman.ValidateUnsafeBinds(unsafeBinds)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	for _, d := range unsafeBinds {
		fmt.Fprintf(os.Stderr, "%s: warning: --unsafe-bind mounts %s read-write into the sandbox\n", prog, d)
	}
	name, project, projects, err := naming.Resolve(box, dirs, unsafe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	if err := podman.CheckBlockedProjects(projects, unsafe, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME")); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", prog, err)
		return 2
	}
	uid := strconv.Itoa(os.Getuid())

	// resolve CLI extras before any podman command so a bad attr aborts early
	extraPath, err := resolvePackages(prog, s, packages, r)
	if err != nil {
		fmt.Fprintln(os.Stderr, prog+":", err)
		return 1
	}
	devPath, devEnv, err := resolveDevShells(prog, s, projects, r)
	if err != nil {
		fmt.Fprintln(os.Stderr, prog+":", err)
		return 1
	}
	extraPath = append(extraPath, devPath...)

	// reap leftover stopped containers; running ones may belong to other
	// sessions, so they are left alone
	r.silent(podman.PruneArgs()...)

	if _, err := r.query(podman.ImageExistsArgs(s.Image)...); err != nil {
		if code := r.loadImage(s.ImageStream); code != 0 {
			return code
		}
	}

	start := false
	if _, err := r.query(podman.ContainerExistsArgs(name)...); err != nil {
		start = true
	} else if running, err := r.query(podman.InspectRunningArgs(name)...); err != nil || running != "true" {
		// leftover from a stopped container or a killed podman, so rebuild
		// it with the current image, mounts and working directory instead of
		// resuming stale state
		r.silent(podman.RemoveArgs(name)...)
		start = true
	}

	// CLI extras and the devShell env only take effect when the container is
	// (re)created; starting an already running one would silently drop them
	devApplied := len(devPath) > 0 || len(devEnv) > 0
	if !start && (len(roBinds) > 0 || len(unsafeBinds) > 0 || len(packages) > 0 || devApplied) {
		fmt.Fprintf(os.Stderr, "%s: warning: --ro-bind/--unsafe-bind/--package and the devShell env only apply when the container is created; %s is already running, stop it first with: %s %s stop %s\n", prog, name, prog, box, strings.Join(dirs, " "))
	}

	if start {
		envs, err := podman.EnvArgs(s, os.Environ(), extraPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, prog+":", err)
			return 1
		}
		// devShell vars go first so spec/envFile entries win on conflict
		// (podman applies the last -e for a duplicated key)
		envs = append(devEnv, envs...)
		mounts, err := podman.Mounts(s.MountsRO, s.MountsRW, s.MountsTry, s.MountsTryRO, projects, !dryRun)
		if err != nil {
			fmt.Fprintln(os.Stderr, prog+":", err)
			return 1
		}
		mounts = append(mounts, podman.ExtraROMounts(roBinds)...)
		mounts = append(mounts, podman.UnsafeMounts(unsafeBinds)...)
		if code := r.run(podman.RunArgs(s, box, name, project, envs, mounts, uid)...); code != 0 {
			return code
		}
	}
	return 0
}

// resolvePackages realises each --package name from the pinned nixpkgs and
// returns the package bin dirs to insert into the container PATH. Resolution
// runs even in dry-run so the printed PATH is the real one; the nix command
// itself is shown in dry-run/verbose mode.
func resolvePackages(prog string, s spec.Spec, names []string, r *runner) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}
	if s.NixpkgsPath == "" {
		return nil, errors.New("--package requires nixpkgsPath in the spec")
	}
	var extra []string
	for _, name := range names {
		ref := nix.Ref(s.NixpkgsPath, name)
		line := "nix " + strings.Join(nix.BuildArgs(ref), " ")
		if r.dryRun {
			fmt.Fprintln(r.out, line)
			fmt.Fprintln(r.out)
		} else if r.verbose {
			fmt.Fprintln(os.Stderr, line)
		}
		outs, err := nix.Resolve(ref)
		if err != nil {
			return nil, fmt.Errorf("%w (hint: --package takes a top-level nixpkgs attr name, e.g. --package systemd)", err)
		}
		// multi-output packages (systemd) keep binaries in the "out" output,
		// which is not necessarily first: take every output that has a bin
		added := false
		for _, out := range outs {
			bin := filepath.Join(out, "bin")
			if fi, statErr := os.Stat(bin); statErr == nil && fi.IsDir() {
				extra = append(extra, bin)
				added = true
			}
		}
		if !added {
			fmt.Fprintf(os.Stderr, "%s: warning: package %s has no bin dir, skipped\n", prog, name)
		}
	}
	return extra, nil
}

// resolveDevShells merges the nix devShell environments of all project dirs
// that have a flake.nix. The first project wins on conflicting variables; a
// dir whose flake has no devShell (or fails to evaluate) is warned about and
// skipped - it stays a plain bind. Each flake's nixpkgs input is overridden
// with the spec's pinned (system) nixpkgs so no fresh nixpkgs is fetched.
func resolveDevShells(prog string, s spec.Spec, projects []string, r *runner) (path, env []string, err error) {
	seen := map[string]bool{}
	for _, p := range projects {
		if p == "" {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(p, "flake.nix")); statErr != nil {
			continue
		}
		line := "nix " + strings.Join(nix.PrintDevEnvArgs(p, s.NixpkgsPath), " ")
		if r.dryRun {
			fmt.Fprintln(r.out, line)
			fmt.Fprintln(r.out)
		} else if r.verbose {
			fmt.Fprintln(os.Stderr, line)
		}
		data, resolveErr := nix.PrintDevEnv(p, s.NixpkgsPath)
		if resolveErr != nil {
			if errors.Is(resolveErr, exec.ErrNotFound) {
				return nil, nil, resolveErr
			}
			fmt.Fprintf(os.Stderr, "%s: warning: %s has no usable devShell, binding only: %v\n", prog, p, resolveErr)
			continue
		}
		dp, de, parseErr := nix.DevEnv(data)
		if parseErr != nil {
			fmt.Fprintf(os.Stderr, "%s: warning: cannot parse dev env of %s: %v\n", prog, p, parseErr)
			continue
		}
		path = append(path, dp...)
		for _, kv := range de {
			k, _, _ := strings.Cut(kv, "=")
			if seen[k] {
				continue
			}
			seen[k] = true
			env = append(env, kv)
		}
	}
	return path, env, nil
}

func optionName(err error) string {
	if name, ok := strings.CutPrefix(err.Error(), "unknown flag: "); ok {
		return name
	}
	return err.Error()
}
