package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"bsb/internal/entrypoint"
	"bsb/internal/meta"
	"bsb/internal/podman"
	"bsb/internal/spec"
)

// errUsage marks command-line usage errors; they exit with code 2.
var errUsage = errors.New("usage error")

// unsafeBindUsage is the --unsafe-bind flag help (up only since the
// container-ref workflow). Kept to one line: fang does not wrap flag
// descriptions, the blocklist details live in the up Long text.
const unsafeBindUsage = "bind a host directory read-write, bypassing the blocklist"

// usageError marks err as a usage error while keeping its message unchanged.
type usageError struct{ err error }

func (e usageError) Error() string        { return e.err.Error() }
func (e usageError) Unwrap() error        { return e.err }
func (e usageError) Is(target error) bool { return target == errUsage }

// usageArgs wraps a positional-args validator so its failures are usage
// errors (exit code 2) instead of generic runtime errors.
func usageArgs(v cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := v(cmd, args); err != nil {
			return usageError{err}
		}
		return nil
	}
}

// rejectNoopOutputFlags rejects output flags on execution paths that do not
// use them. Help and completion bypass these RunE checks by convention.
func rejectNoopOutputFlags(cmd *cobra.Command) error {
	for _, name := range []string{"dry-run", "verbose"} {
		if cmd.Root().PersistentFlags().Changed(name) {
			return usageError{fmt.Errorf("--%s is not supported by %s", name, cmd.CommandPath())}
		}
	}
	return nil
}

// dryRunMode controls whether a command previews its podman mutations and how
// much host state that preview may inspect or realize.
type dryRunMode string

const (
	dryRunOff  dryRunMode = ""
	dryRunRO   dryRunMode = "ro"
	dryRunLive dryRunMode = "live"
)

// Set implements pflag.Value. The flag's NoOptDefVal supplies "ro" for a bare
// --dry-run, so an explicit empty value is rejected like any other bad mode.
func (m *dryRunMode) Set(value string) error {
	switch dryRunMode(value) {
	case dryRunRO, dryRunLive:
		*m = dryRunMode(value)
		return nil
	default:
		return fmt.Errorf("invalid dry-run mode %q (want ro or live)", value)
	}
}

func (m *dryRunMode) String() string {
	if m == nil {
		return ""
	}
	return string(*m)
}

func (m *dryRunMode) Type() string { return "mode" }

func (m dryRunMode) enabled() bool  { return m != dryRunOff }
func (m dryRunMode) readOnly() bool { return m == dryRunRO }

// newRootCmd builds the whole command tree: the root, one group per embedded
// box, the "all" pseudo-box, the "boxes" listing command, and the hidden
// entrypoint. Boxes are runtime data from the embedded specs, so the tree is
// generated at startup rather than declared statically; cobra then provides
// per-subcommand help, usage
// errors and shell completion natively.
func newRootCmd() *cobra.Command {
	var dryRun dryRunMode
	var verbose bool

	root := &cobra.Command{
		Use:   prog,
		Short: "Podman sandbox launcher",
		Long: prog + " manages the podman sandboxes of the embedded boxes (" + strings.Join(spec.Boxes(), ", ") + "): " +
			"up creates or reuses a box container for the given project dirs, enter opens an interactive shell, " +
			"exec runs a command, down removes a container, ls lists started boxes; " +
			"select dry-run modes with --dry-run=MODE; boxes lists the configured boxes.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          rootArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	root.PersistentFlags().Var(&dryRun, "dry-run", "ro=read-only (default), live=Nix writes")
	root.PersistentFlags().Lookup("dry-run").NoOptDefVal = "ro"
	root.PersistentFlags().BoolVar(&verbose, "verbose", false, "log commands and exit codes; dry-run wins")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		// keep pflag's message ("unknown flag: ..."): fang recognizes the
		// prefix as a usage error and suggests --help
		return usageError{err}
	})

	for _, box := range spec.Boxes() {
		root.AddCommand(newBoxCmd(box, &dryRun, &verbose))
	}
	root.AddCommand(newAllCmd(&dryRun, &verbose), newBoxesCmd(), newEntrypointCmd())
	return root
}

// newEntrypointCmd builds the hidden internal command used only through
// podman exec with the launcher marker.
func newEntrypointCmd() *cobra.Command {
	return &cobra.Command{
		Use:    entrypoint.Command,
		Short:  "Run the internal interactive-shell entrypoint",
		Hidden: true,
		Args:   usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rejectNoopOutputFlags(cmd); err != nil {
				return err
			}
			return entrypoint.Run()
		},
	}
}

// rootArgs rejects leftover positional args on the root: command traversal
// consumes the box name and the subcommand, so anything left is an unknown
// box. The message starts with "unknown command" so fang recognizes it as
// a usage error and suggests --help.
func rootArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	return usageError{fmt.Errorf("unknown command %q for %q (known boxes: %s, or \"all\" and \"boxes\")", args[0], cmd.CommandPath(), strings.Join(spec.Boxes(), ", "))}
}

