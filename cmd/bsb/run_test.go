package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"bsb/internal/entrypoint"
	"bsb/internal/meta"
	"bsb/internal/naming"
	"bsb/internal/nix"
	"bsb/internal/spec"
)

type errorResult struct {
	code            int
	alreadyReported bool
	message         string
	diagnostics     string
}

func assertErrorResult(t *testing.T, err error, diagnostics string, want errorResult) {
	t.Helper()
	if got := exitCode(err); got != want.code {
		t.Errorf("exit code = %d, want %d (err %v)", got, want.code, err)
	}
	var exitErr exitError
	if got := errors.As(err, &exitErr); got != want.alreadyReported {
		t.Errorf("errors.As(exitError) = %v, want %v (err %v)", got, want.alreadyReported, err)
	}
	if want.message == "" {
		if err != nil {
			t.Errorf("error = %v, want nil", err)
		}
	} else if err == nil || err.Error() != want.message {
		t.Errorf("error = %v, want %q", err, want.message)
	}
	if diagnostics != want.diagnostics {
		t.Errorf("diagnostics = %q, want %q", diagnostics, want.diagnostics)
	}
}

func TestRunnerDiagnosticsWriter(t *testing.T) {
	var out, errOut bytes.Buffer
	r := &runner{
		verbose: true,
		out:     &out,
		errOut:  &errOut,
		queryFn: func(args ...string) (string, error) {
			return "", nil
		},
	}
	if _, err := r.query("container", "ls"); err != nil {
		t.Fatal(err)
	}
	r.showLoad("stream")
	r.showNix("nix build")
	for _, want := range []string{"podman container ls", "stream | podman load -q", "nix build", "-> exit 0"} {
		if !strings.Contains(errOut.String(), want) {
			t.Errorf("diagnostics missing %q:\n%s", want, errOut.String())
		}
	}
	if out.Len() != 0 {
		t.Errorf("stdout received diagnostics: %q", out.String())
	}
}

func TestRunnerPhaseUsesInjectedDiagnostics(t *testing.T) {
	var errOut bytes.Buffer
	ttyCalls := 0
	r := &runner{
		errOut: &errOut,
		errIsTTY: func() bool {
			ttyCalls++
			return true
		},
	}
	ran := false
	r.phase("working", func() { ran = true })
	if !ran {
		t.Fatal("phase did not run the function")
	}
	if ttyCalls != 1 {
		t.Errorf("TTY check calls = %d, want 1", ttyCalls)
	}
	if !strings.Contains(errOut.String(), "bsb: working...") {
		t.Errorf("progress output = %q, want it on the injected writer", errOut.String())
	}

	// A non-file writer defaults to no progress rather than inheriting the
	// process stderr's terminal status.
	errOut.Reset()
	r.errIsTTY = nil
	r.phase("quiet", func() {})
	if errOut.Len() != 0 {
		t.Errorf("non-file writer received progress output: %q", errOut.String())
	}
}

func TestRunnerOutIsTerminalDefaultsToWriter(t *testing.T) {
	r := &runner{out: &bytes.Buffer{}}
	if r.outIsTerminal() {
		t.Error("non-file output writer reported as a terminal")
	}
	r.outIsTTY = func() bool { return true }
	if !r.outIsTerminal() {
		t.Error("injected output TTY check was ignored")
	}
}

func TestMatchContainerRef(t *testing.T) {
	names := []string{"bsb-vibe-proj-a1b2c3d4", "bsb-vibe-other-e5f6a7b8"}
	cases := []struct {
		name    string
		names   []string
		ref     string
		want    string
		wantErr bool
	}{
		{"full name", names, "bsb-vibe-proj-a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"digest", names, "a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"slug and digest", names, "proj-a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"box slug and digest", names, "vibe-proj-a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"non dash aligned suffix", names, "oj-a1b2c3d4", "", true},
		{"no match", names, "deadbeef", "", true},
		{"empty list", nil, "a1b2c3d4", "", true},
		{"ambiguous digest", []string{"bsb-vibe-a-deadbeef", "bsb-vibe-b-deadbeef"}, "deadbeef", "", true},
		{"cross box ambiguous digest", []string{"bsb-vibe-a-deadbeef", "bsb-opencode-b-deadbeef"}, "deadbeef", "", true},
	}
	for _, tc := range cases {
		got, err := matchContainerRef(tc.names, tc.ref)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: matchContainerRef(%v, %q) = %q, want error", tc.name, tc.names, tc.ref, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: matchContainerRef(%v, %q) = %q, want %q", tc.name, tc.names, tc.ref, got, tc.want)
		}
	}

	// an exact full name wins even when it is also a suffix of another name
	exactNames := []string{"bsb-vibe-proj-a1b2c3d4", "prefix-bsb-vibe-proj-a1b2c3d4"}
	got, err := matchContainerRef(exactNames, exactNames[0])
	if err != nil || got != exactNames[0] {
		t.Errorf("exact match = %q, %v, want %q", got, err, exactNames[0])
	}

	// the ambiguous error lists the candidates so the user can pick one
	_, err = matchContainerRef([]string{"bsb-vibe-a-deadbeef", "bsb-vibe-b-deadbeef"}, "deadbeef")
	if err == nil || !strings.Contains(err.Error(), "ambiguous ref") {
		t.Errorf("ambiguous error = %v, want ref terminology", err)
	}
	if err == nil || !strings.Contains(err.Error(), "bsb-vibe-a-deadbeef") {
		t.Errorf("ambiguous error = %v, want it to list the candidates", err)
	}
}

func TestResolveContainerRef(t *testing.T) {
	const other = "bsb-vibe-other-e5f6a7b8"
	cases := []struct {
		name     string
		ref      string
		raw      string
		queryErr error
		wantName string
		want     errorResult
	}{
		{
			name: "unique suffix", ref: "e5f6a7b8",
			raw: other + "\tvibe\t<no value>\trunning\tUp\n", wantName: other,
		},
		{
			name: "no match",
			raw:  other + "\tvibe\t<no value>\trunning\tUp\n",
			want: errorResult{code: 2, message: "no container matching \"deadbeef\""},
		},
		{
			name: "ambiguous ref",
			raw: "bsb-vibe-a-deadbeef\tvibe\t<no value>\trunning\tUp\n" +
				"bsb-opencode-b-deadbeef\topencode\t<no value>\trunning\tUp\n",
			want: errorResult{code: 2, message: "ambiguous ref \"deadbeef\", matches: " +
				"bsb-vibe-a-deadbeef, bsb-opencode-b-deadbeef"},
		},
		{
			name:     "query failure",
			queryErr: errors.New("storage failure"),
			want:     errorResult{code: 1, message: "list containers: storage failure"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errOut bytes.Buffer
			r := &runner{
				errOut: &errOut,
				queryFn: func(args ...string) (string, error) {
					return tc.raw, tc.queryErr
				},
			}
			ref := tc.ref
			if ref == "" {
				ref = "deadbeef"
			}
			target, err := r.resolveContainerRef(ref)
			assertErrorResult(t, err, errOut.String(), tc.want)
			if target.Name != tc.wantName {
				t.Errorf("resolved name = %q, want %q", target.Name, tc.wantName)
			}
		})
	}
}

func TestRunDown(t *testing.T) {
	const name = "bsb-vibe-a-deadbeef"
	row := name + "\tvibe\t<no value>\trunning\tUp\n"
	cases := []struct {
		name        string
		raw         string
		queryErr    error
		loadErr     error
		runCode     int
		wantRemoval bool
		want        errorResult
	}{
		{name: "success", raw: row, wantRemoval: true},
		{
			name: "no match", raw: "bsb-vibe-other-e5f6a7b8\tvibe\t<no value>\trunning\tUp\n",
			want: errorResult{code: 2, message: "no container matching \"deadbeef\""},
		},
		{
			name: "query failure", queryErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "list containers: storage failure"},
		},
		{
			name: "load failure", raw: row, loadErr: errors.New("missing spec"),
			want: errorResult{code: 1, message: "missing spec"},
		},
		{
			name: "removal failure", raw: row, runCode: 7, wantRemoval: true,
			want: errorResult{code: 7, alreadyReported: true, message: "exit status 7"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			var gotArgs []string
			loadedBox := ""
			r := &runner{
				out:    &out,
				errOut: &errOut,
				queryFn: func(args ...string) (string, error) {
					return tc.raw, tc.queryErr
				},
				loadBoxFn: func(box string) error {
					loadedBox = box
					return tc.loadErr
				},
				runExitFn: func(args ...string) int {
					gotArgs = slices.Clone(args)
					return tc.runCode
				},
			}
			err := runDown(r, "deadbeef")
			assertErrorResult(t, err, errOut.String(), tc.want)
			if tc.wantRemoval {
				if want := []string{"rm", "-f", name}; !slices.Equal(gotArgs, want) {
					t.Errorf("removal args = %q, want %q", gotArgs, want)
				}
				if loadedBox != "vibe" {
					t.Errorf("loaded box = %q, want vibe", loadedBox)
				}
			} else if gotArgs != nil {
				t.Errorf("unexpected removal: %q", gotArgs)
			}
		})
	}
}

