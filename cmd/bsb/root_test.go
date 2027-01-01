package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/spf13/cobra"

	"bsb/internal/meta"
	"bsb/internal/naming"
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
	oldApp, hadApp := os.LookupEnv("BSB_APP")
	defer func() {
		var err error
		if hadApp {
			err = os.Setenv("BSB_APP", oldApp)
		} else {
			err = os.Unsetenv("BSB_APP")
		}
		if err != nil {
			t.Errorf("restore BSB_APP: %v", err)
		}
	}()
	err := execute(root)
	return buf.String(), err
}

// testBox returns the first embedded box name; the tests derive everything
// from the embedded specs so they hold for any box set.
func testBox(t *testing.T) string {
	t.Helper()
	boxes := spec.Boxes()
	if len(boxes) == 0 {
		t.Fatal("no embedded boxes")
	}
	return boxes[0]
}

func subNames(cmd *cobra.Command) []string {
	var names []string
	for _, c := range cmd.Commands() {
		names = append(names, c.Name())
	}
	slices.Sort(names)
	return names
}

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

func completionCandidates(out string) []string {
	var names []string
	for _, line := range strings.Split(out, "\n") {
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		name, _, _ := strings.Cut(line, "\t")
		names = append(names, name)
	}
	return names
}

func requireCandidates(t *testing.T, out string, want ...string) {
	t.Helper()
	got := completionCandidates(out)
	for _, candidate := range want {
		if !slices.Contains(got, candidate) {
			t.Errorf("completion candidates = %v, want it to contain %q; output:\n%s", got, candidate, out)
		}
	}
}

func isolateEntrypointEnv(t *testing.T, marker string) string {
	t.Helper()
	home := t.TempDir()
	runtimeDir := filepath.Join(home, "runtime")
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Setenv("BSB_ENTRYPOINT", marker)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	for _, key := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	return runtimeDir
}

func installFakePodman(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	script := "#!/bin/sh\nprintf '%s\\tBSB_APP=%s\\n' \"$*\" \"${BSB_APP-}\" >> \"$BSB_TEST_LOG\"\n" + body
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("BSB_TEST_LOG", log)
	return log
}