// newBoxCmd builds the group of one embedded box: the group itself (help, or
// --show-spec) plus the up/down/enter/exec/ls subcommands. The group is runnable
// so its args validator rejects stray arguments; a non-runnable group would
// silently print help and exit 0 on "bsb <box> <dir>".
func newBoxCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var showSpec bool

	cmd := &cobra.Command{
		Use:   box,
		Short: "Manage the " + box + " sandbox",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if showSpec {
				if err := rejectNoopOutputFlags(cmd); err != nil {
					return err
				}
				data, err := spec.JSON(box)
				if err != nil {
					return err
				}
				fmt.Fprint(cmd.OutOrStdout(), string(data))
				return nil
			}
			return cmd.Help()
		},
	}
	cmd.Flags().BoolVar(&showSpec, "show-spec", false, "print the box spec JSON and exit")
	cmd.AddCommand(
		newUpCmd(box, dryRun, verbose),
		newDownCmd(box, dryRun, verbose),
		newEnterCmd(box, dryRun, verbose),
		newExecCmd(box, dryRun, verbose),
		newLsCmd(box, dryRun, verbose),
	)
	return cmd
}

const containerRefHelp = "A ref is a full container name or any unique dash-aligned suffix within this box; " +
	"podman hex IDs are not accepted."

func newUpCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var roBinds, unsafeBinds, packages, devShells []string
	var recreate bool

	cmd := &cobra.Command{
		Use:   "up <project> [extra-dir...]",
		Short: "Ensure the box container is running",
		Long: "Create and start the box container for the given project dirs, reuse it when already running, " +
			"or recreate it when stopped, without attaching. " +
			"The project dir is required explicitly; bsb never defaults to the current directory. " +
			"It is the workdir, and only its devShell is used by default. " +
			"Additional dirs are plain mounts unless selected with --devshell. " +
			"The container name derives from the project dir; other settings form a configuration revision. " +
			"If an existing container has a different revision, up stops; rerun with --recreate to replace it. " +
			"Prints the container name on success; pass it as a ref to enter, exec, or down. " +
			containerRefHelp + " " +
			"--package names a top-level attr of the pinned nixpkgs, resolved on the host with nix build; " +
			"--ro-bind dirs missing on the host are skipped. Project dirs on the blocklist " +
			"(/, $HOME, $XDG_CONFIG_HOME) are refused unless passed via --unsafe-bind.",
		Args: usageArgs(cobra.MinimumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSpec(box)
			if err != nil {
				return err
			}
			return exitCodeErr(runUp(
				prog, box, s, args, roBinds, unsafeBinds, packages, devShells, recreate,
				*dryRun, *verbose, cmd.OutOrStdout(),
			))
		},
	}
	cmd.Flags().StringArrayVar(&roBinds, "ro-bind", nil, "bind an extra host directory read-only (repeatable)")
	cmd.Flags().StringArrayVar(&unsafeBinds, "unsafe-bind", nil, unsafeBindUsage)
	cmd.Flags().StringArrayVar(&packages, "package", nil, "add a nixpkgs package to the sandbox PATH (repeatable)")
	cmd.Flags().StringArrayVar(&devShells, "devshell", nil, "include devShell env and packages from a mounted dir (repeatable)")
	cmd.Flags().BoolVar(&recreate, "recreate", false, "replace the container and delete its writable layer")
	return cmd
}

func newDownCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "down <ref>",
		Short: "Force-remove the container",
		Long: "Force-remove the container resolved from the given ref. " + containerRefHelp + " " +
			"This permanently deletes its writable layer and metadata.",
		Args:              usageArgs(cobra.ExactArgs(1)),
		ValidArgsFunction: completeContainerRefs(box),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return exitCodeErr(runDown(prog, box, args[0], *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
}

// parseContainerCompletions turns podman container ls output in
// psMetaFormat into completion candidates. The project and status form the
// description; containers without decodable meta get the status alone.
func parseContainerCompletions(out, toComplete string) []string {
	var comps []string
	for _, row := range psRows(out, 3) {
		name, metaJSON, status := row[0], row[1], row[2]
		if !strings.HasPrefix(name, toComplete) {
			continue
		}
		desc := status
		if m, err := meta.Decode(metaJSON); err == nil {
			desc = m.Project + " (" + status + ")"
		}
		comps = append(comps, cobra.CompletionWithDesc(name, desc))
	}
	return comps
}

// completeContainerRefs completes the box's container refs for down, enter, and exec:
// one podman call per invocation, silent empty result on failure (completion
// must never error loudly).
func completeContainerRefs(box string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		out, err := podman.Query(podman.ListArgs("box="+box, psMetaFormat)...)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return parseContainerCompletions(out, toComplete), cobra.ShellCompDirectiveNoFileComp
	}
}

// completeFirstContainerRef completes only the ref argument of exec;
// command names and their arguments must not receive container completions.
func completeFirstContainerRef(box string) cobra.CompletionFunc {
	complete := completeContainerRefs(box)
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, cobra.ShellCompDirectiveDefault
		}
		return complete(cmd, args, toComplete)
	}
}

func newEnterCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "enter <ref>",
		Short: "Open an interactive shell",
		Long: "Open the default interactive shell (fish) in the running container resolved from the given ref; " +
			"fails if it is not running. " + containerRefHelp + " " +
			"The working dir comes from the container's meta label.",
		Args:              usageArgs(cobra.ExactArgs(1)),
		ValidArgsFunction: completeContainerRefs(box),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return exitCodeErr(runEnter(prog, box, args[0], *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
}

func splitExecArgs(args []string) (string, []string, error) {
	if len(args) < 2 {
		return "", nil, errors.New("exec requires a ref and a command")
	}
	command := args[1:]
	if command[0] == "--" {
		command = command[1:]
	}
	if len(command) == 0 {
		return "", nil, errors.New("exec requires a command after --")
	}
	if command[0] == "" {
		return "", nil, errors.New("exec command must not be empty")
	}
	return args[0], command, nil
}

func validateExecArgs(_ *cobra.Command, args []string) error {
	_, _, err := splitExecArgs(args)
	return err
}

func newExecCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var interactive, tty bool
	cmd := &cobra.Command{
		Use:   "exec <ref> -- <command> [args...]",
		Short: "Run a command in the container",
		Long: "Run a command with its arguments in the running container resolved from the given ref; " +
			"fails if it is not running. " + containerRefHelp + " " +
			"The container's configured workdir applies. Bsb flags must precede the ref; " +
			"later arguments belong to the command. Use -- to separate the command explicitly.",
		Args:              usageArgs(validateExecArgs),
		ValidArgsFunction: completeFirstContainerRef(box),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, command, err := splitExecArgs(args)
			if err != nil {
				return usageError{err}
			}
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return exitCodeErr(runExec(prog, box, ref, command, interactive, tty, *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
	// Stop parsing bsb flags at the ref so command flags such as
	// --dry-run and --help always reach the command, with or without a separator.
	cmd.Flags().SetInterspersed(false)
	cmd.Flags().BoolVarP(&interactive, "interactive", "i", false, "keep stdin open for the command")
	cmd.Flags().BoolVarP(&tty, "tty", "t", false, "allocate a pseudo-TTY for the command")
	return cmd
}

const lsFormatHelp = "With --format, evaluate a Go template once per container. Fields: " +
	".Box, .Name, .Status, .Project, .Mounts (each with .Src and .Mode), .Packages, and .Revision. " +
	"Containers without usable metadata have empty metadata fields. A newline is added when the " +
	"template does not end with one. The json function emits one JSON object per container " +
	"(JSON Lines), as in --format '{{json .}}'."

const lsFormatFlagHelp = "Go template per container; json helper emits JSON Lines"

func newLsCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List started containers with their meta",
		Long: "List the box's started containers: name, project dir, mounts with modes and " +
			"packages, read from each container's meta label.\n\n" + lsFormatHelp,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return runLs(box, *dryRun, *verbose, format, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&format, "format", "", lsFormatFlagHelp)
	return cmd
}

// newAllCmd builds the "all" pseudo-box: down and ls act on every bsb
// container regardless of box and take no project dirs. Like the box groups
// it is runnable so stray arguments are rejected instead of silently
// printing help.
func newAllCmd(dryRun *dryRunMode, verbose *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "all",
		Short: "Act on every bsb container, regardless of box",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	cmd.AddCommand(newAllDownCmd(dryRun, verbose), newAllLsCmd(dryRun, verbose))
	return cmd
}

func newAllDownCmd(dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "down",
		Short: "Force-remove every bsb container",
		Long: "Force-remove every bsb container after confirmation. " +
			"Interactive use prompts; non-interactive use requires --yes. Dry-run never prompts.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return exitCodeErr(runDownAll(prog, *dryRun, *verbose, yes, cmd.OutOrStdout()))
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "skip confirmation; required for non-interactive use")
	return cmd
}

func newAllLsCmd(dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var format string
	cmd := &cobra.Command{
		Use:   "ls",
		Short: "List every bsb container",
		Long: "List every bsb container as compact box-and-name lines; " +
			"use bsb <box> ls for per-container details.\n\n" + lsFormatHelp,
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLsAll(*dryRun, *verbose, format, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&format, "format", "", lsFormatFlagHelp)
	return cmd
}

// loadSpec reads the embedded spec of box and exports its app name into the
// launcher's own environment.
func loadSpec(box string) (spec.Spec, error) {
	s, err := spec.Load(box)
	if err != nil {
		return spec.Spec{}, fmt.Errorf("cannot load spec of box %s: %w", box, err)
	}
	if err := exportAppName(s); err != nil {
		return spec.Spec{}, fmt.Errorf("export app name for box %s: %w", box, err)
	}
	return s, nil
}

// exportAppName puts the spec app name into the launcher's own environment.
// Helpers podman spawns (e.g. the pasta netns helper) inherit the podman
// process env, not the container -e env, so the variable must be exported
// here to reach them.
func exportAppName(s spec.Spec) error {
	if err := os.Setenv("BSB_APP", s.AppName); err != nil {
		return fmt.Errorf("set BSB_APP: %w", err)
	}
	return nil
}