func TestPromptDownAll(t *testing.T) {
	cases := []struct {
		name        string
		input       string
		interactive bool
		want        bool
		wantErr     bool
	}{
		{name: "yes", input: "y\n", interactive: true, want: true},
		{name: "yes word", input: "YES\n", interactive: true, want: true},
		{name: "no", input: "n\n", interactive: true, want: false},
		{name: "default no", input: "\n", interactive: true, want: false},
		{name: "eof declines", input: "", interactive: true, want: false},
		{name: "not interactive", input: "", interactive: false, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			got, err := promptDownAll(strings.NewReader(tc.input), &out, 2, tc.interactive)
			if tc.wantErr {
				if !errors.Is(err, errDownAllConfirmation) {
					t.Fatalf("promptDownAll() error = %v, want errDownAllConfirmation", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Errorf("promptDownAll() = %v, want %v", got, tc.want)
			}
			if tc.interactive && !strings.Contains(out.String(), "permanently remove 2 bsb containers? [y/N]") {
				t.Errorf("prompt = %q", out.String())
			}
		})
	}

	var out bytes.Buffer
	approved, err := promptDownAll(strings.NewReader(""), &out, 0, false)
	if err != nil || !approved {
		t.Errorf("zero targets = %v, %v, want true, nil", approved, err)
	}
}

func TestPromptDownAllReadError(t *testing.T) {
	var out bytes.Buffer
	approved, err := promptDownAll(iotest.ErrReader(errors.New("read failed")), &out, 1, true)
	if approved || err == nil || err.Error() != "read failed" {
		t.Fatalf("promptDownAll() = %v, %v, want false, read failed", approved, err)
	}
	if want := "bsb: permanently remove 1 bsb container? [y/N] "; out.String() != want {
		t.Errorf("prompt = %q, want %q", out.String(), want)
	}
}

func TestConfirmDownAllUsesInjectedIO(t *testing.T) {
	cases := []struct {
		name         string
		input        string
		stdinTTY     bool
		errTTY       bool
		wantApproved bool
		wantErr      bool
		wantPrompt   string
	}{
		{
			name: "approved", input: "y\n", stdinTTY: true, errTTY: true, wantApproved: true,
			wantPrompt: "bsb: permanently remove 2 bsb containers? [y/N] ",
		},
		{name: "stdin not interactive", input: "y\n", errTTY: true, wantErr: true},
		{name: "stderr not interactive", input: "y\n", stdinTTY: true, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			r := &runner{
				in:         strings.NewReader(tc.input),
				errOut:     &out,
				stdinIsTTY: func() bool { return tc.stdinTTY },
				errIsTTY:   func() bool { return tc.errTTY },
			}
			approved, err := r.confirmDownAll(2)
			if tc.wantErr {
				if !errors.Is(err, errDownAllConfirmation) {
					t.Fatalf("confirmDownAll() error = %v, want errDownAllConfirmation", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if approved != tc.wantApproved {
				t.Errorf("confirmDownAll() approved = %v, want %v", approved, tc.wantApproved)
			}
			if out.String() != tc.wantPrompt {
				t.Errorf("prompt = %q, want %q", out.String(), tc.wantPrompt)
			}
		})
	}
}

func TestRunDownAll(t *testing.T) {
	const names = "bsb-vibe-a-1\nbsb-vibe-b-2"
	cases := []struct {
		name          string
		raw           string
		queryErr      error
		dryRun        dryRunMode
		confirmResult bool
		confirmErr    error
		loadErr       error
		runCode       int
		wantConfirm   int
		wantLoads     int
		wantRemovals  int
		want          errorResult
	}{
		{name: "no targets"},
		{
			name: "non interactive forbidden", raw: names, confirmErr: errDownAllConfirmation,
			wantConfirm: 1,
			want:        errorResult{code: 2, message: errDownAllConfirmation.Error()},
		},
		{
			name: "declined", raw: names, wantConfirm: 1,
			want: errorResult{diagnostics: "bsb: aborted\n"},
		},
		{name: "approved", raw: names, confirmResult: true, wantConfirm: 1, wantLoads: 2, wantRemovals: 2},
		{name: "dry run bypasses prompt", raw: names, dryRun: dryRunRO, wantLoads: 2},
		{
			name: "query failure", raw: names, queryErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "list all containers: storage failure"},
		},
		{
			name: "confirmation read failure", raw: names, confirmErr: errors.New("read failed"),
			wantConfirm: 1,
			want:        errorResult{code: 1, message: "confirmation failed: read failed"},
		},
		{
			name: "load failure stops", raw: names, confirmResult: true, loadErr: errors.New("missing spec"),
			wantConfirm: 1, wantLoads: 1,
			want: errorResult{code: 1, message: "missing spec"},
		},
		{
			name: "removal failure stops", raw: names, confirmResult: true, runCode: 7,
			wantConfirm: 1, wantLoads: 1, wantRemovals: 1,
			want: errorResult{code: 7, alreadyReported: true, message: "exit status 7"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			confirmCalls := 0
			loadCalls := 0
			var removals [][]string
			r := &runner{
				dryRun: tc.dryRun,
				out:    &out,
				errOut: &errOut,
				queryFn: func(args ...string) (string, error) {
					if !slices.Contains(args, "label=app=bsb") || !slices.Contains(args, psLsFormat) {
						t.Errorf("bulk listing lost ownership or box fields: %v", args)
					}
					var rows strings.Builder
					for _, name := range strings.Fields(tc.raw) {
						fmt.Fprintf(&rows, "%s\tvibe\t<no value>\trunning\tUp\n", name)
					}
					return rows.String(), tc.queryErr
				},
				confirmDownAllFn: func(count int) (bool, error) {
					confirmCalls++
					if count != 2 {
						t.Errorf("confirmation count = %d, want 2", count)
					}
					return tc.confirmResult, tc.confirmErr
				},
				loadBoxFn: func(box string) error {
					loadCalls++
					if box != "vibe" {
						t.Errorf("loaded box = %q, want vibe", box)
					}
					return tc.loadErr
				},
				runExitFn: func(args ...string) int {
					if loadCalls != len(removals)+1 {
						t.Errorf("removal ran before its box was loaded: loads=%d removals=%d", loadCalls, len(removals))
					}
					removals = append(removals, slices.Clone(args))
					return tc.runCode
				},
			}
			err := runDownAll(r, prog)
			assertErrorResult(t, err, errOut.String(), tc.want)
			if confirmCalls != tc.wantConfirm {
				t.Errorf("confirmation calls = %d, want %d", confirmCalls, tc.wantConfirm)
			}
			if loadCalls != tc.wantLoads {
				t.Errorf("box loads = %d, want %d", loadCalls, tc.wantLoads)
			}
			if len(removals) != tc.wantRemovals {
				t.Fatalf("removals = %v, want %d", removals, tc.wantRemovals)
			}
			if len(removals) > 0 && !slices.Equal(removals[0], []string{"rm", "-f", "bsb-vibe-a-1"}) {
				t.Errorf("first removal = %q", removals[0])
			}
			if tc.dryRun.enabled() && !strings.Contains(out.String(), "podman rm -f") {
				t.Errorf("dry-run output = %q", out.String())
			}
		})
	}
}

func TestRunEnterErrors(t *testing.T) {
	const name = "bsb-vibe-proj-1de05146"
	row := name + "\tvibe\t<no value>\trunning\tUp\n"
	_, decodeErr := meta.Decode("not-json")
	if decodeErr == nil {
		t.Fatal("malformed meta unexpectedly decoded")
	}
	cases := []struct {
		name       string
		listErr    error
		running    string
		inspectErr error
		loadErr    error
		metaRaw    string
		metaErr    error
		want       errorResult
	}{
		{
			name: "list failure", listErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "list containers: storage failure"},
		},
		{
			name: "not running", running: "false",
			want: errorResult{code: 1, message: "container " + name + " is not running"},
		},
		{
			name: "inspect failure", running: "true", inspectErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "cannot inspect container " + name + ": storage failure"},
		},
		{
			name: "load box failure", running: "true", loadErr: errors.New("missing spec"),
			want: errorResult{code: 1, message: "missing spec"},
		},
		{
			name: "meta query failure", running: "true", metaErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "inspect metadata of container " + name + ": storage failure"},
		},
		{
			name: "malformed meta", running: "true", metaRaw: "not-json",
			want: errorResult{code: 1, message: fmt.Sprintf(
				"container %s has no usable meta label (%v); recreate it with: %s up vibe <project> [extra-dir...]",
				name, decodeErr, prog,
			)},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errOut bytes.Buffer
			r := &runner{
				errOut: &errOut,
				queryFn: func(args ...string) (string, error) {
					if len(args) > 1 && args[0] == "container" && args[1] == "ls" {
						return row, tc.listErr
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
						if strings.Contains(strings.Join(args, " "), "bsb.meta") {
							return tc.metaRaw, tc.metaErr
						}
						return tc.running, tc.inspectErr
					}
					t.Fatalf("unexpected query: %v", args)
					return "", nil
				},
				loadBoxFn: func(string) error { return tc.loadErr },
			}
			err := runEnter(r, prog, "1de05146")
			assertErrorResult(t, err, errOut.String(), tc.want)
		})
	}
}

