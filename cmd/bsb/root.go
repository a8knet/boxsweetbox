package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"bsb/internal/inner"
	"bsb/internal/meta"
	"bsb/internal/podman"
	"bsb/internal/spec"
)

// errUsage marks command-line usage errors; they exit with code 2.
var errUsage = errors.New("usage error")

// unsafeBindUsage is the --unsafe-bind flag help (start only since the
// container-ID workflow). Kept to one line: fang does not wrap flag
// descriptions, the blocklist details live in the start Long text.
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
// box, the "all" pseudo-box, and the "boxes" listing command. Boxes are runtime
// data from the embedded specs, so the tree is generated at startup rather
// than declared statically; cobra then provides per-subcommand help, usage
// errors and shell completion natively.
func newRootCmd() *cobra.Command {
	var dryRun dryRunMode
	var verbose, innerMode bool

	root := &cobra.Command{
		Use:   prog,
		Short: "Podman sandbox launcher",
		Long: prog + " manages the podman sandboxes of the embedded boxes (" + strings.Join(spec.Boxes(), ", ") + "): " +
			"start creates and starts a box container for the given project dirs without attaching, " +
			"exec attaches to the running container, stop removes it, ls lists started boxes; " +
			"boxes lists the configured boxes.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          rootArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if innerMode {
				return inner.Run()
			}
			return cmd.Help()
		},
	}
	root.PersistentFlags().Var(&dryRun, "dry-run", "preview: ro (default, read-only) or live (Nix writes); use =MODE")
	root.PersistentFlags().Lookup("dry-run").NoOptDefVal = "ro"
	root.PersistentFlags().BoolVar(&verbose, "verbose", false, "print each podman command and exit code (ignored with --dry-run)")
	root.Flags().BoolVar(&innerMode, "inner", false, "in-container entry point (internal)")
	_ = root.Flags().MarkHidden("inner")
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		// keep pflag's message ("unknown flag: ..."): fang recognizes the
		// prefix as a usage error and suggests --help
		return usageError{err}
	})

	for _, box := range spec.Boxes() {
		root.AddCommand(newBoxCmd(box, &dryRun, &verbose))
	}
	root.AddCommand(newAllCmd(&dryRun, &verbose), newBoxesCmd())
	return root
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
// --show-spec) plus the start/stop/exec/ls subcommands. The group is runnable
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
	cmd.Flags().BoolVar(&showSpec, "show-spec", false, "print the embedded spec JSON of the box and exit")
	cmd.AddCommand(
		newStartCmd(box, dryRun, verbose),
		newStopCmd(box, dryRun, verbose),
		newExecCmd(box, dryRun, verbose),
		newLsCmd(box, dryRun, verbose),
	)
	return cmd
}

func newStartCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	var roBinds, unsafeBinds, packages, devShells []string

	cmd := &cobra.Command{
		Use:   "start [dir...]",
		Short: "Create (if needed) and start the box container, without attaching",
		Long: "Create (if needed) and start the box container for the given project dirs, without attaching. " +
			"The first dir is the project and workdir; only its devShell is used by default. " +
			"Additional dirs are plain mounts unless selected with --devshell. " +
			"The container name is derived from the dirs, so the same dir set always lands in the same container. " +
			"Prints the container ID on success; pass it to exec and stop. " +
			"--package names a top-level attr of the pinned nixpkgs, resolved on the host with nix build; " +
			"--ro-bind dirs missing on the host are skipped. Project dirs on the blocklist " +
			"(/, $HOME, $XDG_CONFIG_HOME) are refused unless passed via --unsafe-bind.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSpec(box)
			if err != nil {
				return err
			}
			return exitCodeErr(runStart(
				prog, box, s, args, roBinds, unsafeBinds, packages, devShells,
				*dryRun, *verbose, cmd.OutOrStdout(),
			))
		},
	}
	cmd.Flags().StringArrayVar(&roBinds, "ro-bind", nil, "bind an extra host directory read-only (repeatable)")
	cmd.Flags().StringArrayVar(&unsafeBinds, "unsafe-bind", nil, unsafeBindUsage)
	cmd.Flags().StringArrayVar(&packages, "package", nil, "add a nixpkgs package to the sandbox PATH (repeatable)")
	cmd.Flags().StringArrayVar(&devShells, "devshell", nil, "include devShell env and packages from a mounted dir (repeatable)")
	return cmd
}

func newStopCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:               "stop <container-id>",
		Short:             "Remove the container with the given ID",
		Long:              "Remove the container with the given ID, as printed by start and listed by ls.",
		Args:              usageArgs(cobra.ExactArgs(1)),
		ValidArgsFunction: completeContainerIDs(box),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return exitCodeErr(runStop(prog, box, args[0], *dryRun, *verbose, cmd.OutOrStdout()))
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

// completeContainerIDs completes the box's container IDs for exec and stop:
// one podman call per invocation, silent empty result on failure (completion
// must never error loudly).
func completeContainerIDs(box string) cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		out, err := podman.Query(podman.ListArgs("box="+box, psMetaFormat)...)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return parseContainerCompletions(out, toComplete), cobra.ShellCompDirectiveNoFileComp
	}
}

func newExecCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "exec <container-id>",
		Short: "Attach to the running container",
		Long: "Attach to the running container with the given ID, as printed by start and listed by ls; " +
			"fails if it is not running. The working dir comes from the container's meta label.",
		Args:              usageArgs(cobra.ExactArgs(1)),
		ValidArgsFunction: completeContainerIDs(box),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return exitCodeErr(runExec(prog, box, args[0], *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
}

func newLsCmd(box string, dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List started containers with their meta",
		Long: "List the box's started containers: ID, project dir, mounts with modes and " +
			"packages, read from each container's meta label.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := loadSpec(box); err != nil {
				return err
			}
			return exitCodeErr(runLs(prog, box, *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
}

// newAllCmd builds the "all" pseudo-box: stop and ls act on every bsb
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
	cmd.AddCommand(newAllStopCmd(dryRun, verbose), newAllLsCmd(dryRun, verbose))
	return cmd
}

func newAllStopCmd(dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Remove every bsb container",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return exitCodeErr(runStopAll(prog, *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
}

func newAllLsCmd(dryRun *dryRunMode, verbose *bool) *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List every bsb container",
		Long: "List every bsb container as compact box-and-name lines; " +
			"use bsb <box> ls for per-container details.",
		Args: usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			return exitCodeErr(runLsAll(prog, *dryRun, *verbose, cmd.OutOrStdout()))
		},
	}
}

// loadSpec reads the embedded spec of box and exports its app name into the
// launcher's own environment.
func loadSpec(box string) (spec.Spec, error) {
	s, err := spec.Load(box)
	if err != nil {
		return spec.Spec{}, fmt.Errorf("cannot load spec of box %s: %w", box, err)
	}
	exportAppName(s)
	return s, nil
}

// exportAppName puts the spec app name into the launcher's own environment.
// Helpers podman spawns (e.g. the pasta netns helper) inherit the podman
// process env, not the container -e env, so the variable must be exported
// here to reach them.
func exportAppName(s spec.Spec) {
	os.Setenv("BSB_APP", s.AppName)
}
