package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"bsb/internal/meta"
	"bsb/internal/microvm"
	"bsb/internal/podman"
	"bsb/internal/spec"
)

var microvmLauncherFactory = func(cmd *cobra.Command) (*microvm.Launcher, error) {
	store, err := microvm.DefaultStore()
	if err != nil {
		return nil, err
	}
	launcher, err := microvm.New(store, nil)
	if err != nil {
		return nil, err
	}
	launcher.Stdin = cmd.InOrStdin()
	launcher.Stdout = cmd.OutOrStdout()
	launcher.Stderr = cmd.ErrOrStderr()
	return launcher, nil
}

func microvmCLIError(err error) error {
	if err == nil {
		return nil
	}
	if code, ok := microvm.ErrorCode(err); ok {
		return exitError{code}
	}
	if errors.Is(err, microvm.ErrNotFound) || errors.Is(err, microvm.ErrAmbiguous) {
		return usageError{err}
	}
	return err
}

func microvmFileIsTerminal(file any) bool {
	f, ok := file.(*os.File)
	return ok && fileIsTerminal(f)
}

func warnMicrovmState(cmd *cobra.Command, err error) {
	fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: cannot inspect microvm state; using podman: %v\n", prog, err)
}

func microvmRefSelected(cmd *cobra.Command, opts *cliOptions, ref string) (bool, error) {
	switch opts.backend {
	case backendMicrovm:
		return true, nil
	case backendPodman:
		return false, nil
	}
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		warnMicrovmState(cmd, err)
		return false, nil
	}
	_, microErr := launcher.Store.Find(ref)
	if errors.Is(microErr, microvm.ErrNotFound) {
		return false, nil
	}
	if errors.Is(microErr, microvm.ErrAmbiguous) {
		return false, usageError{microErr}
	}
	if microErr != nil {
		warnMicrovmState(cmd, microErr)
		return false, nil
	}
	raw, err := podman.Query(podman.ListArgs(podman.AppLabel, psLsFormat)...)
	if err != nil {
		return false, fmt.Errorf("cannot check podman refs before selecting microvm; use --backend microvm: %w", err)
	}
	rows := parseLsRows(raw)
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = row.Name
	}
	_, podmanErr := matchContainerRef(names, ref)
	if podmanErr == nil {
		return false, usageError{fmt.Errorf("ambiguous ref %q across podman and microvm; use --backend podman or --backend microvm", ref)}
	}
	if !strings.HasPrefix(podmanErr.Error(), "no container matching") {
		return false, usageError{podmanErr}
	}
	return true, nil
}

func microvmAnySelected(cmd *cobra.Command, opts *cliOptions) (bool, error) {
	switch opts.backend {
	case backendMicrovm:
		return true, nil
	case backendPodman:
		return false, nil
	}
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		warnMicrovmState(cmd, err)
		return false, nil
	}
	instances, err := launcher.List()
	if err != nil {
		warnMicrovmState(cmd, err)
		return false, nil
	}
	return len(instances) != 0, nil
}

func microvmUpRevision(s spec.Spec, resolved resolvedUpDirs, desiredMeta meta.Meta, logicalMounts []string) (string, error) {
	envFileEntries, err := podman.ParseEnvFile(s.EnvFile)
	if err != nil {
		return "", err
	}
	return meta.Revision(upConfiguration{
		Version:        meta.Version,
		Spec:           s,
		Dirs:           resolved.ordered,
		EnvFileEntries: envFileEntries,
		Mounts:         logicalMounts,
		Meta:           desiredMeta,
	})
}

