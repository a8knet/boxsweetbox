package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"text/template"
	"time"

	"bsb/internal/entrypoint"
	"bsb/internal/meta"
	"bsb/internal/naming"
	"bsb/internal/nix"
	"bsb/internal/podman"
	"bsb/internal/spec"
)

// runner executes podman commands, honoring the output modes: dry-run prints
// each command to out and suppresses podman mutations; verbose prints each
// command to errOut before running it and its exit code after. errOut defaults
// to os.Stderr for directly constructed runners. Dry-run wins if both are set.
// RO dry-run also skips Nix realization; live dry-run resolves packages and
// devShells so its printed PATH and environment are real.
type runner struct {
	dryRun           dryRunMode
	verbose          bool
	out              io.Writer
	errOut           io.Writer
	in               io.Reader
	errIsTTY         func() bool
	stdinIsTTY       func() bool
	outIsTTY         func() bool
	queryFn          func(args ...string) (string, error)
	runExitFn        func(args ...string) int
	silentFn         func(args ...string) int
	loadImageFn      func(stream string) int
	confirmDownAllFn func(count int) (bool, error)
	nixResolveFn     func(ref string) ([]string, error)
	nixPrintEnvFn    func(dir, nixpkgsPath string) (data, errOut []byte, err error)
	revisionFn       func(upConfiguration) (string, error)
	loadBoxFn        func(box string) error
}

// newRunner constructs the execution state for one command invocation. A nil
// errOut retains the os.Stderr and TTY defaults for directly constructed runners.
func (o *cliOptions) newRunner(out, errOut io.Writer) *runner {
	return &runner{dryRun: o.dryRun, verbose: o.verbose, out: out, errOut: errOut}
}

// loadBox exports the resolved box's app name for subsequent podman spawns.
// Discovery queries precede resolution; every resolved mutation or exec loads
// its box first. The function field keeps tests independent of embedded specs.
func (r *runner) loadBox(box string) error {
	if r.loadBoxFn != nil {
		return r.loadBoxFn(box)
	}
	_, err := loadSpec(box)
	return err
}

func (r *runner) errWriter() io.Writer {
	if r.errOut != nil {
		return r.errOut
	}
	return os.Stderr
}

func fileIsTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func (r *runner) errIsTerminal() bool {
	if r.errIsTTY != nil {
		return r.errIsTTY()
	}
	if r.errOut == nil {
		return fileIsTerminal(os.Stderr)
	}
	f, ok := r.errOut.(*os.File)
	return ok && fileIsTerminal(f)
}

func (r *runner) input() io.Reader {
	if r.in != nil {
		return r.in
	}
	return os.Stdin
}

func (r *runner) stdinIsTerminal() bool {
	if r.stdinIsTTY != nil {
		return r.stdinIsTTY()
	}
	return stdinIsTTY()
}

func (r *runner) outIsTerminal() bool {
	if r.outIsTTY != nil {
		return r.outIsTTY()
	}
	if r.out == nil {
		return stdoutIsTTY()
	}
	f, ok := r.out.(*os.File)
	return ok && fileIsTerminal(f)
}

func (r *runner) show(args []string) {
	switch {
	case r.dryRun.enabled():
		printBlock(r.out, args)
	case r.verbose:
		podman.PrintArgs(r.errWriter(), args)
	}
}

func (r *runner) showLoad(stream string) {
	if r.dryRun.enabled() {
		fmt.Fprintf(r.out, "%s | podman load -q\n\n", stream)
	} else if r.verbose {
		fmt.Fprintf(r.errWriter(), "%s | podman load -q\n", stream)
	}
}

// showNix prints a Nix resolution command and reports whether RO dry-run
// skipped it. The annotation matters: unlike podman queries, realizing a
// package or evaluating a devShell can write to the Nix store.
func (r *runner) showNix(line string) bool {
	if r.dryRun.readOnly() {
		fmt.Fprintf(r.out, "%s  # skipped: read-only mode\n\n", line)
		return true
	}
	if r.dryRun.enabled() {
		fmt.Fprintln(r.out, line)
		fmt.Fprintln(r.out)
	} else if r.verbose {
		fmt.Fprintln(r.errWriter(), line)
	}
	return false
}

func (r *runner) report(code int) {
	if r.verbose && !r.dryRun.enabled() {
		fmt.Fprintf(r.errWriter(), "  -> exit %d\n", code)
	}
}

// run executes a mutating command with stdio wired through.
func (r *runner) run(args ...string) error {
	r.show(args)
	if r.dryRun.enabled() {
		return nil
	}
	runExit := r.runExitFn
	if runExit == nil {
		runExit = podman.RunExit
	}
	code := runExit(args...)
	r.report(code)
	if code == 0 {
		return nil
	}
	return exitError{code}
}