func resetCalls(t *testing.T, log string) {
	t.Helper()
	if err := os.WriteFile(log, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readCalls(t *testing.T, log string) string {
	t.Helper()
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestTreeStructure(t *testing.T) {
	root := newRootCmd()
	want := []string{"boxes", "down", "enter", "entrypoint", "exec", "ls", "up"}
	slices.Sort(want)
	got := subNames(root)
	if !slices.Equal(got, want) {
		t.Errorf("root subcommands = %v, want %v", got, want)
	}
	if cmd := findSub(t, root, "entrypoint"); !cmd.Hidden {
		t.Error("entrypoint command is not hidden")
	}
	if f := root.Flags().Lookup("inner"); f != nil {
		t.Errorf("old inner flag still exists: %v", f)
	}
}

func TestCommandNamesArePositionalBoxArgs(t *testing.T) {
	cases := []struct {
		name     string
		args     []string
		wantCmd  string
		wantArgs []string
	}{
		{
			name: "up as box", args: []string{"up", "up", "/project"},
			wantCmd: "up", wantArgs: []string{"up", "/project"},
		},
		{
			name: "ls as box", args: []string{"ls", "ls"},
			wantCmd: "ls", wantArgs: []string{"ls"},
		},
		{
			name: "help as box", args: []string{"boxes", "help"},
			wantCmd: "boxes", wantArgs: []string{"help"},
		},
		{
			name: "entrypoint as box", args: []string{"up", "entrypoint", "/project"},
			wantCmd: "up", wantArgs: []string{"entrypoint", "/project"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, args, err := newRootCmd().Find(tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if cmd.Name() != tc.wantCmd || !slices.Equal(args, tc.wantArgs) {
				t.Errorf(
					"Find(%v) = command %q, args %v; want command %q, args %v",
					tc.args, cmd.Name(), args, tc.wantCmd, tc.wantArgs,
				)
			}
		})
	}
}

func TestEntrypointCommand(t *testing.T) {
	runtimeDir := isolateEntrypointEnv(t, "")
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

func TestEntrypointForwardsShell(t *testing.T) {
	isolateEntrypointEnv(t, "1")
	oldUmask := syscall.Umask(0o077)
	defer syscall.Umask(oldUmask)
	_, err := execRoot(t, "entrypoint", "--", " missing-custom ")
	if got := exitCode(err); got != 1 {
		t.Fatalf("entrypoint exit code = %d, want 1 (err %v)", got, err)
	}
	if err == nil || !strings.Contains(err.Error(), "missing-custom") {
		t.Errorf("entrypoint error = %v, want the forwarded shell name", err)
	}
}

func TestNoopOutputFlagScope(t *testing.T) {
	box := testBox(t)
	runtimeDir := isolateEntrypointEnv(t, "1")
	rejected := []struct {
		name     string
		args     []string
		wantFlag string
	}{
		{name: "boxes dry-run", args: []string{"boxes", "--dry-run"}, wantFlag: "dry-run"},
		{name: "boxes verbose", args: []string{"--verbose", "boxes"}, wantFlag: "verbose"},
		{name: "boxes explicit false", args: []string{"boxes", "--verbose=false"}, wantFlag: "verbose"},
		{name: "box spec dry-run", args: []string{"boxes", box, "--dry-run=ro"}, wantFlag: "dry-run"},
		{name: "box spec verbose", args: []string{"--verbose", "boxes", box}, wantFlag: "verbose"},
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
		{name: "up help", args: []string{"up", "--help", "--dry-run"}},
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
		{"unknown command", []string{"bogus"}},
		{"old box form", []string{box, "ls"}},
		{"old box up form", []string{box, "up"}},
		{"old all form", []string{"all", "ls"}},
		{"up needs box and project", []string{"up"}},
		{"up needs project", []string{"up", box}},
		{"up unknown box", []string{"up", "bogus", "/a"}},
		{"up all is not a box", []string{"up", "all", "/a"}},
		{"down needs a ref", []string{"down"}},
		{"down takes exactly one ref", []string{"down", "a", "b"}},
		{"down all rejects yes", []string{"down", "all", "--yes"}},
		{"enter needs a ref", []string{"enter"}},
		{"enter takes exactly one ref", []string{"enter", "a", "b"}},
		{"exec needs a ref and command", []string{"exec"}},
		{"exec needs a command", []string{"exec", "someref"}},
		{"exec missing command after separator", []string{"exec", "someref", "--"}},
		{"exec empty command", []string{"exec", "someref", "--", ""}},
		{"ls takes at most one selector", []string{"ls", "all", "extra"}},
		{"ls unknown box", []string{"ls", "bogus"}},
		{"boxes takes at most one box", []string{"boxes", "a", "b"}},
		{"boxes unknown box", []string{"boxes", "bogus"}},
		{"unknown flag", []string{"ls", "--bogus"}},
		{"old inner flag is removed", []string{"--inner"}},
		{"entrypoint takes at most one shell", []string{"entrypoint", "bash", "extra"}},
		{"entrypoint rejects empty shell", []string{"entrypoint", "--", ""}},
		{"enter no longer takes shell", []string{"enter", "someref", "--shell", "zsh"}},
		{"entrypoint rejects whitespace shell", []string{"entrypoint", "--", "   "}},
		{"flag not scoped to exec", []string{"exec", "--package", "x"}},
		{"devshell not scoped to enter", []string{"enter", "someref", "--devshell", "/a"}},
		{"flag not scoped to ls", []string{"ls", "--ro-bind", "/a"}},
		{"enter no longer takes unsafe-bind", []string{"enter", "someref", "--unsafe-bind", "/a"}},
		{"down no longer takes unsafe-bind", []string{"down", "someref", "--unsafe-bind", "/a"}},
		{"old start is removed", []string{"start"}},
		{"old stop is removed", []string{"stop"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := execRoot(t, tc.args...)
			if !errors.Is(err, errUsage) {
				t.Errorf("error = %v, want errUsage", err)
			}
			if got := exitCode(err); got != 2 {
				t.Errorf("exit code = %d, want 2", got)
			}
		})
	}
}

func assertLineWidth(t *testing.T, out string, max int) {
	t.Helper()
	for _, line := range strings.Split(out, "\n") {
		if n := len([]rune(line)); n > max {
			t.Errorf("line exceeds %d columns (%d): %q", max, n, line)
		}
	}
}

func TestHelp(t *testing.T) {
	out, err := execRoot(t)
	if err != nil {
		t.Fatalf("bare bsb: %v", err)
	}
	for _, want := range []string{"up", "down", "enter", "exec", "ls", "boxes"} {
		if !strings.Contains(out, want) {
			t.Errorf("root help missing %q", want)
		}
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "exec", "--help")
	if err != nil {
		t.Fatalf("bsb exec --help: %v", err)
	}
	normalized := strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"bsb exec", "exec <ref> -- <command>", "unique dash-aligned suffix",
		"across all bsb boxes", "podman hex IDs are not accepted",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("exec help missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"up <box>", "Ensure the box container"} {
		if strings.Contains(normalized, unwanted) {
			t.Errorf("exec help leaks sibling command text %q:\n%s", unwanted, out)
		}
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "enter", "--help")
	if err != nil {
		t.Fatalf("bsb enter --help: %v", err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"enter <ref>", "bash by default", "available inside the container", "across all bsb boxes"} {
		if !strings.Contains(normalized, want) {
			t.Errorf("enter help missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(normalized, "--shell") {
		t.Errorf("enter help still mentions --shell:\n%s", out)
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "down", "--help")
	if err != nil {
		t.Fatalf("bsb down --help: %v", err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"down <ref>|all", "across all bsb boxes", "interactive confirmation",
		"Real non-interactive bulk removal is forbidden", "Dry-run never prompts",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("down help missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(normalized, "--yes") {
		t.Errorf("down help still mentions --yes:\n%s", out)
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "ls", "--help")
	if err != nil {
		t.Fatalf("bsb ls --help: %v", err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"ls [box|all]", "--format", "--filter", "field=value", "field!=value", ".Box", ".Backend", ".Status", ".Detail", ".Mounts", "{{json .}}", "JSON Lines",
		"running, stopped, paused, or unknown", "compact box-and-name lines by default", "detailed blocks", "With all",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("ls help missing %q:\n%s", want, out)
		}
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "up", "--help")
	if err != nil {
		t.Fatalf("bsb up --help: %v", err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{
		"--devshell", "--recreate", "configuration revision", "only its devShell is used by default",
		"Additional dirs are plain mounts", "container name on success", "across all bsb boxes",
		"up <box> <project> [extra-dir...]", "never defaults to the current directory",
		":ro or :rw", "project defaults to rw and extra dirs to ro",
		"canonical project path without its mode suffix", "mount modes and other settings",
		"All dirs must exist",
	} {
		if !strings.Contains(normalized, want) {
			t.Errorf("up help missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(normalized, "--ro-bind") {
		t.Errorf("up help still mentions removed --ro-bind:\n%s", out)
	}
	assertLineWidth(t, out, 100)

	out, err = execRoot(t, "boxes", "--help")
	if err != nil {
		t.Fatalf("bsb boxes --help: %v", err)
	}
	normalized = strings.Join(strings.Fields(out), " ")
	for _, want := range []string{"boxes [box]", "embedded spec JSON"} {
		if !strings.Contains(normalized, want) {
			t.Errorf("boxes help missing %q:\n%s", want, out)
		}
	}
	assertLineWidth(t, out, 100)
}

func TestHelpBodyTextUsesTerminalForeground(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("CLICOLOR_FORCE", "1")
	out, err := execRoot(t, "up", "--help")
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
	out, err := execRoot(t, "boxes", box)
	if err != nil {
		t.Fatalf("bsb boxes %s: %v", box, err)
	}
	want, err := spec.JSON(box)
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Errorf("box spec output differs from the embedded spec of %s", box)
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
	oneRow := name + "\t" + box + "\t" + metaJSON + "\trunning\tUp 2 hours"
	twoRows := oneRow + "\nbsb-other-old-c0ffee00\tother\t<no value>\texited\tExited (0) 3 days ago"
	log := installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  if [ "${FAKE_PODMAN_CODE:-0}" -ne 0 ]; then
    exit "$FAKE_PODMAN_CODE"
  fi
  printf '%s\n' "$FAKE_LS_ROWS"
  exit 0
fi
exit 99
`)

	cases := []struct {
		name          string
		rows          string
		podmanCode    string
		args          []string
		want          string
		wantContains  []string
		wantCode      int
		wantErr       string
		wantQuery     bool
		wantBoxFilter bool
	}{
		{
			name: "box default", rows: oneRow, args: []string{"ls", box},
			want:      name + "\n  status: running\n  detail: Up 2 hours\n  project: /home/u/proj\n  mounts:\n    /home/u/proj (rw)\n  packages: curl, jq\n",
			wantQuery: true, wantBoxFilter: true,
		},
		{
			name: "box quiet names", rows: oneRow, args: []string{"ls", box, "--format", "{{.Name}}"},
			want: name + "\n", wantQuery: true, wantBoxFilter: true,
		},
		{
			name: "verbose uses command error writer", rows: oneRow,
			args:         []string{"--verbose", "ls", box, "--format", "{{.Name}}"},
			wantContains: []string{name, "podman container ls", "-> exit 0"},
			wantQuery:    true, wantBoxFilter: true,
		},
		{
			name: "bare ls defaults to all", rows: twoRows, args: []string{"ls"},
			want: box + " " + name + "\nother bsb-other-old-c0ffee00\n", wantQuery: true,
		},
		{
			name: "explicit all matches bare ls", rows: twoRows, args: []string{"ls", "all"},
			want: box + " " + name + "\nother bsb-other-old-c0ffee00\n", wantQuery: true,
		},
		{
			name: "status filter", rows: twoRows, args: []string{"ls", "all", "--filter", "status=running"},
			want: box + " " + name + "\n", wantQuery: true,
		},
		{
			name: "negated status filter", rows: twoRows, args: []string{"ls", "all", "--filter", "status!=running"},
			want: "other bsb-other-old-c0ffee00\n", wantQuery: true,
		},
		{
			name: "repeated filters", rows: twoRows,
			args:      []string{"ls", "all", "--filter", "status=running", "--filter", "box=other"},
			want:      "",
			wantQuery: true,
		},
		{
			name: "filter with format", rows: twoRows,
			args:      []string{"ls", "all", "--format", "{{.Name}}", "--filter", "status=running"},
			want:      name + "\n",
			wantQuery: true,
		},
		{
			name: "invalid filter", rows: oneRow, args: []string{"ls", "all", "--filter", "status"},
			wantCode: 2, wantErr: "invalid --filter",
		},
		{
			name: "unknown filter field", rows: oneRow, args: []string{"ls", "all", "--filter", "unknown=value"},
			wantCode: 2, wantErr: "unsupported --filter field",
		},
		{
			name: "all custom fields", rows: twoRows,
			args:      []string{"ls", "all", "--format", "{{.Box}} {{.Name}} {{.Status}} {{.Detail}}"},
			want:      box + " " + name + " running Up 2 hours\nother bsb-other-old-c0ffee00 stopped Exited (0) 3 days ago\n",
			wantQuery: true,
		},
		{
			name: "invalid template", rows: oneRow, args: []string{"ls", box, "--format", "{{"},
			wantCode: 2, wantErr: "invalid --format",
		},
		{
			name: "unknown field", rows: oneRow, args: []string{"ls", "all", "--format", "{{.Missing}}"},
			wantCode: 2, wantErr: "Missing", wantQuery: true,
		},
		{
			name: "box query failure", rows: oneRow, podmanCode: "7", args: []string{"ls", box},
			wantCode: 1, wantErr: "list containers for box " + box, wantQuery: true, wantBoxFilter: true,
		},
		{
			name: "all query failure", rows: twoRows, podmanCode: "7", args: []string{"ls"},
			wantCode: 1, wantErr: "list all containers", wantQuery: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_LS_ROWS", tc.rows)
			t.Setenv("FAKE_PODMAN_CODE", tc.podmanCode)
			resetCalls(t, log)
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
			calls := readCalls(t, log)
			if tc.wantQuery && !strings.Contains(calls, psLsFormat) {
				t.Errorf("podman calls do not use the shared listing format:\n%s", calls)
			}
			if tc.wantQuery && !strings.Contains(calls, "label=app=bsb") {
				t.Errorf("listing lost ownership filter:\n%s", calls)
			}
			if tc.wantBoxFilter && !strings.Contains(calls, "label=box="+box) {
				t.Errorf("box listing lost box filter:\n%s", calls)
			}
			if !tc.wantQuery && len(calls) != 0 {
				t.Errorf("invalid input ran podman:\n%s", calls)
			}
		})
	}
}

func TestUpDirCompletionRemainsDefault(t *testing.T) {
	upCmd := findSub(t, newRootCmd(), "up")
	for _, toComplete := range []string{"/tmp", "/tmp:", "/tmp:ro"} {
		comps, directive := upCmd.ValidArgsFunction(upCmd, []string{"box"}, toComplete)
		if len(comps) != 0 || directive != cobra.ShellCompDirectiveDefault {
			t.Errorf("completion for %q = %v, %v; want default file completion", toComplete, comps, directive)
		}
	}
}

func TestCompletion(t *testing.T) {
	out, err := execRoot(t, "__complete", "")
	if err != nil {
		t.Fatalf("__complete root: %v", err)
	}
	requireCandidates(t, out, "up", "down", "enter", "exec", "ls", "boxes")
	if slices.Contains(completionCandidates(out), "all") {
		t.Errorf("root completion unexpectedly offers the global selector all:\n%s", out)
	}

	out, err = execRoot(t, "__complete", "up", "")
	if err != nil {
		t.Fatalf("__complete up: %v", err)
	}
	requireCandidates(t, out, spec.Boxes()...)

	out, err = execRoot(t, "__complete", "ls", "")
	if err != nil {
		t.Fatalf("__complete ls: %v", err)
	}
	requireCandidates(t, out, append(spec.Boxes(), "all")...)

	out, err = execRoot(t, "__complete", "boxes", "")
	if err != nil {
		t.Fatalf("__complete boxes: %v", err)
	}
	requireCandidates(t, out, spec.Boxes()...)
	if slices.Contains(completionCandidates(out), "all") {
		t.Errorf("boxes completion unexpectedly offers all:\n%s", out)
	}
}

func TestGlobalRefCompletion(t *testing.T) {
	box := testBox(t)
	name := "bsb-" + box + "-proj-a1b2c3d4"
	other := "bsb-other-proj-e5f6a7b8"
	metaJSON, err := meta.Encode(meta.Meta{Version: meta.Version, Project: "/home/u/proj"})
	if err != nil {
		t.Fatal(err)
	}
	rows := name + "\t" + metaJSON + "\trunning\tUp 2 hours\n" + other + "\t<no value>\texited\tExited (0) 3 days ago"
	log := installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_COMPLETION_ROWS"
  exit 0
fi
exit 99
`)
	t.Setenv("FAKE_COMPLETION_ROWS", rows)

	out, err := execRoot(t, "__complete", "down", "")
	if err != nil {
		t.Fatalf("__complete down: %v", err)
	}
	requireCandidates(t, out, "all", name, other)
	if calls := readCalls(t, log); !strings.Contains(calls, "label=app=bsb") {
		t.Errorf("global completion lost ownership filter:\n%s", calls)
	}

	out, err = execRoot(t, "__complete", "enter", "")
	if err != nil {
		t.Fatalf("__complete enter: %v", err)
	}
	requireCandidates(t, out, name, other)
	if slices.Contains(completionCandidates(out), "all") {
		t.Errorf("enter completion unexpectedly offers all:\n%s", out)
	}

	resetCalls(t, log)
	out, err = execRoot(t, "__complete", "enter", name, "")
	if err != nil {
		t.Fatalf("__complete enter later arg: %v", err)
	}
	if calls := readCalls(t, log); calls != "" {
		t.Errorf("later enter arg queried podman:\n%s", calls)
	}
	if !strings.Contains(out, ":4") {
		t.Errorf("later enter arg did not disable file completion:\n%s", out)
	}

	out, err = execRoot(t, "__complete", "exec", "")
	if err != nil {
		t.Fatalf("__complete exec: %v", err)
	}
	requireCandidates(t, out, name, other)

	resetCalls(t, log)
	out, err = execRoot(t, "__complete", "exec", name, "")
	if err != nil {
		t.Fatalf("__complete exec later arg: %v", err)
	}
	if calls := readCalls(t, log); calls != "" {
		t.Errorf("later exec arg queried podman:\n%s", calls)
	}
	if !strings.Contains(out, ":0") {
		t.Errorf("later exec arg did not use default file completion:\n%s", out)
	}
}

func TestFlagScoping(t *testing.T) {
	root := newRootCmd()
	for _, flag := range []string{"dry-run", "verbose"} {
		if root.PersistentFlags().Lookup(flag) == nil {
			t.Errorf("root missing persistent flag --%s", flag)
		}
	}
	upCmd := findSub(t, root, "up")
	for _, flag := range []string{"unsafe-bind", "package", "devshell", "recreate"} {
		if upCmd.Flags().Lookup(flag) == nil {
			t.Errorf("up missing flag --%s", flag)
		}
	}
	if upCmd.Flags().Lookup("ro-bind") != nil {
		t.Error("up still has removed flag --ro-bind")
	}
	if upCmd.ValidArgsFunction == nil {
		t.Error("up missing box completion")
	}
	for _, sub := range []string{"down", "enter", "exec"} {
		subCmd := findSub(t, root, sub)
		for _, flag := range []string{"ro-bind", "unsafe-bind", "package", "devshell", "yes", "recreate"} {
			if subCmd.Flags().Lookup(flag) != nil {
				t.Errorf("%s unexpectedly has flag --%s", sub, flag)
			}
		}
		if subCmd.ValidArgsFunction == nil {
			t.Errorf("%s missing ValidArgsFunction for ref completion", sub)
		}
	}
	execCmd := findSub(t, root, "exec")
	for _, flag := range []string{"interactive", "tty"} {
		if execCmd.Flags().Lookup(flag) == nil {
			t.Errorf("exec missing flag --%s", flag)
		}
	}
	lsCmd := findSub(t, root, "ls")
	for _, flag := range []string{"format", "filter"} {
		if lsCmd.Flags().Lookup(flag) == nil {
			t.Errorf("ls missing flag --%s", flag)
		}
	}
	if lsCmd.ValidArgsFunction == nil {
		t.Error("ls missing selector completion")
	}
	if boxesCmd := findSub(t, root, "boxes"); boxesCmd.Flags().Lookup("show-spec") != nil {
		t.Error("boxes still has the old show-spec flag")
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
			cmd := findSub(t, root, "exec")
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
	log := installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_LS_ROW"
elif [ "$1" = container ] && [ "$2" = inspect ]; then
  printf 'true\n'
elif [ "$1" = exec ]; then
  exit "${FAKE_EXEC_CODE:-0}"
else
  exit 99
fi
`)
	t.Setenv("FAKE_LS_ROW", name+"\t"+box+"\t<no value>\trunning\tUp 2 hours")
	for _, tc := range []struct {
		name         string
		code         string
		wantCode     int
		wantReported bool
	}{
		{name: "success", code: "0", wantCode: 0},
		{name: "command failure", code: "7", wantCode: 7, wantReported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FAKE_EXEC_CODE", tc.code)
			resetCalls(t, log)
			out, err := execRoot(t, "exec", "1de05146", "--", "sh", "-c", "true")
			if got := exitCode(err); got != tc.wantCode {
				t.Errorf("exec exit code = %d, want %d (err %v)", got, tc.wantCode, err)
			}
			var exitErr exitError
			if got := errors.As(err, &exitErr); got != tc.wantReported {
				t.Errorf("errors.As(exitError) = %v, want %v (err %v)", got, tc.wantReported, err)
			}
			if out != "" {
				t.Errorf("exec diagnostics = %q, want none", out)
			}
			calls := readCalls(t, log)
			if !strings.Contains(calls, "label=app=bsb") {
				t.Errorf("global exec lost ownership filter:\n%s", calls)
			}
			if !strings.Contains(calls, "exec "+name+" sh -c true") {
				t.Errorf("podman calls =\n%s", calls)
			}
		})
	}
}

func TestGlobalDownAndEnter(t *testing.T) {
	box := testBox(t)
	name := "bsb-" + box + "-proj-a1b2c3d4"
	metaJSON, err := meta.Encode(meta.Meta{Version: meta.Version, Project: "/home/u/proj"})
	if err != nil {
		t.Fatal(err)
	}
	log := installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_LS_ROWS"
  exit 0
fi
if [ "$1" = container ] && [ "$2" = inspect ]; then
  case "$*" in
    *State.Running*) printf 'true\n' ;;
    *bsb.meta*) printf '%s\n' "$FAKE_META" ;;
    *) exit 98 ;;
  esac
  exit 0
fi
if [ "$1" = rm ] || [ "$1" = exec ]; then
  exit 0
fi
exit 99
`)
	t.Run("down suffix uses global ownership and exact name", func(t *testing.T) {
		t.Setenv("FAKE_LS_ROWS", name+"\t"+box+"\t<no value>\trunning\tUp 2 hours\nbsb-other-other-e5f6a7b8\tother\t<no value>\texited\tExited")
		t.Setenv("BSB_APP", "stale")
		loaded, loadErr := spec.Load(box)
		if loadErr != nil {
			t.Fatal(loadErr)
		}
		resetCalls(t, log)
		_, err := execRoot(t, "down", "a1b2c3d4")
		if err != nil {
			t.Fatal(err)
		}
		calls := readCalls(t, log)
		wantRemoval := "rm -f " + name + "\tBSB_APP=" + loaded.AppName
		if !strings.Contains(calls, "label=app=bsb") || !strings.Contains(calls, wantRemoval) {
			t.Errorf("podman calls missing ownership filter or resolved app env %q:\n%s", wantRemoval, calls)
		}
	})
	t.Run("down rejects cross box ambiguity", func(t *testing.T) {
		t.Setenv("FAKE_LS_ROWS", "bsb-vibe-a-deadbeef\tvibe\t<no value>\trunning\tUp\nbsb-opencode-b-deadbeef\topencode\t<no value>\trunning\tUp")
		resetCalls(t, log)
		out, err := execRoot(t, "down", "deadbeef")
		if got := exitCode(err); got != 2 {
			t.Fatalf("exit code = %d, want 2 (err %v)", got, err)
		}
		if !errors.Is(err, errUsage) {
			t.Errorf("error = %v, want usage classification", err)
		}
		var exitErr exitError
		if errors.As(err, &exitErr) {
			t.Errorf("error = %v, want ordinary usage error not exitError", err)
		}
		if got := strings.Count(strings.ToLower(out), "ambiguous ref"); got != 1 {
			t.Errorf("ambiguity diagnostic count = %d, want 1: %q", got, out)
		}
		if calls := readCalls(t, log); strings.Contains(calls, "rm -f") {
			t.Errorf("ambiguous ref removed a container:\n%s", calls)
		}
	})
	t.Run("down does not resolve an unlisted full name", func(t *testing.T) {
		t.Setenv("FAKE_LS_ROWS", "bsb-other-other-e5f6a7b8\tother\t<no value>\trunning\tUp")
		resetCalls(t, log)
		out, err := execRoot(t, "down", name)
		if got := exitCode(err); got != 2 {
			t.Fatalf("exit code = %d, want 2 (err %v)", got, err)
		}
		if !errors.Is(err, errUsage) {
			t.Errorf("error = %v, want usage classification", err)
		}
		if got := strings.Count(strings.ToLower(out), "no container matching"); got != 1 {
			t.Errorf("no-match diagnostic count = %d, want 1: %q", got, out)
		}
		calls := readCalls(t, log)
		if !strings.Contains(calls, "label=app=bsb") || strings.Contains(calls, "rm -f") {
			t.Errorf("podman calls =\n%s", calls)
		}
	})
	t.Run("enter loads resolved box and preserves marker", func(t *testing.T) {
		t.Setenv("FAKE_LS_ROWS", name+"\t"+box+"\t"+metaJSON+"\trunning\tUp 2 hours")
		t.Setenv("FAKE_META", metaJSON)
		resetCalls(t, log)
		_, err := execRoot(t, "enter", "a1b2c3d4")
		if err != nil {
			t.Fatal(err)
		}
		calls := readCalls(t, log)
		for _, want := range []string{"exec -i -e BSB_ENTRYPOINT=1", "-w /home/u/proj", "entrypoint"} {
			if !strings.Contains(calls, want) {
				t.Errorf("podman calls missing %q:\n%s", want, calls)
			}
		}
	})
}

func TestUpUsageDiagnosticUsesCommandErrorWriter(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	out, err := execRoot(t, "up", testBox(t), missing)
	if got := exitCode(err); got != 2 {
		t.Fatalf("up usage exit = %d, want 2 (err %v)", got, err)
	}
	if !errors.Is(err, naming.ErrUsage) {
		t.Errorf("error = %v, want naming usage classification", err)
	}
	var exitErr exitError
	if errors.As(err, &exitErr) {
		t.Errorf("error = %v, want ordinary usage error not exitError", err)
	}
	if got := strings.Count(strings.ToLower(out), "usage error: cannot resolve dir"); got != 1 {
		t.Errorf("up diagnostic count = %d, want 1: %q", got, out)
	}
}

func TestDownAllNonInteractiveForbidden(t *testing.T) {
	log := installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_NAMES"
  exit 0
fi
if [ "$1" = rm ]; then
  exit 0
fi
exit 99
`)
	box := testBox(t)
	rows := "bsb-" + box + "-a-1\t" + box + "\t<no value>\trunning\tUp\n" +
		"bsb-" + box + "-b-2\t" + box + "\t<no value>\trunning\tUp"
	t.Setenv("FAKE_NAMES", rows)

	resetCalls(t, log)
	out, err := execRoot(t, "down", "all")
	if got := exitCode(err); got != 2 {
		t.Fatalf("non-interactive down all exit = %d, want 2 (err %v)", got, err)
	}
	if !errors.Is(err, errUsage) {
		t.Errorf("error = %v, want usage classification", err)
	}
	var exitErr exitError
	if errors.As(err, &exitErr) {
		t.Errorf("error = %v, want ordinary usage error not exitError", err)
	}
	if got := strings.Count(strings.ToLower(out), "down all is interactive only"); got != 1 {
		t.Errorf("confirmation diagnostic count = %d, want 1: %q", got, out)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "rm -f") {
		t.Errorf("non-interactive down all removed containers:\n%s", calls)
	}

	resetCalls(t, log)
	_, err = execRoot(t, "down", "all", "--yes")
	if got := exitCode(err); got != 2 {
		t.Fatalf("down all --yes exit = %d, want 2 (err %v)", got, err)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "rm -f") {
		t.Errorf("down all --yes removed containers:\n%s", calls)
	}

	resetCalls(t, log)
	out, err = execRoot(t, "--dry-run", "down", "all")
	if err != nil {
		t.Fatalf("dry-run down all: %v", err)
	}
	if !strings.Contains(out, "podman rm -f") {
		t.Errorf("dry-run output missing removals:\n%s", out)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "rm -f") {
		t.Errorf("dry-run removed containers:\n%s", calls)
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

func TestCLIOptionsNewRunner(t *testing.T) {
	cases := []struct {
		name        string
		args        []string
		wantMode    dryRunMode
		wantVerbose bool
	}{
		{name: "defaults", wantMode: dryRunOff},
		{name: "bare dry run", args: []string{"--dry-run"}, wantMode: dryRunRO},
		{name: "live verbose", args: []string{"--dry-run=live", "--verbose"}, wantMode: dryRunLive, wantVerbose: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var opts cliOptions
			cmd := &cobra.Command{Use: "test"}
			opts.bindFlags(cmd)
			if err := cmd.PersistentFlags().Parse(tc.args); err != nil {
				t.Fatalf("Parse(%v): %v", tc.args, err)
			}
			out := new(bytes.Buffer)
			errOut := new(bytes.Buffer)
			cmd.SetOut(out)
			cmd.SetErr(errOut)

			first := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			second := opts.newRunner(cmd.OutOrStdout(), cmd.ErrOrStderr())
			if first == second {
				t.Error("newRunner reused a runner across invocations")
			}
			for _, r := range []*runner{first, second} {
				if r.dryRun != tc.wantMode || r.verbose != tc.wantVerbose {
					t.Errorf("runner flags = %q, %v; want %q, %v", r.dryRun, r.verbose, tc.wantMode, tc.wantVerbose)
				}
				if r.out != out {
					t.Error("runner did not preserve the command output writer")
				}
				if r.errOut != errOut {
					t.Error("runner did not preserve the command error writer")
				}
			}
		})
	}
}

func TestDryRunFlagRejectsInvalidMode(t *testing.T) {
	for _, value := range []string{"bogus", ""} {
		_, err := execRoot(t, "--dry-run="+value, "ls")
		if !errors.Is(err, errUsage) {
			t.Errorf("--dry-run=%s error = %v, want errUsage", value, err)
		}
		if got := exitCode(err); got != 2 {
			t.Errorf("--dry-run=%s exit code = %d, want 2", value, got)
		}
	}
}