func TestRunEnterUsesInjectedOutputTTY(t *testing.T) {
	const name = "bsb-vibe-proj-1de05146"
	metaJSON, err := meta.Encode(meta.Meta{Version: meta.Version, Project: "/home/u/proj"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		outTTY  bool
		wantTTY bool
	}{
		{name: "terminal", outTTY: true, wantTTY: true},
		{name: "pipe", outTTY: false, wantTTY: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotArgs []string
			var errOut bytes.Buffer
			r := &runner{
				out:    &bytes.Buffer{},
				errOut: &errOut,
				queryFn: func(args ...string) (string, error) {
					if len(args) > 1 && args[0] == "container" && args[1] == "ls" {
						return name + "\tvibe\t<no value>\trunning\tUp\n", nil
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
						if strings.Contains(strings.Join(args, " "), "bsb.meta") {
							return metaJSON, nil
						}
						return "true", nil
					}
					t.Fatalf("unexpected query: %v", args)
					return "", nil
				},
				loadBoxFn: func(string) error { return nil },
				outIsTTY:  func() bool { return tc.outTTY },
				runExitFn: func(args ...string) int {
					gotArgs = slices.Clone(args)
					return 0
				},
			}
			err := runEnter(r, prog, "1de05146")
			assertErrorResult(t, err, errOut.String(), errorResult{})
			if got := slices.Contains(gotArgs, "-t"); got != tc.wantTTY {
				t.Errorf("enter args contain -t = %v, want %v: %q", got, tc.wantTTY, gotArgs)
			}
		})
	}
}

func TestRunEnterShellSelection(t *testing.T) {
	const name = "bsb-vibe-proj-1de05146"
	cases := []struct {
		name     string
		recorded string
		want     string
	}{
		{name: "recorded shell", recorded: "fish", want: "fish"},
		{name: "absolute shell path", recorded: "/nix/store/abc-zsh/bin/zsh", want: "/nix/store/abc-zsh/bin/zsh"},
		{name: "legacy metadata uses bash", want: entrypoint.DefaultShell},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metaJSON, err := meta.Encode(meta.Meta{
				Version: meta.Version,
				Project: "/home/u/proj",
				Shell:   tc.recorded,
			})
			if err != nil {
				t.Fatal(err)
			}
			var gotArgs []string
			r := &runner{
				out:    &bytes.Buffer{},
				errOut: &bytes.Buffer{},
				queryFn: func(args ...string) (string, error) {
					if len(args) > 1 && args[0] == "container" && args[1] == "ls" {
						return name + "\tvibe\t<no value>\trunning\tUp\n", nil
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
						if strings.Contains(strings.Join(args, " "), "bsb.meta") {
							return metaJSON, nil
						}
						return "true", nil
					}
					t.Fatalf("unexpected query: %v", args)
					return "", nil
				},
				loadBoxFn: func(string) error { return nil },
				runExitFn: func(args ...string) int {
					gotArgs = slices.Clone(args)
					return 0
				},
			}
			if err := runEnter(r, prog, "1de05146"); err != nil {
				t.Fatal(err)
			}
			if len(gotArgs) < 2 || gotArgs[len(gotArgs)-2] != "--" || gotArgs[len(gotArgs)-1] != tc.want {
				t.Errorf("enter args = %q, want trailing -- %q", gotArgs, tc.want)
			}
		})
	}
}

func TestRunExec(t *testing.T) {
	const name = "bsb-vibe-proj-1de05146"
	command := []string{"sh", "-c", "echo hi; exit 3"}
	defaultArgs := []string{"exec", name, "sh", "-c", "echo hi; exit 3"}
	cases := []struct {
		name        string
		listErr     error
		running     string
		inspectErr  error
		interactive bool
		tty         bool
		dryRun      dryRunMode
		loadErr     error
		runCode     int
		wantArgs    []string
		wantOut     bool
		want        errorResult
	}{
		{name: "running command", running: "true", wantArgs: defaultArgs},
		{name: "interactive tty", running: "true", interactive: true, tty: true, wantArgs: []string{"exec", "-i", "-t", name, "sh", "-c", "echo hi; exit 3"}},
		{
			name: "command exit code", running: "true", runCode: 7, wantArgs: defaultArgs,
			want: errorResult{code: 7, alreadyReported: true, message: "exit status 7"},
		},
		{
			name: "list failure", listErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "list containers: storage failure"},
		},
		{
			name: "not running", running: "false",
			want: errorResult{code: 1, message: "container " + name + " is not running"},
		},
		{
			name: "inspect failure", inspectErr: errors.New("storage failure"),
			want: errorResult{code: 1, message: "cannot inspect container " + name + ": storage failure"},
		},
		{
			name: "load box failure", running: "true", loadErr: errors.New("missing spec"),
			want: errorResult{code: 1, message: "missing spec"},
		},
		{name: "dry run", running: "true", dryRun: dryRunLive, wantOut: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			var gotArgs []string
			loadedBox := ""
			r := &runner{
				dryRun: tc.dryRun,
				out:    &out,
				errOut: &errOut,
				queryFn: func(args ...string) (string, error) {
					if len(args) > 1 && args[0] == "container" && args[1] == "ls" {
						if !slices.Contains(args, "label=app=bsb") {
							t.Errorf("global resolution lost ownership filter: %v", args)
						}
						return name + "\tvibe\t<no value>\trunning\tUp 2 hours", tc.listErr
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
						return tc.running, tc.inspectErr
					}
					t.Fatalf("unexpected query: %v", args)
					return "", nil
				},
				loadBoxFn: func(box string) error {
					loadedBox = box
					return tc.loadErr
				},
				runExitFn: func(args ...string) int {
					if loadedBox != "vibe" {
						t.Errorf("exec ran before resolved box was loaded: %q", loadedBox)
					}
					gotArgs = slices.Clone(args)
					return tc.runCode
				},
			}
			err := runExec(r, "1de05146", command, tc.interactive, tc.tty)
			assertErrorResult(t, err, errOut.String(), tc.want)
			if tc.wantArgs != nil {
				if !slices.Equal(gotArgs, tc.wantArgs) {
					t.Errorf("exec args = %q, want %q", gotArgs, tc.wantArgs)
				}
			} else if gotArgs != nil {
				t.Errorf("unexpected exec call: %q", gotArgs)
			}
			if tc.wantOut && (!strings.Contains(out.String(), name) || !strings.Contains(out.String(), "echo hi; exit 3")) {
				t.Errorf("dry-run output = %q", out.String())
			}
		})
	}
}

func TestParseUpDir(t *testing.T) {
	cases := []struct {
		name        string
		arg         string
		defaultMode string
		wantPath    string
		wantMode    string
	}{
		{name: "primary default", arg: "/project", defaultMode: "rw", wantPath: "/project", wantMode: "rw"},
		{name: "extra default", arg: "/reference", defaultMode: "ro", wantPath: "/reference", wantMode: "ro"},
		{name: "explicit ro", arg: "/project:ro", defaultMode: "rw", wantPath: "/project", wantMode: "ro"},
		{name: "explicit rw", arg: "/reference:rw", defaultMode: "ro", wantPath: "/reference", wantMode: "rw"},
		{
			name: "other colon is literal", arg: "/tmp/reference:old", defaultMode: "ro",
			wantPath: "/tmp/reference:old", wantMode: "ro",
		},
		{
			name: "unknown suffix is literal", arg: "/tmp/reference:rx", defaultMode: "ro",
			wantPath: "/tmp/reference:rx", wantMode: "ro",
		},
		{
			name: "only trailing suffix", arg: "/tmp/reference:ro:rw", defaultMode: "ro",
			wantPath: "/tmp/reference:ro", wantMode: "rw",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path, mode := parseUpDir(tc.arg, tc.defaultMode)
			if path != tc.wantPath || mode != tc.wantMode {
				t.Errorf("parseUpDir(%q, %q) = %q, %q; want %q, %q", tc.arg, tc.defaultMode, path, mode, tc.wantPath, tc.wantMode)
			}
		})
	}
}