// silent executes a command discarding its output.
func (r *runner) silent(args ...string) error {
	r.show(args)
	if r.dryRun.enabled() {
		return nil
	}
	silent := r.silentFn
	if silent == nil {
		silent = podman.RunSilent
	}
	code := silent(args...)
	r.report(code)
	if code == 0 {
		return nil
	}
	return exitError{code}
}

// query runs a read-only command and returns its trimmed stdout.
func (r *runner) query(args ...string) (string, error) {
	r.show(args)
	var out string
	var err error
	if r.queryFn != nil {
		out, err = r.queryFn(args...)
	} else {
		out, err = podman.Query(args...)
	}
	r.report(podman.ExitCode(err))
	return out, err
}

// loadImage streams the image tarball into podman load.
func (r *runner) loadImage(stream string) error {
	r.showLoad(stream)
	if r.loadImageFn != nil {
		code := r.loadImageFn(stream)
		r.report(code)
		if code == 0 {
			return nil
		}
		return exitError{code}
	}
	if r.dryRun.enabled() {
		return nil
	}
	code := podman.LoadImage(stream)
	r.report(code)
	if code == 0 {
		return nil
	}
	return exitError{code}
}

// printBlock writes one podman command line for --dry-run, followed by a
// blank line separating it from the next command.
func printBlock(w io.Writer, args []string) {
	podman.PrintArgs(w, args)
	fmt.Fprintln(w)
}

func stdoutIsTTY() bool {
	return fileIsTerminal(os.Stdout)
}

func stdinIsTTY() bool {
	return fileIsTerminal(os.Stdin)
}

// phaseTo runs fn with progress feedback on w when progress is set:
// "bsb: <msg>..." while running, updated in place via carriage return to
// "bsb: <msg>... Ns" (integer seconds) when done - the done line is always
// longer, so the update leaves no residue. Without progress fn just runs:
// pipes, CI, verbose and dry-run modes already give command-level feedback.
func phaseTo(w io.Writer, progress bool, msg string, fn func()) {
	if !progress {
		fn()
		return
	}
	fmt.Fprintf(w, "%s: %s...", prog, msg)
	start := time.Now()
	fn()
	fmt.Fprintf(w, "\r%s: %s... %ds\n", prog, msg, int(time.Since(start).Seconds()))
}

// phase runs fn with progress feedback on the diagnostic writer, unless
// verbose or dry-run mode already prints every command, or the writer is not
// a terminal.
func (r *runner) phase(msg string, fn func()) {
	progress := !r.verbose && !r.dryRun.enabled() && r.errIsTerminal()
	phaseTo(r.errWriter(), progress, msg, fn)
}

// matchContainerRef prefers an exact full-name match. Otherwise it requires a
// unique dash-aligned suffix match (the name ends with "-"+ref). Zero or
// multiple suffix matches are errors.
func matchContainerRef(names []string, ref string) (string, error) {
	for _, name := range names {
		if name == ref {
			return name, nil
		}
	}
	var matches []string
	for _, name := range names {
		if strings.HasSuffix(name, "-"+ref) {
			matches = append(matches, name)
		}
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("no container matching %q", ref)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("ambiguous ref %q, matches: %s", ref, strings.Join(matches, ", "))
	}
}

// matchContainerTarget resolves ref against globally listed rows while
// retaining the box and metadata needed by subsequent operations.
func matchContainerTarget(rows []lsRow, ref string) (lsRow, error) {
	names := make([]string, len(rows))
	for i, row := range rows {
		names[i] = row.Name
	}
	name, err := matchContainerRef(names, ref)
	if err != nil {
		return lsRow{}, err
	}
	for _, row := range rows {
		if row.Name == name {
			return row, nil
		}
	}
	return lsRow{}, fmt.Errorf("no container matching %q", ref)
}

// resolveContainerRef lists every bsb-owned container and resolves ref
// globally. The ownership label filter is part of the safety boundary: an
// unrelated container with a matching name is never a candidate. Usage
// problems (no match, ambiguous) exit 2, podman failures exit 1.
func (r *runner) resolveContainerRef(ref string) (lsRow, error) {
	raw, err := r.query(podman.ListArgs(podman.AppLabel, psLsFormat)...)
	if err != nil {
		return lsRow{}, fmt.Errorf("list containers: %w", err)
	}
	target, err := matchContainerTarget(parseLsRows(raw), ref)
	if err != nil {
		return lsRow{}, usageError{err}
	}
	return target, nil
}

// resolveRunningContainer resolves ref globally and verifies that the target
// is running, sharing the behavior needed by enter and exec.
func (r *runner) resolveRunningContainer(ref string) (lsRow, error) {
	target, err := r.resolveContainerRef(ref)
	if err != nil {
		return lsRow{}, err
	}
	running, err := r.query(podman.InspectRunningArgs(target.Name)...)
	if err != nil {
		return lsRow{}, fmt.Errorf("cannot inspect container %s: %w", target.Name, err)
	}
	if running != "true" {
		return lsRow{}, fmt.Errorf("container %s is not running", target.Name)
	}
	return target, nil
}

