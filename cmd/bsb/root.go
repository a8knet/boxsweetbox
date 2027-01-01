package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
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
	for _, name := range []string{"dry-run", "verbose", "backend"} {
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

// backendMode selects a runtime explicitly, or leaves selection to the box
// spec. The empty value preserves the original Podman default.
type backendMode string

const (
	backendAuto    backendMode = ""
	backendPodman  backendMode = "podman"
	backendMicrovm backendMode = "microvm"
)

func (m *backendMode) Set(value string) error {
	switch backendMode(value) {
	case backendPodman, backendMicrovm:
		*m = backendMode(value)
		return nil
	default:
		return fmt.Errorf("invalid backend %q (want podman or microvm)", value)
	}
}

func (m *backendMode) String() string {
	if m == nil {
		return ""
	}
	return string(*m)
}

func (m *backendMode) Type() string { return "backend" }

// cliOptions holds root persistent flag state for one command tree. Writers
// are invocation-specific and are supplied to newRunner inside RunE.
type cliOptions struct {
	dryRun  dryRunMode
	verbose bool
	backend backendMode
}

// bindFlags registers the root persistent flags without changing their
// parsing, validation, or no-option default behavior.
func (o *cliOptions) bindFlags(cmd *cobra.Command) {
	flags := cmd.PersistentFlags()
	flags.Var(&o.dryRun, "dry-run", "ro=read-only (default), live=Nix writes")
	flags.Lookup("dry-run").NoOptDefVal = "ro"
	flags.BoolVar(&o.verbose, "verbose", false, "log commands and exit codes; dry-run wins")
	flags.Var(&o.backend, "backend", "podman or microvm (default: spec or podman)")
}

func (o *cliOptions) backendFor(s spec.Spec) (backendMode, error) {
	if o.backend != backendAuto {
		return o.backend, nil
	}
	switch s.BackendName() {
	case string(backendPodman):
		return backendPodman, nil
	case string(backendMicrovm):
		return backendMicrovm, nil
	default:
		return backendAuto, fmt.Errorf("unknown backend %q in box spec", s.Backend)
	}
}

// newRootCmd builds the stable verb-first command tree. Box names are
// positional args rather than command groups, so they cannot collide with
// root commands during traversal.
func newRootCmd() *cobra.Command {
	var opts cliOptions

	root := &cobra.Command{
		Use:   prog,
		Short: "Sandbox launcher",
		Long: prog + " manages the sandboxes of the embedded boxes (" + strings.Join(spec.Boxes(), ", ") + "): " +
			"up <box> <project> creates or reuses an instance, down <ref>|all removes instances, " +
			"enter opens an interactive shell, exec runs a command, and ls [box|all] lists instances; " +
			"boxes lists configured boxes and prints their specs; select dry-run modes with --dry-run=MODE " +
			"and backends with --backend.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          rootArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	opts.bindFlags(root)
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		// keep pflag's message ("unknown flag: ..."): fang recognizes the
		// prefix as a usage error and suggests --help
		return usageError{err}
	})

	root.AddCommand(
		newUpCmd(&opts),
		newDownCmd(&opts),
		newEnterCmd(&opts),
		newExecCmd(&opts),
		newLsCmd(&opts),
		newBoxesCmd(),
		newEntrypointCmd(),
	)
	return root
}

// newEntrypointCmd builds the hidden internal command used only through
// podman exec with the launcher marker.
func newEntrypointCmd() *cobra.Command {
	return &cobra.Command{
		Use:    entrypoint.Command + " [shell]",
		Short:  "Run the internal interactive-shell entrypoint",
		Hidden: true,
		Args:   usageArgs(cobra.MaximumNArgs(1)),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rejectNoopOutputFlags(cmd); err != nil {
				return err
			}
			shell := ""
			if len(args) == 1 {
				shell = strings.TrimSpace(args[0])
				if shell == "" {
					return usageError{errors.New("entrypoint shell must not be empty")}
				}
			}
			return entrypoint.Run(shell)
		},
	}
}