func TestResolveUpDirs(t *testing.T) {
	primary := naming.Realpath(t.TempDir())
	extra := naming.Realpath(t.TempDir())
	expectedName, _, _, err := naming.Resolve("vibe", []string{primary, extra})
	if err != nil {
		t.Fatal(err)
	}
	wantProjects := naming.SortUnique([]string{primary, extra})
	cases := []struct {
		name      string
		args      []string
		wantModes map[string]string
	}{
		{
			name:      "defaults",
			args:      []string{primary, extra},
			wantModes: map[string]string{primary: "rw", extra: "ro"},
		},
		{
			name:      "explicit overrides",
			args:      []string{primary + ":ro", extra + ":rw"},
			wantModes: map[string]string{primary: "ro", extra: "rw"},
		},
		{
			name:      "duplicate keeps first mode",
			args:      []string{primary, extra, extra + ":rw"},
			wantModes: map[string]string{primary: "rw", extra: "ro"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolved, err := resolveUpDirs("vibe", tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if resolved.name != expectedName {
				t.Errorf("name = %q, want suffix-independent name %q", resolved.name, expectedName)
			}
			if resolved.project != primary {
				t.Errorf("project = %q, want %q", resolved.project, primary)
			}
			if !slices.Equal(resolved.projects, wantProjects) {
				t.Errorf("projects = %q, want %q", resolved.projects, wantProjects)
			}
			if want := []string{primary, extra}; !slices.Equal(resolved.ordered, want) {
				t.Errorf("ordered = %q, want %q", resolved.ordered, want)
			}
			gotModes := make(map[string]string, len(resolved.mounts))
			for _, mount := range resolved.mounts {
				gotModes[mount.Src] = mount.Mode
			}
			if !reflect.DeepEqual(gotModes, tc.wantModes) {
				t.Errorf("mount modes = %v, want %v", gotModes, tc.wantModes)
			}
		})
	}
}

func TestRunUpDirModes(t *testing.T) {
	primary := naming.Realpath(t.TempDir())
	extra := naming.Realpath(t.TempDir())
	expectedName, _, _, err := naming.Resolve("vibe", []string{primary, extra})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name      string
		args      []string
		wantModes map[string]string
	}{
		{
			name: "defaults", args: []string{primary, extra},
			wantModes: map[string]string{primary: "rw", extra: "ro"},
		},
		{
			name: "overrides", args: []string{primary + ":ro", extra + ":rw"},
			wantModes: map[string]string{primary: "ro", extra: "rw"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			var configuration upConfiguration
			missing := exec.Command("sh", "-c", "exit 1").Run()
			r := &runner{
				dryRun: dryRunLive,
				out:    &out,
				errOut: &errOut,
				revisionFn: func(c upConfiguration) (string, error) {
					configuration = c
					return "test-revision", nil
				},
				queryFn: func(args ...string) (string, error) {
					if len(args) > 0 && args[0] == "image" {
						return "image", nil
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
						return "", missing
					}
					t.Fatalf("unexpected podman query: %v", args)
					return "", nil
				},
			}
			err := runUp(
				r,
				prog,
				"vibe",
				spec.Spec{Image: "localhost/test:latest"},
				tc.args,
				nil,
				nil,
				nil,
				false,
			)
			assertErrorResult(t, err, errOut.String(), errorResult{})
			gotModes := make(map[string]string, len(configuration.Meta.Mounts))
			for _, mount := range configuration.Meta.Mounts {
				gotModes[mount.Src] = mount.Mode
				mountArg := mount.Src + ":" + mount.Src + ":" + mount.Mode
				if !slices.Contains(configuration.Mounts, mountArg) || !strings.Contains(out.String(), mountArg) {
					t.Errorf("mount %q missing from configuration or output", mountArg)
				}
			}
			if !reflect.DeepEqual(gotModes, tc.wantModes) {
				t.Errorf("meta mount modes = %v, want %v", gotModes, tc.wantModes)
			}
			if want := []string{primary, extra}; !slices.Equal(configuration.Dirs, want) {
				t.Errorf("revision dirs = %q, want %q", configuration.Dirs, want)
			}
			if !strings.Contains(out.String(), "--name "+expectedName) {
				t.Errorf("output has wrong container name:\n%s", out.String())
			}
		})
	}
}

func TestRunUpContainerState(t *testing.T) {
	project := t.TempDir()
	name, _, _, err := naming.Resolve("vibe", []string{project})
	if err != nil {
		t.Fatal(err)
	}
	missing := exec.Command("sh", "-c", "exit 1").Run()
	storageFailure := exec.Command("sh", "-c", "exit 125").Run()
	driftHint := "; rerun the same up command with --recreate to replace it"

	cases := []struct {
		name            string
		existsErr       error
		running         string
		inspectErr      error
		metaErr         error
		imageErr        error
		loadCode        int
		metaRevision    string
		metaRaw         string
		recreate        bool
		dryRun          dryRunMode
		wantMetaQuery   bool
		want            []string
		dontWant        []string
		wantErr         errorResult
		wantDecodeError bool
	}{
		{
			name:      "missing creates without remove",
			existsErr: missing,
			want:      []string{"podman run "},
			dontWant:  []string{"prune", "podman rm "},
		},
		{
			name:          "stopped same revision replaces exact container",
			running:       "false",
			metaRevision:  "test-revision",
			wantMetaQuery: true,
			want:          []string{"podman rm -f " + name, "podman run "},
			dontWant:      []string{"prune"},
		},
		{
			name:          "running same revision reuses container",
			running:       "true",
			metaRevision:  "test-revision",
			wantMetaQuery: true,
			dontWant:      []string{"prune", "podman rm ", "podman run "},
		},
		{
			name:          "running drift aborts",
			running:       "true",
			metaRevision:  "other-revision",
			wantMetaQuery: true,
			dontWant:      []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				code: 1, message: "container " + name + " has a different configuration" + driftHint,
			},
		},
		{
			name:          "stopped drift aborts",
			running:       "false",
			metaRevision:  "other-revision",
			wantMetaQuery: true,
			dontWant:      []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				code: 1, message: "container " + name + " has a different configuration" + driftHint,
			},
		},
		{
			name:          "missing revision aborts",
			running:       "true",
			wantMetaQuery: true,
			dontWant:      []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				code: 1, message: "container " + name + " has no configuration revision" + driftHint,
			},
		},
		{
			name:            "malformed revision aborts",
			running:         "true",
			metaRaw:         "not-json",
			wantMetaQuery:   true,
			dontWant:        []string{"podman rm ", "podman run "},
			wantErr:         errorResult{code: 1},
			wantDecodeError: true,
		},
		{
			name:         "force recreate replaces running container",
			running:      "true",
			metaRevision: "other-revision",
			recreate:     true,
			want:         []string{"podman rm -f " + name, "podman run "},
			dontWant:     []string{"prune"},
		},
		{
			name:      "force recreate missing only creates",
			existsErr: missing,
			recreate:  true,
			want:      []string{"podman run "},
			dontWant:  []string{"podman rm "},
		},
		{
			name:          "load failure preserves old container",
			running:       "false",
			metaRevision:  "test-revision",
			imageErr:      errors.New("missing image"),
			loadCode:      7,
			wantMetaQuery: true,
			dontWant:      []string{"podman rm ", "podman run "},
			wantErr:       errorResult{code: 7, alreadyReported: true, message: "exit status 7"},
		},
		{
			name:      "exists operational error aborts",
			existsErr: storageFailure,
			dontWant:  []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				code: 1, message: "cannot check container " + name + ": exit status 125",
			},
		},
		{
			name:       "running inspect operational error aborts",
			inspectErr: storageFailure,
			dontWant:   []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				code: 1, message: "cannot inspect container " + name + ": exit status 125",
			},
		},
		{
			name:          "meta inspect operational error aborts",
			running:       "true",
			metaErr:       storageFailure,
			wantMetaQuery: true,
			dontWant:      []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				code: 1, message: "cannot inspect configuration of " + name + ": exit status 125",
			},
		},
		{
			name:     "read-only running skips revision comparison",
			running:  "true",
			dryRun:   dryRunRO,
			dontWant: []string{"podman rm ", "podman run "},
			wantErr: errorResult{
				diagnostics: "bsb: warning: read-only dry-run cannot compare configuration revision of " + name + "\n",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			metaQueries := 0
			mode := tc.dryRun
			if mode == dryRunOff {
				mode = dryRunLive
			}
			r := &runner{
				dryRun: mode,
				out:    &out,
				errOut: &errOut,
				revisionFn: func(upConfiguration) (string, error) {
					if mode.readOnly() {
						t.Error("read-only dry-run called revisionFn")
					}
					return "test-revision", nil
				},
				loadImageFn: func(string) int {
					return tc.loadCode
				},
				queryFn: func(args ...string) (string, error) {
					if len(args) > 0 && args[0] == "image" {
						if tc.imageErr != nil {
							return "", tc.imageErr
						}
						return "image", nil
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
						return "", tc.existsErr
					}
					if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
						if strings.Contains(strings.Join(args, " "), "bsb.meta") {
							metaQueries++
							if tc.metaErr != nil {
								return "", tc.metaErr
							}
							if tc.metaRaw != "" {
								return tc.metaRaw, nil
							}
							encoded, err := meta.Encode(meta.Meta{Version: meta.Version, Project: project, Revision: tc.metaRevision})
							if err != nil {
								t.Fatal(err)
							}
							return encoded, nil
						}
						return tc.running, tc.inspectErr
					}
					t.Fatalf("unexpected podman query: %v", args)
					return "", nil
				},
			}

			wantErr := tc.wantErr
			if tc.wantDecodeError {
				_, decodeErr := meta.Decode(tc.metaRaw)
				if decodeErr == nil {
					t.Fatal("malformed meta unexpectedly decoded")
				}
				wantErr.message = fmt.Sprintf("cannot compare configuration of %s: %v%s", name, decodeErr, driftHint)
			}
			err := runUp(
				r,
				prog,
				"vibe",
				spec.Spec{Image: "localhost/test:latest"},
				[]string{project},
				nil,
				nil,
				nil,
				tc.recreate,
			)
			assertErrorResult(t, err, errOut.String(), wantErr)
			wantMetaQueries := 0
			if tc.wantMetaQuery {
				wantMetaQueries = 1
			}
			if metaQueries != wantMetaQueries {
				t.Errorf("meta queries = %d, want %d", metaQueries, wantMetaQueries)
			}
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("output missing %q:\n%s", want, out.String())
				}
			}
			for _, unwanted := range tc.dontWant {
				if strings.Contains(out.String(), unwanted) {
					t.Errorf("output contains %q:\n%s", unwanted, out.String())
				}
			}
		})
	}
}