// runDown removes the globally resolved, bsb-owned container. The resolved
// box's spec is loaded before removal so helpers inherit the right app.
func runDown(r *runner, ref string) error {
	target, err := r.resolveContainerRef(ref)
	if err != nil {
		return err
	}
	if err := r.loadBox(target.Box); err != nil {
		return err
	}
	return r.run(podman.RemoveArgs(target.Name)...)
}

var errDownAllConfirmation = errors.New("down all is interactive only; list refs and down them individually")

// promptDownAll asks for confirmation when interactive is true. Any answer
// other than y or yes declines, including an empty line or EOF.
func promptDownAll(in io.Reader, out io.Writer, count int, interactive bool) (bool, error) {
	if count <= 0 {
		return true, nil
	}
	if !interactive {
		return false, errDownAllConfirmation
	}
	noun := "containers"
	if count == 1 {
		noun = "container"
	}
	fmt.Fprintf(out, "%s: permanently remove %d bsb %s? [y/N] ", prog, count, noun)
	answer, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

func (r *runner) confirmDownAll(count int) (bool, error) {
	if r.confirmDownAllFn != nil {
		return r.confirmDownAllFn(count)
	}
	return promptDownAll(r.input(), r.errWriter(), count, r.stdinIsTerminal() && r.errIsTerminal())
}

// runDownAll removes every bsb-managed container (label app=bsb) after
// interactive confirmation, loading each resolved box before its removal.
// Real non-interactive use is forbidden; dry-run prints the plan without
// prompting.
func runDownAll(r *runner, prog string) error {
	raw, err := r.query(podman.ListArgs(podman.AppLabel, psLsFormat)...)
	if err != nil {
		return fmt.Errorf("list all containers: %w", err)
	}
	rows := parseLsRows(raw)
	if len(rows) == 0 {
		return nil
	}
	if !r.dryRun.enabled() {
		approved, err := r.confirmDownAll(len(rows))
		if errors.Is(err, errDownAllConfirmation) {
			return usageError{err}
		}
		if err != nil {
			return fmt.Errorf("confirmation failed: %w", err)
		}
		if !approved {
			fmt.Fprintln(r.errWriter(), prog+": aborted")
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
	return nil
}

// psMetaFormat is the shared podman ps format for container completion: name,
// bsb.meta label JSON, structured state, raw status, TAB-separated. Status
// comes last and is never empty, so the TrimSpace in podman.Query cannot eat
// a structural tab; the meta JSON never contains raw tabs or newlines
// (json.Marshal escapes them), so TAB-splitting is unambiguous.
const psMetaFormat = "{{.Names}}\t{{.Label \"bsb.meta\"}}\t{{.State}}\t{{.Status}}"

// psLsFormat adds the box label to psMetaFormat for both listing commands.
// The extra interior column cannot be eaten by podman.Query's TrimSpace.
const psLsFormat = "{{.Names}}\t{{.Label \"box\"}}\t{{.Label \"bsb.meta\"}}\t{{.State}}\t{{.Status}}"

// psRows splits TAB-separated podman ps output into rows of exactly fields
// columns, skipping malformed lines. The format string's literal tabs
// guarantee the column count even for empty values.
func psRows(out string, fields int) [][]string {
	var rows [][]string
	for _, line := range strings.Split(out, "\n") {
		parts := strings.SplitN(line, "\t", fields)
		if len(parts) != fields {
			continue
		}
		rows = append(rows, parts)
	}
	return rows
}

const (
	statusRunning = "running"
	statusStopped = "stopped"
	statusPaused  = "paused"
	statusUnknown = "unknown"
)

// lsRow is the documented data available to ls --format templates. Metadata
// fields are zero when a container has no usable bsb.meta label.
type lsRow struct {
	Box      string       `json:"box"`
	Name     string       `json:"name"`
	Backend  string       `json:"backend"`
	Status   string       `json:"status"`
	Detail   string       `json:"detail,omitempty"`
	Project  string       `json:"project,omitempty"`
	Mounts   []meta.Mount `json:"mounts,omitempty"`
	Packages []string     `json:"packages,omitempty"`
	Revision string       `json:"revision,omitempty"`
	hasMeta  bool
}

const lsFilterFieldList = "box, name, backend, status, detail, project, revision"

type lsFilter struct {
	field  string
	value  string
	negate bool
}

func parseLsFilters(raw []string) ([]lsFilter, error) {
	filters := make([]lsFilter, 0, len(raw))
	for _, value := range raw {
		filter, err := parseLsFilter(value)
		if err != nil {
			return nil, err
		}
		filters = append(filters, filter)
	}
	return filters, nil
}

func parseLsFilter(raw string) (lsFilter, error) {
	raw = strings.TrimSpace(raw)
	equals := strings.IndexByte(raw, '=')
	if equals <= 0 {
		return lsFilter{}, fmt.Errorf("invalid --filter %q: want field=value or field!=value", raw)
	}
	field := strings.TrimSpace(raw[:equals])
	negate := strings.HasSuffix(field, "!")
	if negate {
		field = strings.TrimSpace(strings.TrimSuffix(field, "!"))
	}
	field = strings.ToLower(field)
	if field == "" || strings.ContainsAny(field, "=!") {
		return lsFilter{}, fmt.Errorf("invalid --filter %q: want field=value or field!=value", raw)
	}
	if _, ok := lsFilterValue(lsRow{}, field); !ok {
		return lsFilter{}, fmt.Errorf("unsupported --filter field %q (want %s)", field, lsFilterFieldList)
	}
	return lsFilter{field: field, value: strings.TrimSpace(raw[equals+1:]), negate: negate}, nil
}

func lsFilterValue(row lsRow, field string) (string, bool) {
	switch field {
	case "box":
		return row.Box, true
	case "name":
		return row.Name, true
	case "backend":
		return row.Backend, true
	case "status":
		return row.Status, true
	case "detail":
		return row.Detail, true
	case "project":
		return row.Project, true
	case "revision":
		return row.Revision, true
	default:
		return "", false
	}
}

func (f lsFilter) matches(row lsRow) bool {
	value, ok := lsFilterValue(row, f.field)
	if !ok {
		return false
	}
	equal := value == f.value
	if f.negate {
		return !equal
	}
	return equal
}

// filterLsRows keeps rows matching every filter, preserving their order.
func filterLsRows(rows []lsRow, filters []lsFilter) []lsRow {
	if len(filters) == 0 {
		return rows
	}
	filtered := make([]lsRow, 0, len(rows))
	for _, row := range rows {
		matches := true
		for _, filter := range filters {
			if !filter.matches(row) {
				matches = false
				break
			}
		}
		if matches {
			filtered = append(filtered, row)
		}
	}
	return filtered
}

// normalizeStatus maps a backend's structured state to the shared ls status set.
func normalizeStatus(state string) string {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case statusRunning:
		return statusRunning
	case statusPaused:
		return statusPaused
	case "created", "exited", "dead", statusStopped:
		return statusStopped
	default:
		return statusUnknown
	}
}

// parseLsRows parses one podman container ls call in psLsFormat, preserving
// output order and containers whose metadata is missing or malformed.
func parseLsRows(out string) []lsRow {
	var rows []lsRow
	for _, fields := range psRows(out, 5) {
		row := lsRow{
			Box: fields[1], Name: fields[0], Backend: string(backendPodman),
			Status: normalizeStatus(fields[3]), Detail: fields[4],
		}
		if m, err := meta.Decode(fields[2]); err == nil {
			row.Project = m.Project
			row.Mounts = m.Mounts
			row.Packages = m.Packages
			row.Revision = m.Revision
			row.hasMeta = true
		}
		rows = append(rows, row)
	}
	return rows
}

// renderLs writes the default per-box human output: one block per container
// with its name, status, and metadata. Containers without usable meta get a
// note instead of failing the whole listing.
func renderLs(out io.Writer, rows []lsRow) {
	for i, row := range rows {
		if i > 0 {
			fmt.Fprintln(out)
		}
		fmt.Fprintln(out, row.Name)
		fmt.Fprintf(out, "  status: %s\n", row.Status)
		if row.Detail != "" && row.Detail != row.Status {
			fmt.Fprintf(out, "  detail: %s\n", row.Detail)
		}
		if !row.hasMeta {
			fmt.Fprintln(out, "  (no usable meta label)")
			continue
		}
		fmt.Fprintf(out, "  project: %s\n", row.Project)
		fmt.Fprintln(out, "  mounts:")
		for _, mnt := range row.Mounts {
			fmt.Fprintf(out, "    %s (%s)\n", mnt.Src, mnt.Mode)
		}
		if len(row.Packages) > 0 {
			fmt.Fprintf(out, "  packages: %s\n", strings.Join(row.Packages, ", "))
		}
	}
}

// templateJSON exposes JSON encoding to ls --format templates. Executing it
// once per row produces JSON Lines rather than one enclosing JSON array.
func templateJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode JSON: %w", err)
	}
	return string(data), nil
}