// rootArgs rejects leftover positional args on the root. The message starts
// with "unknown command" so fang recognizes it as a usage error and suggests
// --help.
func rootArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	return usageError{fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())}
}

func knownBox(box string) bool {
	return slices.Contains(spec.Boxes(), box)
}

// validateBoxArg validates the first positional arg when present. Argument
// count requirements are composed separately with cobra's validators.
func validateBoxArg(_ *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	if !knownBox(args[0]) {
		return fmt.Errorf("unknown box %q (known boxes: %s)", args[0], strings.Join(spec.Boxes(), ", "))
	}
	return nil
}

func validateLsArg(cmd *cobra.Command, args []string) error {
	if len(args) > 0 && args[0] == "all" {
		return nil
	}
	return validateBoxArg(cmd, args)
}

func completeBoxNames(toComplete string) []string {
	var comps []string
	for _, box := range spec.Boxes() {
		if strings.HasPrefix(box, toComplete) {
			comps = append(comps, box)
		}
	}
	return comps
}

func completeUpArgs(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) == 0 {
		return completeBoxNames(toComplete), cobra.ShellCompDirectiveNoFileComp
	}
	return nil, cobra.ShellCompDirectiveDefault
}

func completeLsArgs(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	comps := completeBoxNames(toComplete)
	if strings.HasPrefix("all", toComplete) {
		comps = append([]string{cobra.CompletionWithDesc("all", "List every bsb container")}, comps...)
	}
	return comps, cobra.ShellCompDirectiveNoFileComp
}

const containerRefHelp = "A ref is a full container name or any unique dash-aligned suffix across all bsb boxes; " +
	"podman hex IDs are not accepted."

func newUpCmd(opts *cliOptions) *cobra.Command {
	var unsafeBinds, packages, devShells []string
	var recreate bool

	cmd := &cobra.Command{
		Use:   "up <box> <dir> [dir...]",
		Short: "Ensure the box container is running",
		Long: "Syntax: up <box> <project> [extra-dir...]. " +
			"A trailing :ro or :rw sets a dir's mount mode; the project defaults to rw and extra dirs to ro. " +
			"Create and start the box container for the given project dirs, reuse it when already running, " +
			"or recreate it when stopped, without attaching. " +
			"The project dir is required explicitly; bsb never defaults to the current directory. All dirs must exist. " +
			"It is the workdir, and only its devShell is used by default. " +
			"Additional dirs are plain mounts unless selected with --devshell. " +
			"The container name derives from the canonical project path without its mode suffix; " +
			"mount modes and other settings form a configuration revision. " +
			"If an existing container has a different revision, up stops; rerun with --recreate to replace it. " +
			"Prints the container name on success; pass it as a ref to enter, exec, or down. " +
			containerRefHelp + " " +
			"--package names a top-level attr of the pinned nixpkgs, resolved on the host with nix build; " +
			"Project dirs on the blocklist (/, $HOME, $XDG_CONFIG_HOME) are refused unless passed via --unsafe-bind.",
		Args:              usageArgs(cobra.MatchAll(cobra.MinimumNArgs(2), validateBoxArg)),
		ValidArgsFunction: completeUpArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			box := args[0]
			s, err := loadSpec(box)
			if err != nil {
				return err
			}
			backend, err := opts.backendFor(s)
			if err != nil {
				return err
			}
			if backend == backendPodman && s.BackendName() == string(backendMicrovm) {
				return usageError{errors.New("box spec requires microvm; --backend podman is incompatible")}
			}
			if backend == backendMicrovm {
				return runMicrovmUp(cmd, opts, box, s, args[1:], unsafeBinds, packages, devShells, recreate)
			}
			r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			return runUp(r, prog, box, s, args[1:], unsafeBinds, packages, devShells, recreate)
		},
	}
	cmd.Flags().StringArrayVar(&unsafeBinds, "unsafe-bind", nil, unsafeBindUsage)
	cmd.Flags().StringArrayVar(&packages, "package", nil, "add a nixpkgs package to the sandbox PATH (repeatable)")
	cmd.Flags().StringArrayVar(&devShells, "devshell", nil, "include devShell env and packages from a mounted dir (repeatable)")
	cmd.Flags().BoolVar(&recreate, "recreate", false, "replace the container and delete its writable layer")
	return cmd
}

func newDownCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "down <ref>|all",
		Short: "Remove one container, or all interactively",
		Long: "Force-remove the container resolved from the given ref. " + containerRefHelp + " " +
			"This permanently deletes its writable layer and metadata. " +
			"With all, force-remove every bsb container after interactive confirmation. " +
			"Real non-interactive bulk removal is forbidden; scripts should list refs and down them individually. " +
			"Dry-run never prompts.",
		Args:              usageArgs(cobra.ExactArgs(1)),
		ValidArgsFunction: completeDownArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "all" {
				if opts.backend == backendMicrovm {
					return runMicrovmDownAll(cmd, opts)
				}
				selected, err := microvmAnySelected(cmd, opts)
				if err != nil {
					return err
				}
				if selected {
					return runAutoDownAll(cmd, opts)
				}
				r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
				return runDownAll(r, prog)
			}
			selected, err := microvmRefSelected(cmd, opts, args[0])
			if err != nil {
				return err
			}
			if selected {
				return runMicrovmDown(cmd, args[0])
			}
			r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			return runDown(r, args[0])
		},
	}
}

func completeDownArgs(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	comps, directive := completeContainerRefs()(cmd, args, toComplete)
	if strings.HasPrefix("all", toComplete) {
		comps = append([]string{cobra.CompletionWithDesc("all", "Remove every bsb container (interactive only)")}, comps...)
	}
	return comps, directive
}

// parseContainerCompletions turns podman container ls output in
// psMetaFormat into completion candidates. The project and raw status detail
// form the description; containers without decodable meta get the detail alone.
func parseContainerCompletions(out, toComplete string) []string {
	var comps []string
	for _, row := range psRows(out, 4) {
		name, metaJSON, detail := row[0], row[1], row[3]
		if !strings.HasPrefix(name, toComplete) {
			continue
		}
		desc := detail
		if m, err := meta.Decode(metaJSON); err == nil {
			desc = m.Project + " (" + detail + ")"
		}
		comps = append(comps, cobra.CompletionWithDesc(name, desc))
	}
	return comps
}

// completeContainerRefs completes refs across every bsb-owned box with one
// podman call per invocation, silent empty result on failure.
func completeContainerRefs() cobra.CompletionFunc {
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		out, err := podman.Query(podman.ListArgs(podman.AppLabel, psMetaFormat)...)
		if err != nil {
			return nil, cobra.ShellCompDirectiveNoFileComp
		}
		return parseContainerCompletions(out, toComplete), cobra.ShellCompDirectiveNoFileComp
	}
}

// completeFirstContainerRef completes only the ref argument. Later arguments
// use laterDirective: file completion for exec commands, none for enter.
func completeFirstContainerRef(laterDirective cobra.ShellCompDirective) cobra.CompletionFunc {
	complete := completeContainerRefs()
	return func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if len(args) > 0 {
			return nil, laterDirective
		}
		return complete(cmd, args, toComplete)
	}
}

