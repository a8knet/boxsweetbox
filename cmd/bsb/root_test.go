package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"bsb/internal/meta"
	"bsb/internal/spec"
)

// execRoot builds a fresh command tree and executes it through fang with
// args, capturing everything the tree writes. A fresh tree per call: cobra
// accumulates flag state across Execute calls on the same instance.
func execRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	buf := new(bytes.Buffer)
	root.SetOut(buf)
	root.SetErr(buf)
	root.SetArgs(args)
	err := execute(root)
	return buf.String(), err
}

// testBox returns the first embedded box name; the tests derive everything
// from the embedded specs so they hold for any box set (the committed
// example spec in dev builds, user boxes in specsdir builds).
func testBox(t *testing.T) string {
	t.Helper()
	boxes := spec.Boxes()
	if len(boxes) == 0 {
		t.Fatal("no embedded boxes")
	}
	return boxes[0]
}

// subNames lists the direct subcommand names of cmd, sorted.
func subNames(cmd *cobra.Command) []string {
	var names []string
	for _, c := range cmd.Commands() {
		names = append(names, c.Name())
	}
	slices.Sort(names)
	return names
}

// findSub returns the direct subcommand of cmd with the given name.
func findSub(t *testing.T, cmd *cobra.Command, name string) *cobra.Command {
	t.Helper()
	for _, c := range cmd.Commands() {
		if c.Name() == name {
			return c
		}
	}
	t.Fatalf("command %q has no subcommand %q", cmd.CommandPath(), name)
	return nil
}

func TestTreeStructure(t *testing.T) {
	root := newRootCmd()
	boxes := spec.Boxes()
	if len(boxes) == 0 {
		t.Fatal("no embedded boxes")
	}

	want := append(slices.Clone(boxes), "all", "boxes", "entrypoint")
	slices.Sort(want)
	if got := subNames(root); !slices.Equal(got, want) {
		t.Errorf("root subcommands = %v, want %v", got, want)
	}
	for _, box := range boxes {
		boxCmd := findSub(t, root, box)
		if got, want := subNames(boxCmd), []string{"down", "enter", "exec", "ls", "up"}; !slices.Equal(got, want) {
			t.Errorf("box %s subcommands = %v, want %v", box, got, want)
		}
	}
	all := findSub(t, root, "all")
	if got, want := subNames(all), []string{"down", "ls"}; !slices.Equal(got, want) {
		t.Errorf("all subcommands = %v, want %v", got, want)
	}

	// The in-container entrypoint is a hidden subcommand, not a root flag.
	if cmd := findSub(t, root, "entrypoint"); !cmd.Hidden {
		t.Error("entrypoint command is not hidden")
	}
	if f := root.Flags().Lookup("inner"); f != nil {
		t.Errorf("old inner flag still exists: %v", f)
	}
}

func TestEntrypointCommand(t *testing.T) {
	home := t.TempDir()
	runtimeDir := filepath.Join(home, "runtime")
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Setenv("BSB_ENTRYPOINT", "")
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	for _, key := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}

	_, err := execRoot(t, "entrypoint")
	if got := exitCode(err); got != 1 {
		t.Fatalf("direct entrypoint exit code = %d, want 1 (err %v)", got, err)
	}
	if err == nil || !strings.Contains(err.Error(), "entrypoint must be launched by bsb enter") {
		t.Fatalf("direct entrypoint error = %v, want launcher requirement", err)
	}
	if _, err := os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Errorf("direct entrypoint created runtime dir or returned an unexpected stat error: %v", err)
	}

	for _, args := range [][]string{{}, {"__complete", ""}} {
		out, err := execRoot(t, args...)
		if err != nil {
			t.Fatalf("bsb %v: %v", args, err)
		}
		if strings.Contains(out, "entrypoint") {
			t.Errorf("bsb %v exposed the hidden entrypoint:\n%s", args, out)
		}
	}
}