func TestRunUpUsageErrors(t *testing.T) {
	project := t.TempDir()
	missing := filepath.Join(project, "missing")
	unsafeDir := t.TempDir()
	outside := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	realHome := naming.Realpath(home)

	cases := []struct {
		name        string
		dirs        []string
		unsafeBinds []string
		devShells   []string
		want        errorResult
	}{
		{
			name: "missing unsafe bind", dirs: []string{project}, unsafeBinds: []string{missing},
			want: errorResult{message: fmt.Sprintf("usage error: cannot resolve --unsafe-bind dir %q", missing)},
		},
		{
			name: "missing project", dirs: []string{missing},
			want: errorResult{message: fmt.Sprintf("usage error: cannot resolve dir %q", missing)},
		},
		{
			name: "blocked project", dirs: []string{home},
			want: errorResult{message: "usage error: refusing to mount " + realHome +
				" as a project dir; pass it via --unsafe-bind to allow it"},
		},
		{
			name: "missing devshell", dirs: []string{project}, devShells: []string{missing},
			want: errorResult{message: fmt.Sprintf("usage error: cannot resolve --devshell dir %q", missing)},
		},
		{
			name: "devshell outside start set", dirs: []string{project}, devShells: []string{outside},
			want: errorResult{message: fmt.Sprintf("usage error: --devshell dir %q is not one of the up dirs", outside)},
		},
		{
			name: "unsafe warning precedes usage error", dirs: []string{missing}, unsafeBinds: []string{unsafeDir},
			want: errorResult{
				message:     fmt.Sprintf("usage error: cannot resolve dir %q", missing),
				diagnostics: "bsb: warning: --unsafe-bind mounts " + unsafeDir + " read-write into the sandbox\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errOut bytes.Buffer
			r := &runner{out: &bytes.Buffer{}, errOut: &errOut}
			err := runUp(r, prog, "vibe", spec.Spec{}, tc.dirs, tc.unsafeBinds, nil, tc.devShells, false)
			want := tc.want
			want.code = 2
			assertErrorResult(t, err, errOut.String(), want)
		})
	}
}

func TestRunUpSilentReplaceFailure(t *testing.T) {
	project := t.TempDir()
	name, _, _, err := naming.Resolve("vibe", []string{project})
	if err != nil {
		t.Fatal(err)
	}
	metaJSON, err := meta.Encode(meta.Meta{Version: meta.Version, Project: project, Revision: "test-revision"})
	if err != nil {
		t.Fatal(err)
	}
	var gotArgs []string
	var errOut bytes.Buffer
	r := &runner{
		out:    &bytes.Buffer{},
		errOut: &errOut,
		revisionFn: func(upConfiguration) (string, error) {
			return "test-revision", nil
		},
		queryFn: func(args ...string) (string, error) {
			if len(args) > 0 && args[0] == "image" {
				return "image", nil
			}
			if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
				return "", nil
			}
			if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
				if strings.Contains(strings.Join(args, " "), "bsb.meta") {
					return metaJSON, nil
				}
				return "false", nil
			}
			t.Fatalf("unexpected podman query: %v", args)
			return "", nil
		},
		silentFn: func(args ...string) int {
			gotArgs = slices.Clone(args)
			return 7
		},
		runExitFn: func(args ...string) int {
			t.Fatalf("podman run ran after failed removal: %v", args)
			return 0
		},
	}
	err = runUp(r, prog, "vibe", spec.Spec{Image: "localhost/test:latest"}, []string{project}, nil, nil, nil, false)
	assertErrorResult(t, err, errOut.String(), errorResult{
		code: 7, alreadyReported: true, message: "exit status 7",
		diagnostics: "bsb: remove " + name + ": exit 7\n",
	})
	if want := []string{"rm", "-f", name}; !slices.Equal(gotArgs, want) {
		t.Errorf("removal args = %q, want %q", gotArgs, want)
	}
}

func TestRunUpLiveDryRunMissingMount(t *testing.T) {
	project := t.TempDir()
	missingDir := filepath.Join(project, "new-mount")
	missing := exec.Command("sh", "-c", "exit 1").Run()
	var out, errOut bytes.Buffer
	r := &runner{
		dryRun: dryRunLive,
		out:    &out,
		errOut: &errOut,
		queryFn: func(args ...string) (string, error) {
			if len(args) > 0 && args[0] == "image" {
				return "image", nil
			}
			if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
				return "", missing
			}
			t.Fatalf("unexpected podman query: %v", args)
			return "", nil
		},
	}
	s := spec.Spec{Image: "localhost/test:latest", MountsRW: []string{missingDir}}
	err := runUp(r, prog, "vibe", s, []string{project}, nil, nil, nil, false)
	if err != nil {
		t.Fatalf("runUp() error = %v; output:\n%s", err, out.String())
	}
	assertErrorResult(t, err, errOut.String(), errorResult{})
	want := filepath.Join(naming.Realpath(project), "new-mount") + ":" + missingDir + ":rw"
	if !strings.Contains(out.String(), want) {
		t.Errorf("output missing canonical mount %q:\n%s", want, out.String())
	}
	if strings.Contains(out.String(), "-v :") {
		t.Errorf("output contains an empty mount source:\n%s", out.String())
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Errorf("live dry-run created the mount dir: %v", err)
	}
}

func runUpForRevisionTest(t *testing.T, s spec.Spec, project string, unsafeBinds []string) (upConfiguration, string) {
	t.Helper()
	missing := exec.Command("sh", "-c", "exit 1").Run()
	var out, errOut bytes.Buffer
	var configuration upConfiguration
	r := &runner{
		dryRun: dryRunLive,
		out:    &out,
		errOut: &errOut,
		revisionFn: func(c upConfiguration) (string, error) {
			configuration = c
			return meta.Revision(c)
		},
		queryFn: func(args ...string) (string, error) {
			if len(args) > 0 && args[0] == "image" {
				return "image", nil
			}
			if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
				return "", missing
			}
			t.Fatalf("unexpected podman query: %v", args)
			return "", nil
		},
	}
	if err := runUp(r, prog, "vibe", s, []string{project}, unsafeBinds, nil, nil, false); err != nil {
		t.Fatalf("runUp() error = %v; diagnostics:\n%s", err, errOut.String())
	}
	return configuration, out.String()
}

func TestRunUpRecordsShell(t *testing.T) {
	project := t.TempDir()
	configuration, out := runUpForRevisionTest(t, spec.Spec{
		Image: "localhost/test:latest",
		Shell: "fish",
	}, project, nil)
	if configuration.Meta.Shell != "fish" {
		t.Errorf("metadata shell = %q, want fish", configuration.Meta.Shell)
	}
	if !strings.Contains(out, `"shell":"fish"`) {
		t.Errorf("up output does not contain the shell metadata:\n%s", out)
	}

	legacy, legacyOut := runUpForRevisionTest(t, spec.Spec{Image: "localhost/test:latest"}, project, nil)
	if legacy.Meta.Shell != "" {
		t.Errorf("legacy metadata shell = %q, want empty", legacy.Meta.Shell)
	}
	if strings.Contains(legacyOut, `"shell":`) {
		t.Errorf("legacy up output unexpectedly contains shell metadata:\n%s", legacyOut)
	}

	other, _ := runUpForRevisionTest(t, spec.Spec{
		Image: "localhost/test:latest",
		Shell: "bash",
	}, project, nil)
	firstRevision, err := meta.Revision(configuration)
	if err != nil {
		t.Fatal(err)
	}
	secondRevision, err := meta.Revision(other)
	if err != nil {
		t.Fatal(err)
	}
	if firstRevision == secondRevision {
		t.Error("changing the shell did not change the configuration revision")
	}
}

func TestRunUpRevisionIgnoresSymlinkTarget(t *testing.T) {
	cases := []struct {
		name string
		kind string
	}{
		{name: "spec mount", kind: "spec"},
		{name: "unsafe bind", kind: "unsafe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			project := filepath.Join(root, "project")
			firstTarget := filepath.Join(root, "generation-a")
			secondTarget := filepath.Join(root, "generation-b")
			for _, dir := range []string{project, firstTarget, secondTarget} {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			link := filepath.Join(root, "current")
			if err := os.Symlink(firstTarget, link); err != nil {
				t.Fatal(err)
			}

			s := spec.Spec{Image: "localhost/test:latest"}
			var unsafeBinds []string
			var mode, logicalMount string
			var realizedMount func(string) string
			switch tc.kind {
			case "spec":
				s.MountsRO = []string{link + ":/etc/static/nix"}
				logicalMount = link + ":/etc/static/nix:ro"
				realizedMount = func(target string) string {
					return naming.Realpath(target) + ":/etc/static/nix:ro"
				}
			case "unsafe":
				unsafeBinds = []string{link}
				mode = "rw"
				logicalMount = link + ":" + link + ":rw"
				realizedMount = func(target string) string {
					return naming.Realpath(target) + ":" + link + ":rw"
				}
			}

			firstConfig, firstOut := runUpForRevisionTest(t, s, project, unsafeBinds)
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(secondTarget, link); err != nil {
				t.Fatal(err)
			}
			secondConfig, secondOut := runUpForRevisionTest(t, s, project, unsafeBinds)

			firstRevision, err := meta.Revision(firstConfig)
			if err != nil {
				t.Fatal(err)
			}
			secondRevision, err := meta.Revision(secondConfig)
			if err != nil {
				t.Fatal(err)
			}
			if firstRevision != secondRevision {
				t.Errorf("revision changed with symlink target: %s != %s", firstRevision, secondRevision)
			}
			for _, configuration := range []upConfiguration{firstConfig, secondConfig} {
				if !slices.Contains(configuration.Mounts, logicalMount) {
					t.Errorf("revision mounts = %q, want logical mount %q", configuration.Mounts, logicalMount)
				}
				if tc.kind != "spec" {
					wantMeta := meta.Mount{Src: link, Mode: mode}
					if !slices.Contains(configuration.Meta.Mounts, wantMeta) {
						t.Errorf("revision metadata mounts = %q, want %q", configuration.Meta.Mounts, wantMeta)
					}
				}
			}
			if want := realizedMount(firstTarget); !strings.Contains(firstOut, want) {
				t.Errorf("first output missing realized mount %q:\n%s", want, firstOut)
			}
			if want := realizedMount(secondTarget); !strings.Contains(secondOut, want) {
				t.Errorf("second output missing realized mount %q:\n%s", want, secondOut)
			}

			if tc.kind == "spec" {
				s.MountsRO = []string{link + ":/etc/other-nix"}
				editedConfig, _ := runUpForRevisionTest(t, s, project, nil)
				editedRevision, err := meta.Revision(editedConfig)
				if err != nil {
					t.Fatal(err)
				}
				if editedRevision == secondRevision {
					t.Error("genuine spec mount edit did not change the revision")
				}
			}
		})
	}
}