func runMicrovmUp(
	cmd *cobra.Command,
	opts *cliOptions,
	box string,
	s spec.Spec,
	dirs []string,
	unsafeBinds []string,
	packages []string,
	devShells []string,
	recreate bool,
) error {
	if err := microvm.ValidateSpec(s); err != nil {
		return usageError{err}
	}
	if len(unsafeBinds) != 0 || len(packages) != 0 || len(devShells) != 0 {
		return usageError{errors.New("microvm supports box packages only; --unsafe-bind, --package, and --devshell are not supported")}
	}
	resolved, err := resolveUpDirs(box, dirs)
	if err != nil {
		return err
	}
	if err := podman.CheckBlockedProjects(resolved.projects, nil, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME")); err != nil {
		return err
	}
	mounts, logicalMounts, err := microvm.ResolveMounts(s, resolved.mounts)
	if err != nil {
		return usageError{err}
	}
	desiredMeta := meta.Meta{
		Version: meta.Version,
		Project: resolved.project,
		Mounts:  resolved.mounts,
		Shell:   s.Shell,
	}
	revision, err := microvmUpRevision(s, resolved, desiredMeta, logicalMounts)
	if err != nil {
		return err
	}
	desiredMeta.Revision = revision
	env, err := microvm.Environment(s, os.Environ())
	if err != nil {
		return err
	}
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	if opts.dryRun.enabled() {
		existing, loadErr := launcher.Store.Load(resolved.name)
		if loadErr == nil && !recreate {
			if err := microvm.ValidateSpec(existing.Spec); err != nil {
				return fmt.Errorf("microvm: invalid instance state: %w", err)
			}
			if existing.Meta.Revision != revision {
				return fmt.Errorf("microvm: instance %s has a different configuration; rerun with --recreate", resolved.name)
			}
		}
		if loadErr != nil && !errors.Is(loadErr, microvm.ErrNotFound) {
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: cannot compare microvm configuration of %s: %v\n", prog, resolved.name, loadErr)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "microvm up %s %s\n\n", box, resolved.project)
		return nil
	}
	name, err := launcher.Up(cmd.Context(), microvm.UpRequest{
		Box:      box,
		Name:     resolved.name,
		Project:  resolved.project,
		Spec:     s,
		Meta:     desiredMeta,
		Mounts:   mounts,
		Env:      env,
		Recreate: recreate,
	})
	if err != nil {
		return microvmCLIError(err)
	}
	fmt.Fprintln(cmd.OutOrStdout(), name)
	return nil
}

func runMicrovmDown(cmd *cobra.Command, ref string) error {
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	return microvmCLIError(launcher.Down(cmd.Context(), ref))
}

func runMicrovmEnter(cmd *cobra.Command, ref string) error {
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	tty := microvmFileIsTerminal(cmd.InOrStdin()) && microvmFileIsTerminal(cmd.OutOrStdout())
	return microvmCLIError(launcher.Enter(cmd.Context(), ref, self, tty))
}

func runMicrovmExec(cmd *cobra.Command, ref string, command []string, interactive, tty bool) error {
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	return microvmCLIError(launcher.Exec(cmd.Context(), ref, command, microvm.ExecOptions{Interactive: interactive, TTY: tty}))
}

func microvmRows(launcher *microvm.Launcher, box string) ([]lsRow, error) {
	instances, err := launcher.List()
	if err != nil {
		return nil, err
	}
	rows := make([]lsRow, 0, len(instances))
	for _, instance := range instances {
		if box != "" && instance.Box != box {
			continue
		}
		status := statusStopped
		if launcher.Running(instance) {
			status = statusRunning
		}
		rows = append(rows, lsRow{
			Box:      instance.Box,
			Name:     instance.Name,
			Backend:  string(backendMicrovm),
			Status:   status,
			Project:  instance.Project,
			Mounts:   instance.Meta.Mounts,
			Packages: instance.Meta.Packages,
			Revision: instance.Meta.Revision,
			hasMeta:  true,
		})
	}
	return rows, nil
}

func renderMicrovmRows(cmd *cobra.Command, rows []lsRow, format string, all bool) error {
	tmpl, err := parseLsFormat(format)
	if err != nil {
		return usageError{err}
	}
	if tmpl != nil {
		if err := renderLsFormat(cmd.OutOrStdout(), tmpl, rows); err != nil {
			return usageError{err}
		}
		return nil
	}
	if all {
		for _, row := range rows {
			fmt.Fprintf(cmd.OutOrStdout(), "%s %s\n", row.Box, row.Name)
		}
		return nil
	}
	renderLs(cmd.OutOrStdout(), rows)
	return nil
}

func runMicrovmLs(cmd *cobra.Command, box, format string, all bool, filters []lsFilter) error {
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	rows, err := microvmRows(launcher, box)
	if err != nil {
		return err
	}
	return renderMicrovmRows(cmd, filterLsRows(rows, filters), format, all)
}

// runAutoLs adds microvm rows to the existing Podman query without changing
// the Podman-only path used when no microvm instances exist.
func runAutoLs(cmd *cobra.Command, opts *cliOptions, box, format string, all bool, filters []lsFilter) error {
	r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
	var rows []lsRow
	var queryErr error
	if all {
		raw, err := r.query(podman.ListArgs(podman.AppLabel, psLsFormat)...)
		if err != nil {
			queryErr = fmt.Errorf("list all containers: %w", err)
		} else {
			rows = parseLsRows(raw)
		}
	} else {
		raw, err := r.query(podman.ListArgs("box="+box, psLsFormat, podman.AppLabel)...)
		if err != nil {
			queryErr = fmt.Errorf("list containers for box %s: %w", box, err)
		} else {
			rows = parseLsRows(raw)
		}
	}
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	extra, err := microvmRows(launcher, box)
	if err != nil {
		return err
	}
	if queryErr != nil {
		if len(extra) == 0 {
			return queryErr
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: warning: %v; listing microvm instances only\n", prog, queryErr)
		return renderMicrovmRows(cmd, filterLsRows(extra, filters), format, all)
	}
	return renderMicrovmRows(cmd, filterLsRows(append(rows, extra...), filters), format, all)
}

func runMicrovmDownAll(cmd *cobra.Command, opts *cliOptions) error {
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	instances, err := launcher.List()
	if err != nil {
		return err
	}
	if len(instances) == 0 {
		return nil
	}
	if opts.dryRun.enabled() {
		for _, instance := range instances {
			fmt.Fprintf(cmd.OutOrStdout(), "microvm down %s\n\n", instance.Name)
		}
		return nil
	}
	approved, err := promptDownAll(
		cmd.InOrStdin(),
		cmd.ErrOrStderr(),
		len(instances),
		microvmFileIsTerminal(cmd.InOrStdin()) && microvmFileIsTerminal(cmd.ErrOrStderr()),
	)
	if errors.Is(err, errDownAllConfirmation) {
		return usageError{err}
	}
	if err != nil {
		return fmt.Errorf("confirmation failed: %w", err)
	}
	if !approved {
		fmt.Fprintln(cmd.ErrOrStderr(), prog+": aborted")
		return nil
	}
	for _, instance := range instances {
		if err := launcher.Down(cmd.Context(), instance.Name); err != nil {
			return microvmCLIError(err)
		}
	}
	return nil
}

func runAutoDownAll(cmd *cobra.Command, opts *cliOptions) error {
	r := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
	raw, err := r.query(podman.ListArgs(podman.AppLabel, psLsFormat)...)
	if err != nil {
		return fmt.Errorf("list all containers: %w", err)
	}
	rows := parseLsRows(raw)
	launcher, err := microvmLauncherFactory(cmd)
	if err != nil {
		return err
	}
	instances, err := launcher.List()
	if err != nil {
		return err
	}
	total := len(rows) + len(instances)
	if total == 0 {
		return nil
	}
	if !opts.dryRun.enabled() {
		approved, err := promptDownAll(
			cmd.InOrStdin(),
			cmd.ErrOrStderr(),
			total,
			microvmFileIsTerminal(cmd.InOrStdin()) && microvmFileIsTerminal(cmd.ErrOrStderr()),
		)
		if errors.Is(err, errDownAllConfirmation) {
			return usageError{err}
		}
		if err != nil {
			return fmt.Errorf("confirmation failed: %w", err)
		}
		if !approved {
			fmt.Fprintln(cmd.ErrOrStderr(), prog+": aborted")
			return nil
		}
	}
	for _, row := range rows {
		if err := r.loadBox(row.Box); err != nil {
			return err
		}
		if err := r.run(podman.RemoveArgs(row.Name)...); err != nil {
			return err
		}
	}
	for _, instance := range instances {
		if opts.dryRun.enabled() {
			fmt.Fprintf(cmd.OutOrStdout(), "microvm down %s\n\n", instance.Name)
			continue
		}
		if err := launcher.Down(cmd.Context(), instance.Name); err != nil {
			return microvmCLIError(err)
		}
	}
	return nil
}