// parseLsFormat parses a user-supplied Go template. An empty format selects
// the command's default human output.
func parseLsFormat(format string) (*template.Template, error) {
	if format == "" {
		return nil, nil
	}
	tmpl, err := template.New("ls").Funcs(template.FuncMap{"json": templateJSON}).Parse(format)
	if err != nil {
		return nil, fmt.Errorf("invalid --format template: %w", err)
	}
	return tmpl, nil
}

// renderLsFormat executes tmpl once per row. It terminates each result with a
// newline unless the template already supplied one.
func renderLsFormat(out io.Writer, tmpl *template.Template, rows []lsRow) error {
	for _, row := range rows {
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, row); err != nil {
			return fmt.Errorf("execute --format for container %s: %w", row.Name, err)
		}
		text := buf.String()
		fmt.Fprint(out, text)
		if !strings.HasSuffix(text, "\n") {
			fmt.Fprintln(out)
		}
	}
	return nil
}

// runLs lists the box's started containers with their meta, all from one
// podman call. Format errors are usage errors; query failures return wrapped
// errors so the outer CLI boundary prints them once.
func runLs(r *runner, box, format string, filters []lsFilter) error {
	tmpl, err := parseLsFormat(format)
	if err != nil {
		return usageError{err}
	}
	raw, err := r.query(podman.ListArgs("box="+box, psLsFormat, podman.AppLabel)...)
	if err != nil {
		return fmt.Errorf("list containers for box %s: %w", box, err)
	}
	rows := filterLsRows(parseLsRows(raw), filters)
	if tmpl == nil {
		renderLs(r.out, rows)
		return nil
	}
	if err := renderLsFormat(r.out, tmpl, rows); err != nil {
		return usageError{err}
	}
	return nil
}