func TestRunUpRevisionSurvivesMountCreation(t *testing.T) {
	project := t.TempDir()
	missingDir := filepath.Join(project, "new-mount")
	s := spec.Spec{
		Image:       "localhost/test:latest",
		MountsRW:    []string{missingDir},
		EnvPass:     []string{"PATH", "TERM"},
		EnvPrefixes: []string{"BSB_*"},
	}
	missing := exec.Command("sh", "-c", "exit 1").Run()
	t.Setenv("PATH", "/first/path")
	t.Setenv("TERM", "first-term")
	t.Setenv("BSB_TEST_VALUE", "first")
	var storedMeta string

	newTestRunner := func(exists bool) *runner {
		return &runner{
			out: &bytes.Buffer{},
			queryFn: func(args ...string) (string, error) {
				if len(args) > 0 && args[0] == "image" {
					return "image", nil
				}
				if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
					if exists {
						return "", nil
					}
					return "", missing
				}
				if len(args) > 1 && args[0] == "container" && args[1] == "inspect" {
					if strings.Contains(strings.Join(args, " "), "bsb.meta") {
						return storedMeta, nil
					}
					return "true", nil
				}
				t.Fatalf("unexpected podman query: %v", args)
				return "", nil
			},
			runExitFn: func(args ...string) int {
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "--label" && strings.HasPrefix(args[i+1], meta.Label+"=") {
						storedMeta = strings.TrimPrefix(args[i+1], meta.Label+"=")
					}
				}
				return 0
			},
		}
	}

	first := newTestRunner(false)
	if err := runUp(first, prog, "vibe", s, []string{project}, nil, nil, nil, false); err != nil {
		t.Fatalf("first up error = %v", err)
	}
	if storedMeta == "" {
		t.Fatal("first up did not store metadata")
	}
	if _, err := os.Stat(missingDir); err != nil {
		t.Fatalf("mount dir was not created: %v", err)
	}

	t.Setenv("PATH", "/second/path")
	t.Setenv("TERM", "second-term")
	t.Setenv("BSB_TEST_VALUE", "second")
	second := newTestRunner(true)
	second.runExitFn = func(args ...string) int {
		t.Fatalf("second up unexpectedly recreated with %v", args)
		return 0
	}
	if err := runUp(second, prog, "vibe", s, []string{project}, nil, nil, nil, false); err != nil {
		t.Fatalf("second up error = %v, want reuse with nil error", err)
	}
}

func TestParseLsRows(t *testing.T) {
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
	// One decodable meta, one container without the label, and one malformed
	// line. Valid rows keep their output order.
	out := "bsb-vibe-proj-a1b2c3d4\tvibe\t" + metaJSON + "\trunning\tUp 2 hours\n" +
		"bsb-opencode-old-c0ffee00\topencode\t<no value>\texited\tExited (0) 3 days ago\n" +
		"garbage line without tabs\n"
	want := []lsRow{
		{
			Box:      "vibe",
			Name:     "bsb-vibe-proj-a1b2c3d4",
			Backend:  "podman",
			Status:   "running",
			Detail:   "Up 2 hours",
			Project:  "/home/u/proj",
			Mounts:   []meta.Mount{{Src: "/home/u/proj", Mode: "rw"}},
			Packages: []string{"curl", "jq"},
			Revision: "abc123",
			hasMeta:  true,
		},
		{
			Box:     "opencode",
			Name:    "bsb-opencode-old-c0ffee00",
			Backend: "podman",
			Status:  "stopped",
			Detail:  "Exited (0) 3 days ago",
		},
	}
	if rows := parseLsRows(out); !reflect.DeepEqual(rows, want) {
		t.Errorf("parseLsRows() =\n%+v\nwant\n%+v", rows, want)
	}

	// An empty label value still yields the row: the literal tabs are
	// interior (raw status last), so TrimSpace in podman.Query cannot eat them.
	want = []lsRow{{Box: "vibe", Name: "bsb-vibe-empty-deadbeef", Backend: "podman", Status: "stopped", Detail: "Created"}}
	if rows := parseLsRows("bsb-vibe-empty-deadbeef\tvibe\t\tcreated\tCreated\n"); !reflect.DeepEqual(rows, want) {
		t.Errorf("empty label: rows=%+v, want %+v", rows, want)
	}

	if rows := parseLsRows(""); len(rows) != 0 {
		t.Errorf("empty output: rows=%+v, want none", rows)
	}
}

func TestNormalizeStatus(t *testing.T) {
	cases := []struct {
		name  string
		state string
		want  string
	}{
		{name: "running", state: "running", want: "running"},
		{name: "case and whitespace", state: " RUNNING ", want: "running"},
		{name: "paused", state: "Paused", want: "paused"},
		{name: "created", state: "created", want: "stopped"},
		{name: "exited", state: "exited", want: "stopped"},
		{name: "dead", state: "dead", want: "stopped"},
		{name: "stopped", state: "stopped", want: "stopped"},
		{name: "transitional", state: "restarting", want: "unknown"},
		{name: "empty", state: "", want: "unknown"},
		{name: "unrecognized", state: "mystery", want: "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeStatus(tc.state); got != tc.want {
				t.Errorf("normalizeStatus(%q) = %q, want %q", tc.state, got, tc.want)
			}
		})
	}
}

func TestParseLsFilters(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    lsFilter
		wantErr string
	}{
		{name: "equality", raw: "status=running", want: lsFilter{field: "status", value: "running"}},
		{name: "negation", raw: "status!=running", want: lsFilter{field: "status", value: "running", negate: true}},
		{name: "field case and whitespace", raw: " STATUS = running ", want: lsFilter{field: "status", value: "running"}},
		{name: "value with spaces", raw: "detail=Up 2 hours", want: lsFilter{field: "detail", value: "Up 2 hours"}},
		{name: "value with equals", raw: "project=/tmp/a=b", want: lsFilter{field: "project", value: "/tmp/a=b"}},
		{name: "empty value", raw: "project=", want: lsFilter{field: "project"}},
		{name: "empty input", raw: "", wantErr: "invalid --filter"},
		{name: "missing operator", raw: "status", wantErr: "invalid --filter"},
		{name: "missing field", raw: "=running", wantErr: "invalid --filter"},
		{name: "invalid field", raw: "status!foo=running", wantErr: "invalid --filter"},
		{name: "unknown field", raw: "unknown=value", wantErr: "unsupported --filter field"},
		{name: "collection field", raw: "packages=curl", wantErr: "unsupported --filter field"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filters, err := parseLsFilters([]string{tc.raw})
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseLsFilters() error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(filters) != 1 || filters[0] != tc.want {
				t.Errorf("parseLsFilters() = %+v, want %+v", filters, []lsFilter{tc.want})
			}
		})
	}
}

func TestFilterLsRows(t *testing.T) {
	rows := []lsRow{
		{Box: "vibe", Name: "one", Backend: "podman", Status: "running", Detail: "Up", Project: "/p"},
		{Box: "other", Name: "two", Backend: "microvm", Status: "stopped", Detail: "Exited"},
		{Box: "vibe", Name: "three", Backend: "microvm", Status: "running"},
	}
	cases := []struct {
		name string
		raw  []string
		want []string
	}{
		{name: "no filters", want: []string{"one", "two", "three"}},
		{name: "status", raw: []string{"status=running"}, want: []string{"one", "three"}},
		{name: "negated status", raw: []string{"status!=running"}, want: []string{"two"}},
		{name: "repeated filters", raw: []string{"status=running", "backend=podman"}, want: []string{"one"}},
		{name: "empty equality", raw: []string{"detail="}, want: []string{"three"}},
		{name: "empty inequality", raw: []string{"detail!=Up"}, want: []string{"two", "three"}},
		{name: "value case is exact", raw: []string{"status=Running"}, want: []string{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filters, err := parseLsFilters(tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			filtered := filterLsRows(rows, filters)
			names := make([]string, 0, len(filtered))
			for _, row := range filtered {
				names = append(names, row.Name)
			}
			if !reflect.DeepEqual(names, tc.want) {
				t.Errorf("filterLsRows() names = %v, want %v", names, tc.want)
			}
		})
	}
}

func TestRenderLs(t *testing.T) {
	rows := []lsRow{
		{
			Name:    "bsb-vibe-proj-a1b2c3d4",
			Status:  "running",
			Detail:  "Up 2 hours",
			Project: "/home/u/proj",
			Mounts: []meta.Mount{
				{Src: "/home/u/proj", Mode: "rw"},
				{Src: "/home/u/shared", Mode: "ro"},
			},
			Packages: []string{"curl", "jq"},
			hasMeta:  true,
		},
		{Name: "bsb-vibe-old-c0ffee00", Status: "stopped", Detail: "Exited (0) 3 days ago"},
	}
	var buf bytes.Buffer
	renderLs(&buf, rows)
	want := `bsb-vibe-proj-a1b2c3d4
  status: running
  detail: Up 2 hours
  project: /home/u/proj
  mounts:
    /home/u/proj (rw)
    /home/u/shared (ro)
  packages: curl, jq

bsb-vibe-old-c0ffee00
  status: stopped
  detail: Exited (0) 3 days ago
  (no usable meta label)
`
	if buf.String() != want {
		t.Errorf("renderLs =\n%q\nwant\n%q", buf.String(), want)
	}

	// No packages line when the list is empty.
	buf.Reset()
	renderLs(&buf, []lsRow{{
		Name: "bsb-vibe-proj-a1b2c3d4", Status: "stopped", Detail: "Created", Project: "/p",
		Mounts: []meta.Mount{{Src: "/p", Mode: "rw"}}, hasMeta: true,
	}})
	if strings.Contains(buf.String(), "packages") {
		t.Errorf("renderLs printed a packages line for an empty list:\n%s", buf.String())
	}

	buf.Reset()
	renderLs(&buf, []lsRow{{Name: "bsb-microvm-one", Status: "running", Detail: "running"}})
	if strings.Contains(buf.String(), "detail:") {
		t.Errorf("renderLs repeated a detail identical to status:\n%s", buf.String())
	}
}

func TestParseLsFormat(t *testing.T) {
	cases := []struct {
		name         string
		format       string
		wantTemplate bool
		wantErr      bool
	}{
		{name: "empty selects default output"},
		{name: "valid", format: "{{.Name}}", wantTemplate: true},
		{name: "json helper", format: "{{json .}}", wantTemplate: true},
		{name: "invalid", format: "{{", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := parseLsFormat(tc.format)
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "invalid --format") {
					t.Fatalf("parseLsFormat() error = %v, want invalid --format error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := tmpl != nil; got != tc.wantTemplate {
				t.Errorf("template presence = %v, want %v", got, tc.wantTemplate)
			}
		})
	}
}