func TestNoopOutputFlagScope(t *testing.T) {
	box := testBox(t)
	home := t.TempDir()
	runtimeDir := filepath.Join(home, "runtime")
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Setenv("BSB_ENTRYPOINT", "1")
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	for _, key := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}

	rejected := []struct {
		name     string
		args     []string
		wantFlag string
	}{
		{name: "boxes dry-run", args: []string{"boxes", "--dry-run"}, wantFlag: "dry-run"},
		{name: "boxes verbose", args: []string{"--verbose", "boxes"}, wantFlag: "verbose"},
		{name: "boxes explicit false", args: []string{"boxes", "--verbose=false"}, wantFlag: "verbose"},
		{name: "show spec dry-run", args: []string{box, "--show-spec", "--dry-run=ro"}, wantFlag: "dry-run"},
		{name: "show spec verbose", args: []string{"--verbose", box, "--show-spec"}, wantFlag: "verbose"},
		{name: "entrypoint dry-run", args: []string{"entrypoint", "--dry-run"}, wantFlag: "dry-run"},
		{name: "entrypoint verbose", args: []string{"--verbose", "entrypoint"}, wantFlag: "verbose"},
	}
	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			_, err := execRoot(t, tc.args...)
			if !errors.Is(err, errUsage) {
				t.Fatalf("error = %v, want errUsage", err)
			}
			if got := exitCode(err); got != 2 {
				t.Errorf("exit code = %d, want 2", got)
			}
			want := "--" + tc.wantFlag + " is not supported"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("error = %v, want it to contain %q", err, want)
			}
		})
	}

	allowed := []struct {
		name string
		args []string
	}{
		{name: "root help", args: []string{"--verbose"}},
		{name: "box help", args: []string{"--dry-run", box}},
		{name: "boxes help", args: []string{"boxes", "--help", "--verbose"}},
		{name: "entrypoint help", args: []string{"entrypoint", "--help", "--verbose"}},
		{name: "completion", args: []string{"completion", "bash", "--verbose"}},
	}
	for _, tc := range allowed {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := execRoot(t, tc.args...); err != nil {
				t.Errorf("bsb %v: %v\n%s", tc.args, err, out)
			}
		})
	}
	if _, err := os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Errorf("rejected entrypoint created runtime dir or returned an unexpected stat error: %v", err)
	}
}

func TestUsageErrors(t *testing.T) {
	box := testBox(t)
	cases := []struct {
		name string
		args []string
	}{
		{"unknown box", []string{"bogus"}},
		{"unknown box with subcommand", []string{"bogus", "ls"}},
		{"unknown subcommand", []string{box, "bogus"}},
		{"box group takes no dirs", []string{box, "/a"}},
		{"up needs a project", []string{box, "up"}},
		{"all does not support up", []string{"all", "up"}},
		{"all does not support enter", []string{"all", "enter"}},
		{"all does not support exec", []string{"all", "exec"}},
		{"all down takes no dirs", []string{"all", "down", "/a"}},
		{"all ls takes no dirs", []string{"all", "ls", "/a"}},
		{"boxes takes no args", []string{"boxes", "extra"}},
		{"ls takes no dirs", []string{box, "ls", "/a"}},
		{"unknown flag", []string{box, "ls", "--bogus"}},
		{"old inner flag is removed", []string{"--inner"}},
		{"entrypoint takes no args", []string{"entrypoint", "extra"}},
		{"flag not scoped to exec", []string{box, "exec", "--package", "x"}},
		{"devshell not scoped to enter", []string{box, "enter", "someref", "--devshell", "/a"}},
		{"flag not scoped to ls", []string{box, "ls", "--ro-bind", "/a"}},
		{"exec needs a ref and command", []string{box, "exec"}},
		{"exec needs a command", []string{box, "exec", "someref"}},
		{"exec missing command after separator", []string{box, "exec", "someref", "--"}},
		{"exec empty command", []string{box, "exec", "someref", "--", ""}},
		{"enter needs a ref", []string{box, "enter"}},
		{"enter takes exactly one ref", []string{box, "enter", "a", "b"}},
		{"down needs a ref", []string{box, "down"}},
		{"down takes exactly one ref", []string{box, "down", "a", "b"}},
		{"enter no longer takes unsafe-bind", []string{box, "enter", "someref", "--unsafe-bind", "/a"}},
		{"down no longer takes unsafe-bind", []string{box, "down", "someref", "--unsafe-bind", "/a"}},
		{"old start is removed", []string{box, "start"}},
		{"old stop is removed", []string{box, "stop"}},
	}
	for _, tc := range cases {
		_, err := execRoot(t, tc.args...)
		if !errors.Is(err, errUsage) {
			t.Errorf("%s: %v error = %v, want errUsage", tc.name, tc.args, err)
		}
		if got := exitCode(err); got != 2 {
			t.Errorf("%s: %v exit code = %d, want 2", tc.name, tc.args, got)
		}
	}
}