// runLsAll lists every bsb-managed container. Its default output remains
// compact "box container" lines; --format exposes the same rows as runLs.
func runLsAll(r *runner, format string, filters []lsFilter) error {
	tmpl, err := parseLsFormat(format)
	if err != nil {
		return usageError{err}
	}
	raw, err := r.query(podman.ListArgs(podman.AppLabel, psLsFormat)...)
	if err != nil {
		return fmt.Errorf("list all containers: %w", err)
	}
	rows := filterLsRows(parseLsRows(raw), filters)
	if tmpl == nil {
		for _, row := range rows {
			fmt.Fprintf(r.out, "%s %s\n", row.Box, row.Name)
		}
		return nil
	}
	if err := renderLsFormat(r.out, tmpl, rows); err != nil {
		return usageError{err}
	}
	return nil
}

// runEnter opens the recorded shell in the globally resolved running container;
// the working dir and shell come from the container's bsb.meta label. An empty
// recorded shell selects DefaultShell.
func runEnter(r *runner, prog, ref string) error {
	target, err := r.resolveRunningContainer(ref)
	if err != nil {
		return err
	}
	if err := r.loadBox(target.Box); err != nil {
		return err
	}
	raw, err := r.query(podman.InspectMetaArgs(target.Name)...)
	if err != nil {
		return fmt.Errorf("inspect metadata of container %s: %w", target.Name, err)
	}
	m, err := meta.Decode(raw)
	if err != nil {
		return fmt.Errorf("container %s has no usable meta label (%w); recreate it with: %s up %s <project> [extra-dir...]", target.Name, err, prog, target.Box)
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate executable: %w", err)
	}
	shell := m.Shell
	if shell == "" {
		shell = entrypoint.DefaultShell
	}
	return r.run(podman.EnterArgs(target.Name, m.Project, r.outIsTerminal(), self, shell)...)
}

// runExec runs an arbitrary command in the globally resolved running container.
// Command arguments stay distinct and never pass through a shell.
func runExec(r *runner, ref string, command []string, interactive, tty bool) error {
	target, err := r.resolveRunningContainer(ref)
	if err != nil {
		return err
	}
	if err := r.loadBox(target.Box); err != nil {
		return err
	}
	return r.run(podman.ExecArgs(target.Name, interactive, tty, command)...)
}

type upConfiguration struct {
	Version        int       `json:"version"`
	Spec           spec.Spec `json:"spec"`
	Dirs           []string  `json:"dirs"`
	DevEnv         []string  `json:"devEnv"`
	ExtraPath      []string  `json:"extraPath"`
	EnvFileEntries []string  `json:"envFileEntries"`
	Mounts         []string  `json:"mounts"`
	Meta           meta.Meta `json:"meta"`
}

type upAction int

const (
	upReuse upAction = iota
	upCreate
	upReplace
)

type resolvedUpDirs struct {
	name     string
	project  string
	projects []string
	ordered  []string
	mounts   []meta.Mount
}

// parseUpDir splits an exact trailing mode suffix. Other colons remain part
// of the path; defaultMode applies when no suffix is present.
func parseUpDir(arg, defaultMode string) (path, mode string) {
	for _, suffixMode := range []string{"ro", "rw"} {
		suffix := ":" + suffixMode
		if strings.HasSuffix(arg, suffix) {
			return strings.TrimSuffix(arg, suffix), suffixMode
		}
	}
	return arg, defaultMode
}