func TestRenderLsFormat(t *testing.T) {
	rows := []lsRow{
		{
			Box: "vibe", Name: "one", Backend: "podman", Status: "running", Detail: "Up 2 hours", Project: "/p",
			Mounts:   []meta.Mount{{Src: "/p", Mode: "rw"}, {Src: "/shared", Mode: "ro"}},
			Packages: []string{"curl", "jq"}, Revision: "abc123", hasMeta: true,
		},
		{Box: "opencode", Name: "two", Backend: "microvm", Status: "stopped"},
	}
	cases := []struct {
		name    string
		format  string
		want    string
		wantErr string
	}{
		{name: "quiet names", format: "{{.Name}}", want: "one\ntwo\n"},
		{name: "metadata fields", format: "{{.Box}}={{.Project}}", want: "vibe=/p\nopencode=\n"},
		{name: "backend field", format: "{{.Backend}}", want: "podman\nmicrovm\n"},
		{name: "status and detail", format: "{{.Status}}|{{.Detail}}", want: "running|Up 2 hours\nstopped|\n"},
		{
			name:   "mount range",
			format: "{{range .Mounts}}{{.Src}} ({{.Mode}});{{end}}",
			want:   "/p (rw);/shared (ro);\n\n",
		},
		{
			name:   "json lines",
			format: "{{json .}}",
			want: "{\"box\":\"vibe\",\"name\":\"one\",\"backend\":\"podman\",\"status\":\"running\",\"detail\":\"Up 2 hours\",\"project\":\"/p\"," +
				"\"mounts\":[{\"src\":\"/p\",\"mode\":\"rw\"},{\"src\":\"/shared\",\"mode\":\"ro\"}]," +
				"\"packages\":[\"curl\",\"jq\"],\"revision\":\"abc123\"}\n" +
				"{\"box\":\"opencode\",\"name\":\"two\",\"backend\":\"microvm\",\"status\":\"stopped\"}\n",
		},
		{name: "existing trailing newline", format: "{{.Name}}{{\"\\n\"}}", want: "one\ntwo\n"},
		{name: "unknown field", format: "{{.Missing}}", wantErr: "Missing"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := parseLsFormat(tc.format)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			err = renderLsFormat(&buf, tmpl, rows)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("renderLsFormat() error = %v, want error containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if buf.String() != tc.want {
				t.Errorf("renderLsFormat() =\n%q\nwant\n%q", buf.String(), tc.want)
			}
		})
	}
}