// assertLineWidth fails if any output line exceeds max columns. fang wraps
// Long and error text at its render width (pinned to 100 by TestMain) but
// never wraps flag descriptions, so this pins the flag help texts too.
func assertLineWidth(t *testing.T, out string, max int) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if n := len([]rune(line)); n > max {
			t.Errorf("line exceeds %d columns (%d): %q", max, n, line)
		}
	}
}

func TestHelp(t *testing.T) {
	box := testBox(t)

	// bare bsb prints help listing the boxes
	out, err := execRoot(t)
	if err != nil {
		t.Fatalf("bare bsb: %v", err)
	}
	for _, b := range append(spec.Boxes(), "all", "boxes") {
		if !strings.Contains(out, b) {
			t.Errorf("root help missing %q", b)
		}
	}
	assertLineWidth(t, out, 100)

	// the box group prints help listing its subcommands
	out, err = execRoot(t, box)
	if err != nil {
		t.Fatalf("bsb %s: %v", box, err)
	}
	for _, sub := range []string{"up", "down", "enter", "exec", "ls"} {
		if !strings.Contains(out, sub) {
			t.Errorf("box %s help missing %q", box, sub)
		}
	}
	assertLineWidth(t, out, 100)

	// subcommand help is specific: its own usage line, no sibling commands
	out, err = execRoot(t, box, "exec", "--help")
	if err != nil {
		t.Fatalf("bsb %s exec --help: %v", box, err)
	}
	normalized := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"bsb " + box + " exec", "exec <ref> -- <command>",
		"unique dash-aligned suffix", "within this box", "podman hex IDs are not accepted",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("exec help missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"up <project>", "Ensure the box container"} {
		if strings.Contains(normalized, unwanted) {
			t.Errorf("exec help leaks sibling command text %q:\n%s", unwanted, out)
		}
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, box, "enter", "--help")
	if err != nil {
		t.Fatalf("bsb %s enter --help: %v", box, err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"enter <ref>", "default interactive shell (fish)", "unique dash-aligned suffix", "within this box",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("enter help missing %q:\n%s", want, out)
		}
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, box, "down", "--help")
	if err != nil {
		t.Fatalf("bsb %s down --help: %v", box, err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"down <ref>", "unique dash-aligned suffix", "podman hex IDs are not accepted"} {
		if !strings.Contains(normalized, want) {
			t.Errorf("down help missing %q:\n%s", want, out)
		}
	}
	assertLineWidth(t, out, 100)

	for _, args := range [][]string{{box, "ls", "--help"}, {"all", "ls", "--help"}} {
		out, err = execRoot(t, args...)
		if err != nil {
			t.Fatalf("bsb %v: %v", args, err)
		}
		normalized = strings.Join(strings.Fields(out), " ")
		for _, want := range []string{"--format", ".Box", ".Mounts", "{{json .}}", "JSON Lines"} {
			if !strings.Contains(normalized, want) {
				t.Errorf("bsb %v help missing %q:\n%s", args, want, out)
			}
		}
		assertLineWidth(t, out, 100)
	}

	// up help carries the most flags and the longest Long text
	out, err = execRoot(t, box, "up", "--help")
	if err != nil {
		t.Fatalf("bsb %s up --help: %v", box, err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"--devshell", "--recreate", "configuration revision", "only its devShell is used by default",
		"Additional dirs are plain mounts", "container name on success", "unique dash-aligned suffix",
		"up <project> [extra-dir...]", "never defaults to the current directory",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("up help missing %q:\n%s", want, out)
		}
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "all", "down", "--help")
	if err != nil {
		t.Fatalf("bsb all down --help: %v", err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"--yes", "non-interactive use requires --yes", "Dry-run never prompts"} {
		if !strings.Contains(normalized, want) {
			t.Errorf("all down help missing %q:\n%s", want, out)
		}
	}
	assertLineWidth(t, out, 100)
}

func TestHelpBodyTextUsesTerminalForeground(t *testing.T) {
	// TestMain disables color globally; re-enable it for this regression case.
	t.Setenv("NO_COLOR", "")
	t.Setenv("CLICOLOR_FORCE", "1")

	out, err := execRoot(t, testBox(t), "up", "--help")
	if err != nil {
		t.Fatalf("up help: %v", err)
	}
	for _, unwanted := range []string{"\x1b[37m", "\x1b[97m"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("help contains white body-text sequence %q", unwanted)
		}
	}
	for _, wanted := range []string{"\x1b[1;34m", "\x1b[35m"} {
		if !strings.Contains(out, wanted) {
			t.Errorf("help lost accent sequence %q", wanted)
		}
	}
}

func TestVersion(t *testing.T) {
	out, err := execRoot(t, "--version")
	if err != nil {
		t.Fatalf("bsb --version: %v", err)
	}
	if !strings.Contains(out, prog+" version "+version) {
		t.Errorf("version output = %q, want it to contain %q", out, prog+" version "+version)
	}
}

func TestShowSpec(t *testing.T) {
	box := testBox(t)
	out, err := execRoot(t, box, "--show-spec")
	if err != nil {
		t.Fatalf("bsb %s --show-spec: %v", box, err)
	}
	want, err := spec.JSON(box)
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Errorf("show-spec output differs from the embedded spec of %s", box)
	}
}