// resolveUpDirs parses modes before canonicalization so container identity
// never includes a suffix. The primary dir defaults to rw and extras to ro.
// Duplicate canonical dirs keep their first occurrence and mode.
func resolveUpDirs(box string, args []string) (resolvedUpDirs, error) {
	paths := make([]string, len(args))
	modes := make([]string, len(args))
	for i, arg := range args {
		defaultMode := "ro"
		if i == 0 {
			defaultMode = "rw"
		}
		paths[i], modes[i] = parseUpDir(arg, defaultMode)
	}

	name, project, projects, err := naming.Resolve(box, paths)
	if err != nil {
		return resolvedUpDirs{}, err
	}
	ordered := make([]string, 0, len(paths))
	modesByPath := make(map[string]string, len(paths))
	for i, path := range paths {
		real := naming.Realpath(path)
		if _, seen := modesByPath[real]; seen {
			continue
		}
		modesByPath[real] = modes[i]
		ordered = append(ordered, real)
	}
	mounts := make([]meta.Mount, 0, len(projects))
	for _, path := range projects {
		mounts = append(mounts, meta.Mount{Src: path, Mode: modesByPath[path]})
	}
	return resolvedUpDirs{
		name:     name,
		project:  project,
		projects: projects,
		ordered:  ordered,
		mounts:   mounts,
	}, nil
}

func runUp(
	r *runner,
	prog string,
	box string,
	s spec.Spec,
	dirs []string,
	unsafeBinds []string,
	packages []string,
	devShells []string,
	recreate bool,
) error {
	unsafe, err := podman.ValidateUnsafeBinds(unsafeBinds)
	if err != nil {
		return err
	}
	for _, d := range unsafeBinds {
		fmt.Fprintf(r.errWriter(), "%s: warning: --unsafe-bind mounts %s read-write into the sandbox\n", prog, d)
	}
	resolved, err := resolveUpDirs(box, dirs)
	if err != nil {
		return err
	}
	name, project, projects := resolved.name, resolved.project, resolved.projects
	if err := podman.CheckBlockedProjects(projects, unsafe, os.Getenv("HOME"), os.Getenv("XDG_CONFIG_HOME")); err != nil {
		return err
	}
	selectedDevShells, err := selectDevShellDirs(project, projects, devShells)
	if err != nil {
		return err
	}
	uid := strconv.Itoa(os.Getuid())

	// Label metadata keeps canonical mounts for ls. Revision metadata keeps
	// unsafe-bind sources logical; project dirs remain canonical for identity.
	metaMounts := make([]meta.Mount, 0, len(resolved.mounts)+len(unsafe))
	revisionMetaMounts := make([]meta.Mount, 0, len(resolved.mounts)+len(unsafeBinds))
	metaMounts = append(metaMounts, resolved.mounts...)
	revisionMetaMounts = append(revisionMetaMounts, resolved.mounts...)
	for _, d := range unsafe {
		metaMounts = append(metaMounts, meta.Mount{Src: d, Mode: "rw"})
	}
	for _, d := range unsafeBinds {
		revisionMetaMounts = append(revisionMetaMounts, meta.Mount{Src: d, Mode: "rw"})
	}
	desiredMeta := meta.Meta{
		Version:  meta.Version,
		Project:  project,
		Mounts:   metaMounts,
		Packages: packages,
		Shell:    s.Shell,
	}
	revisionMeta := desiredMeta
	revisionMeta.Mounts = revisionMetaMounts

	// Resolve CLI extras before any podman command so a bad attr aborts early.
	extraPath, err := resolvePackages(prog, s, packages, r)
	if err != nil {
		return err
	}
	devPath, devEnv, err := resolveDevShells(prog, s, selectedDevShells, r)
	if err != nil {
		return err
	}
	extraPath = append(extraPath, devPath...)

	// Host environment values are runtime input, not box configuration, so
	// they are deliberately excluded from the revision. Env-file contents and
	// resolved devShell/package outputs are configuration and remain included.
	envFileEntries, err := podman.ParseEnvFile(s.EnvFile)
	if err != nil {
		return err
	}

	buildMounts := func(createMissing bool) (args, logical []string, err error) {
		args, logical, err = podman.Mounts(s.MountsRO, s.MountsRW, s.MountsTry, s.MountsTryRO, resolved.mounts, createMissing)
		if err != nil {
			return nil, nil, err
		}
		unsafeArgs, unsafeLogical := podman.UnsafeMounts(unsafeBinds)
		args = append(args, unsafeArgs...)
		logical = append(logical, unsafeLogical...)
		return args, logical, nil
	}
	// Revision comparison must not create missing host dirs. Real creation
	// rebuilds both mount lists with creation enabled only after reconciliation.
	mounts, revisionMounts, err := buildMounts(false)
	if err != nil {
		return err
	}

	configuration := func() upConfiguration {
		return upConfiguration{
			Version:        meta.Version,
			Spec:           s,
			Dirs:           resolved.ordered,
			DevEnv:         devEnv,
			ExtraPath:      extraPath,
			EnvFileEntries: envFileEntries,
			Mounts:         revisionMounts,
			Meta:           revisionMeta,
		}
	}
	revision, err := r.upRevision(configuration())
	if err != nil {
		return err
	}
	desiredMeta.Revision = revision
	metaJSON, err := meta.Encode(desiredMeta)
	if err != nil {
		return err
	}

	action, err := r.reconcileUp(prog, name, revision, recreate)
	if err != nil {
		return err
	}
	if action != upReuse {
		if _, err := r.query(podman.ImageExistsArgs(s.Image)...); err != nil {
			var loadErr error
			r.phase("loading image "+s.Image, func() {
				loadErr = r.loadImage(s.ImageStream)
			})
			if loadErr != nil {
				return loadErr
			}
		}

		envs, err := podman.EnvArgs(s, os.Environ(), extraPath)
		if err != nil {
			return err
		}
		// DevShell vars go first so spec/envFile entries win on conflict
		// (podman applies the last -e for a duplicated key).
		envs = append(devEnv, envs...)

		if !r.dryRun.enabled() {
			mounts, revisionMounts, err = buildMounts(true)
			if err != nil {
				return err
			}
			// Store the revision of the logical configuration actually created
			// after mount creation, not the comparison snapshot.
			revision, err = r.upRevision(configuration())
			if err != nil {
				return err
			}
			desiredMeta.Revision = revision
			metaJSON, err = meta.Encode(desiredMeta)
			if err != nil {
				return err
			}
		}
		// All failure-prone preparation happens before the old container is
		// removed, so a failed load or build leaves the old container intact.
		if action == upReplace {
			if err := r.silent(podman.RemoveArgs(name)...); err != nil {
				var exitErr exitError
				if errors.As(err, &exitErr) {
					fmt.Fprintf(r.errWriter(), "%s: remove %s: exit %d\n", prog, name, exitErr.code)
				}
				return err
			}
		}
		var runErr error
		r.phase("starting container "+name, func() {
			runErr = r.run(podman.RunArgs(s, box, name, project, envs, mounts, uid, metaJSON)...)
		})
		if runErr != nil {
			return runErr
		}
	}
	if !r.dryRun.enabled() {
		// The name printed here is accepted as a ref by enter, exec, and down,
		// on both the created and already-running paths.
		fmt.Fprintln(r.out, name)
	}
	return nil
}