func TestParseContainerCompletions(t *testing.T) {
	metaJSON, err := meta.Encode(meta.Meta{
		Version: meta.Version,
		Project: "/home/u/proj",
		Mounts:  []meta.Mount{{Src: "/home/u/proj", Mode: "rw"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := "bsb-vibe-proj-a1b2c3d4\t" + metaJSON + "\trunning\tUp 2 hours\n" +
		"bsb-vibe-old-c0ffee00\t<no value>\texited\tExited (0) 3 days ago\n" +
		"garbage line without tabs\n"

	// Both containers retain raw status details: project+detail, then detail-only.
	comps := parseContainerCompletions(out, "")
	if len(comps) != 2 {
		t.Fatalf("got %d completions, want 2: %v", len(comps), comps)
	}
	if want := "bsb-vibe-proj-a1b2c3d4\t/home/u/proj (Up 2 hours)"; comps[0] != want {
		t.Errorf("comps[0] = %q, want %q", comps[0], want)
	}
	if want := "bsb-vibe-old-c0ffee00\tExited (0) 3 days ago"; comps[1] != want {
		t.Errorf("comps[1] = %q, want %q", comps[1], want)
	}

	// prefix filter
	comps = parseContainerCompletions(out, "bsb-vibe-old")
	if len(comps) != 1 || !strings.HasPrefix(comps[0], "bsb-vibe-old") {
		t.Errorf("prefix filter = %v, want only the old container", comps)
	}

	// empty output completes nothing
	if comps := parseContainerCompletions("", ""); len(comps) != 0 {
		t.Errorf("empty output = %v, want no completions", comps)
	}
}

func TestPhaseTo(t *testing.T) {
	// without progress fn just runs and nothing is written
	var buf bytes.Buffer
	ran := false
	phaseTo(&buf, false, "test step", func() { ran = true })
	if !ran {
		t.Error("phaseTo did not run fn")
	}
	if buf.Len() != 0 {
		t.Errorf("phaseTo without progress wrote %q", buf.String())
	}

	// with progress: in-progress line, then an in-place done update
	// carrying the elapsed seconds
	buf.Reset()
	phaseTo(&buf, true, "test step", func() {})
	out := buf.String()
	if !strings.HasPrefix(out, "bsb: test step...") {
		t.Errorf("phaseTo output = %q, want the in-progress line first", out)
	}
	if !strings.Contains(out, "\rbsb: test step... ") {
		t.Errorf("phaseTo output = %q, want the in-place done update", out)
	}
	if !strings.HasSuffix(out, "s\n") {
		t.Errorf("phaseTo output = %q, want the done line ending in seconds", out)
	}
}

func TestPhaseRunsFn(t *testing.T) {
	// in the non-TTY test environment runner.phase runs fn directly
	ran := false
	(&runner{}).phase("test step", func() { ran = true })
	if !ran {
		t.Error("phase did not run fn")
	}
}

func TestSelectDevShellDirs(t *testing.T) {
	root := t.TempDir()
	paths := []string{
		filepath.Join(root, "primary"),
		filepath.Join(root, "secondary"),
		filepath.Join(root, "tertiary"),
		filepath.Join(root, "outside"),
	}
	for _, dir := range paths {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	canonical := func(dir string) string {
		t.Helper()
		real := naming.Realpath(dir)
		if real == "" {
			t.Fatalf("cannot resolve test dir %q", dir)
		}
		return real
	}
	primary := canonical(paths[0])
	secondary := canonical(paths[1])
	tertiary := canonical(paths[2])
	// Deliberately unsorted: selection must not depend on mount list order.
	projects := []string{secondary, primary, tertiary}

	cases := []struct {
		name     string
		selected []string
		want     []string
		wantErr  bool
	}{
		{
			name: "primary only",
			want: []string{primary},
		},
		{
			name:     "secondary opt in",
			selected: []string{paths[1]},
			want:     []string{primary, secondary},
		},
		{
			name:     "flag order and duplicates",
			selected: []string{paths[2], paths[1], paths[2], paths[0]},
			want:     []string{primary, tertiary, secondary},
		},
		{
			name:     "missing dir",
			selected: []string{filepath.Join(root, "missing")},
			wantErr:  true,
		},
		{
			name:     "dir outside start set",
			selected: []string{paths[3]},
			wantErr:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selectDevShellDirs(primary, projects, tc.selected)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("selectDevShellDirs() = %v, want error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("selectDevShellDirs() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDevShellDefaultNoFallback(t *testing.T) {
	root := t.TempDir()
	primary := filepath.Join(root, "primary")
	secondary := filepath.Join(root, "secondary")
	for _, dir := range []string{primary, secondary} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// The secondary flake must never be evaluated by default. An empty PATH
	// makes that accidental evaluation fail without requiring nix in tests.
	if err := os.WriteFile(filepath.Join(secondary, "flake.nix"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	primary = naming.Realpath(primary)
	secondary = naming.Realpath(secondary)
	t.Setenv("PATH", t.TempDir())

	selected, err := selectDevShellDirs(primary, []string{primary, secondary}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{primary}; !slices.Equal(selected, want) {
		t.Fatalf("selected devShell dirs = %v, want %v", selected, want)
	}
	path, env, err := resolveDevShells(prog, spec.Spec{}, selected, &runner{out: &bytes.Buffer{}})
	if err != nil {
		t.Fatalf("default resolution evaluated a secondary devShell: %v", err)
	}
	if len(path) != 0 || len(env) != 0 {
		t.Errorf("default resolution = path %v, env %v, want both empty", path, env)
	}
}

func TestMergeDevEnv(t *testing.T) {
	seen := map[string]bool{}
	env := mergeDevEnv([]string{}, seen, []string{"SHARED=primary", "PRIMARY=1"})
	env = mergeDevEnv(env, seen, []string{"ORDER=third", "SHARED=third", "THIRD=1"})
	env = mergeDevEnv(env, seen, []string{"ORDER=second", "SHARED=second", "SECOND=1"})
	want := []string{"SHARED=primary", "PRIMARY=1", "ORDER=third", "THIRD=1", "SECOND=1"}
	if !slices.Equal(env, want) {
		t.Errorf("mergeDevEnv() = %v, want %v", env, want)
	}
}

func TestRunUpReadOnlySkipsNix(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "flake.nix"), []byte("{ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	missing := exec.Command("sh", "-c", "exit 1").Run()
	var out, errOut bytes.Buffer
	r := &runner{
		dryRun: dryRunRO,
		out:    &out,
		errOut: &errOut,
		queryFn: func(args ...string) (string, error) {
			if len(args) > 0 && args[0] == "image" {
				return "image", nil
			}
			if len(args) > 1 && args[0] == "container" && args[1] == "exists" {
				return "", missing
			}
			t.Fatalf("unexpected podman query: %v", args)
			return "", nil
		},
		nixResolveFn: func(string) ([]string, error) {
			t.Fatal("read-only dry-run called nix.Resolve")
			return nil, nil
		},
		nixPrintEnvFn: func(string, string) ([]byte, []byte, error) {
			t.Fatal("read-only dry-run called nix.PrintDevEnv")
			return nil, nil, nil
		},
	}
	s := spec.Spec{
		AppName:     "bsb-test",
		Image:       "localhost/test:latest",
		SandboxPath: "/sandbox/bin",
		NixpkgsPath: "/nix/store/test-source",
		EnvPass:     []string{"PATH", "BSB_APP"},
	}
	err := runUp(r, prog, "vibe", s, []string{project}, nil, []string{"hello"}, nil, false)
	wantDiagnostics := "bsb: warning: read-only dry-run skipped package hello; PATH contains a placeholder\n" +
		"bsb: warning: read-only dry-run skipped devShell " + project + "; environment omitted and PATH contains a placeholder\n"
	assertErrorResult(t, err, errOut.String(), errorResult{diagnostics: wantDiagnostics})
	for _, want := range []string{
		"# skipped: read-only mode",
		"<unresolved-package-hello>",
		"<unresolved-devshell-" + filepath.Base(project) + ">",
		"podman run ",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output missing %q:\n%s", want, out.String())
		}
	}
	if got := strings.Count(out.String(), "# skipped: read-only mode"); got != 2 {
		t.Errorf("skipped Nix command count = %d, want 2; output:\n%s", got, out.String())
	}
}

func TestResolvePackagesLiveDryRun(t *testing.T) {
	pkg := t.TempDir()
	bin := filepath.Join(pkg, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	called := false
	var out bytes.Buffer
	r := &runner{
		dryRun: dryRunLive,
		out:    &out,
		nixResolveFn: func(ref string) ([]string, error) {
			called = true
			if !strings.Contains(ref, "hello") {
				t.Errorf("resolve ref = %q, want it to contain hello", ref)
			}
			return []string{pkg}, nil
		},
	}
	got, err := resolvePackages(prog, spec.Spec{NixpkgsPath: "/nix/store/test-source"}, []string{"hello"}, r)
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Error("live dry-run did not resolve the package")
	}
	if want := []string{bin}; !slices.Equal(got, want) {
		t.Errorf("resolvePackages() = %q, want %q", got, want)
	}
	if !strings.Contains(out.String(), "nix ") || strings.Contains(out.String(), "# skipped") {
		t.Errorf("live dry-run output =\n%s", out.String())
	}
}

func TestResolveDevShellsLiveDryRun(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "flake.nix"), []byte("{ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc := []byte(`{"variables": {
		"PATH": {"type": "exported", "value": "/nix/store/aaa-jq/bin:/usr/bin"},
		"FROM_SHELL": {"type": "exported", "value": "yes"}
	}}`)
	called := false
	var out bytes.Buffer
	r := &runner{
		dryRun: dryRunLive,
		out:    &out,
		nixPrintEnvFn: func(gotDir, gotNixpkgs string) ([]byte, []byte, error) {
			called = true
			if gotDir != dir || gotNixpkgs != "/nix/store/test-source" {
				t.Errorf("PrintDevEnv args = %q, %q", gotDir, gotNixpkgs)
			}
			return doc, nil, nil
		},
	}
	path, env, err := resolveDevShells(prog, spec.Spec{NixpkgsPath: "/nix/store/test-source"}, []string{dir}, r)
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Error("live dry-run did not evaluate the devShell")
	}
	if want := []string{"/nix/store/aaa-jq/bin"}; !slices.Equal(path, want) {
		t.Errorf("devShell path = %q, want %q", path, want)
	}
	if want := []string{"FROM_SHELL=yes"}; !slices.Equal(env, want) {
		t.Errorf("devShell env = %q, want %q", env, want)
	}
	if !strings.Contains(out.String(), "nix ") || strings.Contains(out.String(), "# skipped") {
		t.Errorf("live dry-run output =\n%s", out.String())
	}
}

func TestResolvePackagesWarnings(t *testing.T) {
	t.Run("no bin dir", func(t *testing.T) {
		var errOut bytes.Buffer
		r := &runner{
			dryRun: dryRunLive,
			out:    &bytes.Buffer{},
			errOut: &errOut,
			nixResolveFn: func(string) ([]string, error) {
				return []string{t.TempDir()}, nil
			},
		}
		got, err := resolvePackages(prog, spec.Spec{NixpkgsPath: "/nix/store/test-source"}, []string{"hello"}, r)
		assertErrorResult(t, err, errOut.String(), errorResult{
			diagnostics: "bsb: warning: package hello has no bin dir, skipped\n",
		})
		if len(got) != 0 {
			t.Errorf("resolvePackages() = %q, want no paths", got)
		}
	})

	t.Run("read-only skip", func(t *testing.T) {
		var errOut bytes.Buffer
		r := &runner{
			dryRun: dryRunRO,
			out:    &bytes.Buffer{},
			errOut: &errOut,
			nixResolveFn: func(string) ([]string, error) {
				t.Fatal("read-only dry-run called nix.Resolve")
				return nil, nil
			},
		}
		got, err := resolvePackages(prog, spec.Spec{NixpkgsPath: "/nix/store/test-source"}, []string{"hello"}, r)
		assertErrorResult(t, err, errOut.String(), errorResult{
			diagnostics: "bsb: warning: read-only dry-run skipped package hello; PATH contains a placeholder\n",
		})
		if want := []string{"<unresolved-package-hello>"}; !slices.Equal(got, want) {
			t.Errorf("resolvePackages() = %q, want %q", got, want)
		}
	})
}

func TestResolveDevShellsWarnings(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "flake.nix"), []byte("{ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, parseErr := nix.DevEnv([]byte("not-json"))
	if parseErr == nil {
		t.Fatal("malformed dev env unexpectedly parsed")
	}
	cases := []struct {
		name         string
		data         []byte
		nixStderr    []byte
		resolveErr   error
		verbose      bool
		wantNotFound bool
		want         errorResult
	}{
		{
			name:       "no devshell",
			nixStderr:  []byte("error: flake does not provide attribute devShells\n"),
			resolveErr: errors.New("exit status 1"),
			want: errorResult{
				diagnostics: "bsb: warning: " + dir + " has no devShell, binding only\n",
			},
		},
		{
			name:       "evaluation failure verbose",
			nixStderr:  []byte("first line\nsecond line\n"),
			resolveErr: errors.New("exit status 1"),
			verbose:    true,
			want: errorResult{
				diagnostics: "bsb: warning: " + dir + " devShell evaluation failed, binding only\n" +
					"first line\nsecond line\n",
			},
		},
		{
			name: "malformed dev env",
			data: []byte("not-json"),
			want: errorResult{
				diagnostics: fmt.Sprintf("bsb: warning: cannot parse dev env of %s: %v\n", dir, parseErr),
			},
		},
		{
			name:         "nix not found",
			resolveErr:   exec.ErrNotFound,
			wantNotFound: true,
			want:         errorResult{code: 1, message: exec.ErrNotFound.Error()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var errOut bytes.Buffer
			r := &runner{
				dryRun:  dryRunLive,
				verbose: tc.verbose,
				out:     &bytes.Buffer{},
				errOut:  &errOut,
				nixPrintEnvFn: func(string, string) ([]byte, []byte, error) {
					return tc.data, tc.nixStderr, tc.resolveErr
				},
			}
			path, env, err := resolveDevShells(prog, spec.Spec{}, []string{dir}, r)
			assertErrorResult(t, err, errOut.String(), tc.want)
			if tc.wantNotFound && !errors.Is(err, exec.ErrNotFound) {
				t.Errorf("resolveDevShells() error = %v, want exec.ErrNotFound", err)
			}
			if len(path) != 0 || len(env) != 0 {
				t.Errorf("resolveDevShells() = path %v, env %v, want both empty", path, env)
			}
		})
	}
}