func TestLsFormatCommands(t *testing.T) {
	box := testBox(t)
	name := "bsb-" + box + "-proj-a1b2c3d4"
	metaJSON, err := meta.Encode(meta.Meta{
		Version:  meta.Version,
		Project:  "/home/u/proj",
		Mounts:   []meta.Mount{{Src: "/home/u/proj", Mode: "rw"}},
		Packages: []string{"curl", "jq"},
		Revision: "abc123",
	})
	if err != nil {
		t.Fatal(err)
	}
	oneRow := name + "\t" + box + "\t" + metaJSON + "\tUp 2 hours"
	twoRows := oneRow + "\nbsb-other-old-c0ffee00\tother\t<no value>\tExited (0) 3 days ago"

	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$BSB_TEST_LOG"
if [ "$1" = container ] && [ "$2" = ls ]; then
  if [ "${FAKE_PODMAN_CODE:-0}" -ne 0 ]; then
    exit "$FAKE_PODMAN_CODE"
  fi
  printf '%s\n' "$FAKE_LS_ROWS"
  exit 0
fi
exit 99
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BSB_TEST_LOG", log)

	cases := []struct {
		name         string
		rows         string
		podmanCode   string
		args         []string
		want         string
		wantContains []string
		wantCode     int
		wantErr      string
		wantQuery    bool
	}{
		{
			name: "box default unchanged", rows: oneRow, args: []string{box, "ls"},
			want:      name + "\n  project: /home/u/proj\n  mounts:\n    /home/u/proj (rw)\n  packages: curl, jq\n",
			wantQuery: true,
		},
		{
			name: "box quiet names", rows: oneRow, args: []string{box, "ls", "--format", "{{.Name}}"},
			want: name + "\n", wantQuery: true,
		},
		{
			name: "verbose uses command error writer", rows: oneRow,
			args:         []string{"--verbose", box, "ls", "--format", "{{.Name}}"},
			wantContains: []string{name, "podman container ls", "-> exit 0"},
			wantQuery:    true,
		},
		{
			name: "all default unchanged", rows: twoRows, args: []string{"all", "ls"},
			want: box + " " + name + "\nother bsb-other-old-c0ffee00\n", wantQuery: true,
		},
		{
			name: "all custom fields", rows: twoRows,
			args:      []string{"all", "ls", "--format", "{{.Box}} {{.Name}} {{.Status}}"},
			want:      box + " " + name + " Up 2 hours\nother bsb-other-old-c0ffee00 Exited (0) 3 days ago\n",
			wantQuery: true,
		},
		{
			name: "invalid template", rows: oneRow, args: []string{box, "ls", "--format", "{{"},
			wantCode: 2, wantErr: "invalid --format",
		},
		{
			name: "unknown field", rows: oneRow, args: []string{"all", "ls", "--format", "{{.Missing}}"},
			wantCode: 2, wantErr: "Missing", wantQuery: true,
		},
		{
			name: "box query failure", rows: oneRow, podmanCode: "7", args: []string{box, "ls"},
			wantCode: 1, wantErr: "list containers for box " + box, wantQuery: true,
		},
		{
			name: "all query failure", rows: twoRows, podmanCode: "7", args: []string{"all", "ls"},
			wantCode: 1, wantErr: "list all containers", wantQuery: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_LS_ROWS", tc.rows)
			t.Setenv("FAKE_PODMAN_CODE", tc.podmanCode)
			if err := os.WriteFile(log, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := execRoot(t, tc.args...)
			if got := exitCode(err); got != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (err %v); output:\n%s", got, tc.wantCode, err, out)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
			} else if tc.wantContains != nil {
				for _, want := range tc.wantContains {
					if !strings.Contains(out, want) {
						t.Errorf("output missing %q:\n%s", want, out)
					}
				}
			} else if out != tc.want {
				t.Errorf("output =\n%q\nwant\n%q", out, tc.want)
			}
			data, readErr := os.ReadFile(log)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantQuery && !strings.Contains(string(data), psLsFormat) {
				t.Errorf("podman calls do not use the shared listing format:\n%s", data)
			}
			if !tc.wantQuery && len(data) != 0 {
				t.Errorf("invalid template ran podman:\n%s", data)
			}
		})
	}
}