func (r *runner) upRevision(configuration upConfiguration) (string, error) {
	if r.dryRun.readOnly() {
		return "<unresolved>", nil
	}
	if r.revisionFn != nil {
		return r.revisionFn(configuration)
	}
	return meta.Revision(configuration)
}

// reconcileUp chooses the next action without mutating container state.
// Missing containers are created; identical running containers are reused;
// identical stopped containers are replaced. Missing or different revisions
// stop for explicit reconciliation, and recreate selects replacement without
// comparing revisions. The caller removes after all preparation succeeds.
func (r *runner) reconcileUp(prog, name, revision string, recreate bool) (upAction, error) {
	if _, err := r.query(podman.ContainerExistsArgs(name)...); err != nil {
		if !podman.IsContainerMissing(err) {
			return upReuse, fmt.Errorf("cannot check container %s: %w", name, err)
		}
		return upCreate, nil
	}

	running, err := r.query(podman.InspectRunningArgs(name)...)
	if err != nil {
		return upReuse, fmt.Errorf("cannot inspect container %s: %w", name, err)
	}
	if recreate {
		return upReplace, nil
	}

	if r.dryRun.readOnly() {
		fmt.Fprintf(r.errWriter(), "%s: warning: read-only dry-run cannot compare configuration revision of %s\n", prog, name)
	} else {
		raw, err := r.query(podman.InspectMetaArgs(name)...)
		if err != nil {
			return upReuse, fmt.Errorf("cannot inspect configuration of %s: %w", name, err)
		}
		existing, decodeErr := meta.Decode(raw)
		var driftErr error
		switch {
		case decodeErr != nil:
			driftErr = fmt.Errorf("cannot compare configuration of %s: %w", name, decodeErr)
		case existing.Revision == "":
			driftErr = fmt.Errorf("container %s has no configuration revision", name)
		case existing.Revision != revision:
			driftErr = fmt.Errorf("container %s has a different configuration", name)
		}
		if driftErr != nil {
			return upReuse, fmt.Errorf("%w; rerun the same up command with --recreate to replace it", driftErr)
		}
	}

	if running != "true" {
		return upReplace, nil
	}
	return upReuse, nil
}