func newEnterCmd(opts *cliOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "enter <ref>",
		Short: "Open an interactive shell",
		Long: "Open the interactive shell recorded in the container metadata (" + entrypoint.DefaultShell + " by default). " +
			"The executable must be available inside the container. " +
			"Fails if the container is not running. " + containerRefHelp + " " +
			"The working dir comes from the container's meta label.",
		Args:              usageArgs(cobra.ExactArgs(1)),
		ValidArgsFunction: completeFirstContainerRef(cobra.ShellCompDirectiveNoFileComp),
		RunE: func(cmd *cobra.Command, args []string) error {
			selected, err := microvmRefSelected(cmd, opts, args[0])
			if err != nil {
				return err
			}
			if selected {
				return runMicrovmEnter(cmd, args[0])
			}
			r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			return runEnter(r, prog, args[0])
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

func newExecCmd(opts *cliOptions) *cobra.Command {
	var interactive, tty bool
	cmd := &cobra.Command{
		Use:   "exec <ref> -- <command>",
		Short: "Run a command in the container",
		Long: "Run a command with its arguments in the running container resolved from the given ref; " +
			"fails if it is not running. " + containerRefHelp + " " +
			"The container's configured workdir applies. Bsb flags must precede the ref; " +
			"later arguments belong to the command. Use -- to separate the command explicitly.",
		Args:              usageArgs(validateExecArgs),
		ValidArgsFunction: completeFirstContainerRef(cobra.ShellCompDirectiveDefault),
		RunE: func(cmd *cobra.Command, args []string) error {
			ref, command, err := splitExecArgs(args)
			if err != nil {
				return usageError{err}
			}
			selected, err := microvmRefSelected(cmd, opts, ref)
			if err != nil {
				return err
			}
			if selected {
				return runMicrovmExec(cmd, ref, command, interactive, tty)
			}
			r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			return runExec(r, ref, command, interactive, tty)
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
	".Box, .Name, .Backend, .Status, .Detail, .Project, .Mounts (each with .Src and .Mode), .Packages, and .Revision. " +
	".Status is running, stopped, paused, or unknown; .Detail preserves the backend's raw status text. " +
	"Containers without usable metadata have empty metadata fields. A newline is added when the " +
	"template does not end with one. The json function emits one JSON object per container " +
	"(JSON Lines), as in --format '{{json .}}'."

const lsFormatFlagHelp = "Go template per container; json helper emits JSON Lines"

const lsFilterFlagHelp = "filter rows by field=value or field!=value (repeatable)"

const lsFilterHelp = "With --filter, keep rows matching field=value or field!=value. Supported fields: " +
	lsFilterFieldList + ". Repeat --filter to require all conditions. Values are exact and case-sensitive; empty fields match !=."

func newLsCmd(opts *cliOptions) *cobra.Command {
	var format string
	var filterArgs []string
	cmd := &cobra.Command{
		Use:   "ls [box|all]",
		Short: "List started containers",
		Long: "List every bsb container as compact box-and-name lines by default. " +
			"With a box, list that box's containers in detailed blocks with name, project dir, mounts with modes, " +
			"and packages read from each container's meta label. With all, use the default compact output.\n\n" + lsFormatHelp + "\n\n" + lsFilterHelp,
		Args:              usageArgs(cobra.MatchAll(cobra.MaximumNArgs(1), validateLsArg)),
		ValidArgsFunction: completeLsArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			filters, err := parseLsFilters(filterArgs)
			if err != nil {
				return usageError{err}
			}
			all := len(args) == 0 || args[0] == "all"
			box := ""
			if !all {
				box = args[0]
				if _, err := loadSpec(box); err != nil {
					return err
				}
			}
			if opts.backend == backendMicrovm {
				return runMicrovmLs(cmd, box, format, all, filters)
			}
			selected, err := microvmAnySelected(cmd, opts)
			if err != nil {
				return err
			}
			if selected {
				return runAutoLs(cmd, opts, box, format, all, filters)
			}
			r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			if all {
				return runLsAll(r, format, filters)
			}
			return runLs(r, box, format, filters)
		},
	}
	cmd.Flags().StringVar(&format, "format", "", lsFormatFlagHelp)
	cmd.Flags().StringArrayVar(&filterArgs, "filter", nil, lsFilterFlagHelp)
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