func TestCompletion(t *testing.T) {
	box := testBox(t)

	// the root completes the box names and "all"
	out, err := execRoot(t, "__complete", "")
	if err != nil {
		t.Fatalf("__complete root: %v", err)
	}
	for _, b := range append(spec.Boxes(), "all", "boxes") {
		if !strings.Contains(out, b) {
			t.Errorf("root completion missing %q", b)
		}
	}

	// a box completes its subcommands
	out, err = execRoot(t, "__complete", box, "")
	if err != nil {
		t.Fatalf("__complete box: %v", err)
	}
	for _, sub := range []string{"up", "down", "enter", "exec", "ls"} {
		if !strings.Contains(out, sub) {
			t.Errorf("box %s completion missing %q", box, sub)
		}
	}

	// all completes only down and ls
	out, err = execRoot(t, "__complete", "all", "")
	if err != nil {
		t.Fatalf("__complete all: %v", err)
	}
	for _, sub := range []string{"down", "ls"} {
		if !strings.Contains(out, sub) {
			t.Errorf("all completion missing %q", sub)
		}
	}
	for _, unwanted := range []string{"up", "enter", "exec"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("all completion unexpectedly offers %q", unwanted)
		}
	}
}

func TestFlagScoping(t *testing.T) {
	box := testBox(t)
	root := newRootCmd()
	boxCmd := findSub(t, root, box)

	for _, flag := range []string{"dry-run", "verbose"} {
		if root.PersistentFlags().Lookup(flag) == nil {
			t.Errorf("root missing persistent flag --%s", flag)
		}
	}
	if boxCmd.Flags().Lookup("show-spec") == nil {
		t.Errorf("box group missing flag --show-spec")
	}

	upCmd := findSub(t, boxCmd, "up")
	for _, flag := range []string{"ro-bind", "unsafe-bind", "package", "devshell", "recreate"} {
		if upCmd.Flags().Lookup(flag) == nil {
			t.Errorf("up missing flag --%s", flag)
		}
	}

	// Container commands complete refs and have no lifecycle flags.
	for _, sub := range []string{"down", "enter", "exec"} {
		subCmd := findSub(t, boxCmd, sub)
		for _, flag := range []string{"ro-bind", "unsafe-bind", "package", "devshell", "yes", "recreate"} {
			if subCmd.Flags().Lookup(flag) != nil {
				t.Errorf("%s unexpectedly has flag --%s", sub, flag)
			}
		}
		if subCmd.ValidArgsFunction == nil {
			t.Errorf("%s missing ValidArgsFunction for ref completion", sub)
		}
	}

	execCmd := findSub(t, boxCmd, "exec")
	for _, flag := range []string{"interactive", "tty"} {
		if execCmd.Flags().Lookup(flag) == nil {
			t.Errorf("exec missing flag --%s", flag)
		}
	}

	lsCmd := findSub(t, boxCmd, "ls")
	if lsCmd.Flags().Lookup("format") == nil {
		t.Error("ls missing flag --format")
	}
	for _, flag := range []string{"ro-bind", "unsafe-bind", "package", "devshell", "recreate"} {
		if lsCmd.Flags().Lookup(flag) != nil {
			t.Errorf("ls unexpectedly has flag --%s", flag)
		}
	}

	allCmd := findSub(t, root, "all")
	allDownCmd := findSub(t, allCmd, "down")
	if allDownCmd.Flags().Lookup("yes") == nil {
		t.Error("all down missing flag --yes")
	}
	if allLsCmd := findSub(t, allCmd, "ls"); allLsCmd.Flags().Lookup("format") == nil {
		t.Error("all ls missing flag --format")
	}
}