// resolvePackages realises each --package name from the pinned nixpkgs and
// returns the package bin dirs to insert into the container PATH. Live
// dry-run resolves too, so its printed PATH is real. RO dry-run prints an
// annotated command and a placeholder without calling Nix.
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
		if r.showNix(line) {
			extra = append(extra, "<unresolved-package-"+name+">")
			fmt.Fprintf(r.errWriter(), "%s: warning: read-only dry-run skipped package %s; PATH contains a placeholder\n", prog, name)
			continue
		}
		var outs []string
		var resolveErr error
		resolve := r.nixResolveFn
		if resolve == nil {
			resolve = nix.Resolve
		}
		r.phase("realizing package "+name, func() {
			outs, resolveErr = resolve(ref)
		})
		if resolveErr != nil {
			return nil, fmt.Errorf("%w (hint: --package takes a top-level nixpkgs attr name, e.g. --package systemd)", resolveErr)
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
			fmt.Fprintf(r.errWriter(), "%s: warning: package %s has no bin dir, skipped\n", prog, name)
		}
	}
	return extra, nil
}

// selectDevShellDirs returns the primary dir followed by explicitly selected
// secondary dirs in flag order. Selected dirs must be up dirs; duplicates,
// including the primary, are ignored.
func selectDevShellDirs(project string, projects, selected []string) ([]string, error) {
	mounted := make(map[string]bool, len(projects))
	for _, p := range projects {
		mounted[p] = true
	}
	dirs := []string{project}
	seen := map[string]bool{project: true}
	for _, dir := range selected {
		real := naming.Realpath(dir)
		if real == "" {
			return nil, fmt.Errorf("%w: cannot resolve --devshell dir %q", naming.ErrUsage, dir)
		}
		if !mounted[real] {
			return nil, fmt.Errorf("%w: --devshell dir %q is not one of the up dirs", naming.ErrUsage, dir)
		}
		if seen[real] {
			continue
		}
		seen[real] = true
		dirs = append(dirs, real)
	}
	return dirs, nil
}

// mergeDevEnv appends variables not already seen, so the first devShell wins
// conflicts while later shells still contribute new variables.
func mergeDevEnv(env []string, seen map[string]bool, additional []string) []string {
	for _, kv := range additional {
		k, _, _ := strings.Cut(kv, "=")
		if seen[k] {
			continue
		}
		seen[k] = true
		env = append(env, kv)
	}
	return env
}

// resolveDevShells merges the nix devShell environments of the selected dirs
// in order. The first dir wins on conflicting variables; a dir whose flake has
// no devShell (or fails to evaluate) is warned about and skipped - it stays a
// plain bind. Each flake's nixpkgs input is overridden with the spec's pinned
// (system) nixpkgs so no fresh nixpkgs is fetched. RO dry-run skips evaluation
// and returns a PATH placeholder; its environment is necessarily incomplete.
func resolveDevShells(prog string, s spec.Spec, dirs []string, r *runner) (path, env []string, err error) {
	seen := map[string]bool{}
	for _, p := range dirs {
		if p == "" {
			continue
		}
		if _, statErr := os.Stat(filepath.Join(p, "flake.nix")); statErr != nil {
			continue
		}
		line := "nix " + strings.Join(nix.PrintDevEnvArgs(p, s.NixpkgsPath), " ")
		if r.showNix(line) {
			path = append(path, "<unresolved-devshell-"+filepath.Base(p)+">")
			fmt.Fprintf(r.errWriter(), "%s: warning: read-only dry-run skipped devShell %s; environment omitted and PATH contains a placeholder\n", prog, p)
			continue
		}
		var data, nixStderr []byte
		var resolveErr error
		printEnv := r.nixPrintEnvFn
		if printEnv == nil {
			printEnv = nix.PrintDevEnv
		}
		r.phase("resolving devShell of "+p, func() {
			data, nixStderr, resolveErr = printEnv(p, s.NixpkgsPath)
		})
		if resolveErr != nil {
			if errors.Is(resolveErr, exec.ErrNotFound) {
				return nil, nil, resolveErr
			}
			if nix.NoDevShell(nixStderr) {
				fmt.Fprintf(r.errWriter(), "%s: warning: %s has no devShell, binding only\n", prog, p)
			} else {
				fmt.Fprintf(r.errWriter(), "%s: warning: %s devShell evaluation failed, binding only\n", prog, p)
			}
			if r.verbose && len(nixStderr) > 0 {
				fmt.Fprintln(r.errWriter(), strings.TrimRight(string(nixStderr), "\n"))
			}
			continue
		}
		dp, de, parseErr := nix.DevEnv(data)
		if parseErr != nil {
			fmt.Fprintf(r.errWriter(), "%s: warning: cannot parse dev env of %s: %v\n", prog, p, parseErr)
			continue
		}
		path = append(path, dp...)
		env = mergeDevEnv(env, seen, de)
	}
	return path, env, nil
}