func TestExecCommandArgsPassThrough(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		wantCommand []string
	}{
		{name: "separator", args: []string{"someref", "--", "sh", "-c", "echo hi; exit 3"}, wantCommand: []string{"sh", "-c", "echo hi; exit 3"}},
		{name: "no separator", args: []string{"someref", "sh", "-c", "echo hi; exit 3"}, wantCommand: []string{"sh", "-c", "echo hi; exit 3"}},
		{name: "bsb flags belong to command", args: []string{"someref", "echo", "--dry-run", "--help"}, wantCommand: []string{"echo", "--dry-run", "--help"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := newRootCmd()
			cmd := findSub(t, findSub(t, root, testBox(t)), "exec")
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			args := cmd.Flags().Args()
			ref, command, err := splitExecArgs(args)
			if err != nil {
				t.Fatal(err)
			}
			if ref != "someref" {
				t.Errorf("exec ref = %q, want someref", ref)
			}
			if !slices.Equal(command, tc.wantCommand) {
				t.Errorf("exec command = %q, want %q", command, tc.wantCommand)
			}
			if err := cmd.Args(cmd, args); err != nil {
				t.Errorf("exec args validation: %v", err)
			}
			if got := root.PersistentFlags().Lookup("dry-run").Value.String(); got != "" {
				t.Errorf("command flag changed bsb dry-run mode to %q", got)
			}
		})
	}
}

func TestExecCommandTraversal(t *testing.T) {
	box := testBox(t)
	name := "bsb-" + box + "-proj-1de05146"
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$BSB_TEST_LOG"
if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_NAME"
elif [ "$1" = container ] && [ "$2" = inspect ]; then
  printf 'true\n'
elif [ "$1" = exec ]; then
  exit "${FAKE_EXEC_CODE:-0}"
else
  exit 99
fi
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BSB_TEST_LOG", log)
	t.Setenv("FAKE_NAME", name)

	cases := []struct {
		name     string
		code     string
		wantCode int
	}{
		{name: "success", code: "0", wantCode: 0},
		{name: "command failure", code: "7", wantCode: 7},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_EXEC_CODE", tc.code)
			if err := os.WriteFile(log, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := execRoot(t, box, "exec", "1de05146", "--", "sh", "-c", "true")
			if got := exitCode(err); got != tc.wantCode {
				t.Errorf("exec exit code = %d, want %d (err %v)", got, tc.wantCode, err)
			}
			data, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), "exec "+name+" sh -c true") {
				t.Errorf("podman calls =\n%s", data)
			}
		})
	}
}

func TestDryRunFlagModes(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want dryRunMode
	}{
		{name: "bare defaults to read-only", args: []string{"--dry-run"}, want: dryRunRO},
		{name: "explicit read-only", args: []string{"--dry-run=ro"}, want: dryRunRO},
		{name: "explicit live", args: []string{"--dry-run=live"}, want: dryRunLive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := newRootCmd()
			flags := root.PersistentFlags()
			if err := flags.Parse(tc.args); err != nil {
				t.Fatalf("Parse(%v): %v", tc.args, err)
			}
			got := dryRunMode(flags.Lookup("dry-run").Value.String())
			if got != tc.want {
				t.Errorf("Parse(%v) mode = %q, want %q", tc.args, got, tc.want)
			}
		})
	}
}

func TestDryRunFlagRejectsInvalidMode(t *testing.T) {
	box := testBox(t)
	for _, value := range []string{"bogus", ""} {
		_, err := execRoot(t, "--dry-run="+value, box, "ls")
		if !errors.Is(err, errUsage) {
			t.Errorf("--dry-run=%s error = %v, want errUsage", value, err)
		}
		if got := exitCode(err); got != 2 {
			t.Errorf("--dry-run=%s exit code = %d, want 2", value, got)
		}
	}
}
