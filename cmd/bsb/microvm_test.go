package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bsb/internal/meta"
	"bsb/internal/microvm"
	"bsb/internal/spec"
)

func TestBackendModeValidation(t *testing.T) {
	for _, value := range []string{"podman", "microvm"} {
		var mode backendMode
		if err := mode.Set(value); err != nil {
			t.Errorf("Set(%q): %v", value, err)
		}
		if mode.String() != value {
			t.Errorf("String() = %q, want %q", mode.String(), value)
		}
	}
	var mode backendMode
	if err := mode.Set("invalid"); err == nil {
		t.Fatal("Set(invalid) unexpectedly succeeded")
	}
}

func TestBackendFor(t *testing.T) {
	cases := []struct {
		name    string
		flag    backendMode
		spec    spec.Spec
		want    backendMode
		wantErr bool
	}{
		{name: "legacy default", spec: spec.Spec{}, want: backendPodman},
		{name: "spec microvm", spec: spec.Spec{Backend: "microvm"}, want: backendMicrovm},
		{name: "flag overrides spec", flag: backendPodman, spec: spec.Spec{Backend: "microvm"}, want: backendPodman},
		{name: "unknown spec", spec: spec.Spec{Backend: "other"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := cliOptions{backend: tc.flag}
			got, err := opts.backendFor(tc.spec)
			if (err != nil) != tc.wantErr {
				t.Fatalf("backendFor() error = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("backendFor() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestBackendFlagRejectsUnknownValue(t *testing.T) {
	_, err := execRoot(t, "--backend", "unknown", "ls")
	if exitCode(err) != 2 {
		t.Fatalf("exit code = %d, want 2 (err %v)", exitCode(err), err)
	}
}

func TestMicrovmCLIError(t *testing.T) {
	if err := microvmCLIError(microvm.ErrNotFound); !errors.Is(err, errUsage) {
		t.Fatalf("ErrNotFound mapped to %v, want usage error", err)
	}
	if err := microvmCLIError(microvm.ExitError{Code: 7}); exitCode(err) != 7 {
		t.Fatalf("ExitError mapped to %v, want exit 7", err)
	}
}

func TestRunMicrovmUpRejectsUnsupportedOptions(t *testing.T) {
	cmd := newRootCmd()
	opts := &cliOptions{}
	err := runMicrovmUp(cmd, opts, "demo", testCLIMicrovmSpec(), []string{"/one"}, []string{"/unsafe"}, nil, nil, false)
	if err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("runMicrovmUp() error = %v, want unsupported-options error", err)
	}
}

func TestRunMicrovmUpDryRunAcceptsMounts(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "runtime"))
	makeDir := func(name string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	projectRW := makeDir("project-rw")
	projectRO := makeDir("project-ro")
	ro := makeDir("ro")
	missingRW := filepath.Join(root, "missing-rw")
	s := testCLIMicrovmSpec()
	s.MountsRO = []string{ro + ":/mnt/ro"}
	s.MountsRW = []string{missingRW}
	s.MountsTry = []string{filepath.Join(root, "missing-optional") + ":/mnt/optional"}
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	opts := &cliOptions{dryRun: dryRunRO}
	if err := runMicrovmUp(cmd, opts, "demo", s, []string{projectRW, projectRO + ":ro"}, nil, nil, nil, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "microvm up demo "+projectRW) {
		t.Fatalf("dry-run output = %q, want project %q", out.String(), projectRW)
	}
	if _, err := os.Stat(missingRW); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run created missing RW source: %v", err)
	}
}

func testCLIMicrovmSpec() spec.Spec {
	return spec.Spec{
		AppName: "demo",
		Backend: "microvm",
		Shell:   "/nix/store/bash",
		Microvm: &spec.MicrovmSpec{
			Runner:    "/runner",
			Shutdown:  "/shutdown",
			Virtiofsd: "/virtiofsd",
			SSH:       "/ssh",
			SSHKeygen: "/ssh-keygen",
			User:      "user",
		},
	}
}

func createCLIMicrovmInstance(t *testing.T, name string) *microvm.Store {
	t.Helper()
	runtimeDir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	store := microvm.NewStore(filepath.Join(runtimeDir, "bsb", "microvm"))
	instance := microvm.Instance{
		Version: microvm.Version,
		Name:    name,
		Box:     "demo",
		Spec:    testCLIMicrovmSpec(),
	}
	if err := store.Create(instance); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestMicrovmUpRevisionIncludesEnvFileContents(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "box.env")
	if err := os.WriteFile(envFile, []byte("TOKEN=first\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := testCLIMicrovmSpec()
	s.EnvFile = envFile
	resolved := resolvedUpDirs{ordered: []string{"/work"}}
	desired := meta.Meta{Version: meta.Version, Project: "/work"}
	first, err := microvmUpRevision(s, resolved, desired, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envFile, []byte("TOKEN=second\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := microvmUpRevision(s, resolved, desired, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatal("env-file content change did not change the microvm revision")
	}
}

func TestMicrovmUpRevisionIncludesLogicalMounts(t *testing.T) {
	s := testCLIMicrovmSpec()
	resolved := resolvedUpDirs{ordered: []string{"/work"}}
	desired := meta.Meta{Version: meta.Version, Project: "/work"}
	first, err := microvmUpRevision(s, resolved, desired, []string{"/work:/work:rw"})
	if err != nil {
		t.Fatal(err)
	}
	again, err := microvmUpRevision(s, resolved, desired, []string{"/work:/work:rw"})
	if err != nil {
		t.Fatal(err)
	}
	if first != again {
		t.Fatal("identical logical mounts changed the revision")
	}
	changed, err := microvmUpRevision(s, resolved, desired, []string{"/work:/work:rw", "/shared:/mnt/shared:ro"})
	if err != nil {
		t.Fatal(err)
	}
	if first == changed {
		t.Fatal("realized mount change did not change the microvm revision")
	}
}

func TestRunMicrovmUpDryRunValidatesSpec(t *testing.T) {
	s := testCLIMicrovmSpec()
	s.Microvm = nil
	err := runMicrovmUp(newRootCmd(), &cliOptions{dryRun: dryRunRO}, "demo", s, []string{"/unused"}, nil, nil, nil, false)
	if err == nil || !strings.Contains(err.Error(), "missing microvm spec") {
		t.Fatalf("runMicrovmUp() error = %v, want missing microvm spec", err)
	}
	if exitCode(err) != 2 {
		t.Fatalf("exit code = %d, want 2 (err %v)", exitCode(err), err)
	}
}

func TestRunMicrovmUpDryRunChecksRevision(t *testing.T) {
	project := t.TempDir()
	resolved, err := resolveUpDirs("demo", []string{project})
	if err != nil {
		t.Fatal(err)
	}
	store := createCLIMicrovmInstance(t, resolved.name)
	existing, err := store.Load(resolved.name)
	if err != nil {
		t.Fatal(err)
	}
	existing.Meta.Revision = "old-revision"
	if err := store.Save(existing); err != nil {
		t.Fatal(err)
	}
	err = runMicrovmUp(newRootCmd(), &cliOptions{dryRun: dryRunRO}, "demo", testCLIMicrovmSpec(), []string{project}, nil, nil, nil, false)
	if err == nil || !strings.Contains(err.Error(), "--recreate") {
		t.Fatalf("runMicrovmUp() error = %v, want revision drift", err)
	}
}

func TestMicrovmRefSelectedRejectsCrossBackendAmbiguity(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	createCLIMicrovmInstance(t, name)
	installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_LS_ROWS"
  exit 0
fi
exit 99
`)
	t.Setenv("FAKE_LS_ROWS", name+"\tdemo\t<no value>\trunning\tUp")
	cmd := newRootCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	selected, err := microvmRefSelected(cmd, &cliOptions{}, "deadbeef")
	if selected || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "across podman and microvm") {
		t.Fatalf("microvmRefSelected() = %v, %v; want cross-backend usage error", selected, err)
	}
	t.Setenv("FAKE_LS_ROWS", "")
	selected, err = microvmRefSelected(cmd, &cliOptions{}, "deadbeef")
	if err != nil || !selected {
		t.Fatalf("microvmRefSelected() microvm-only = %v, %v; want selected", selected, err)
	}
}

func TestMicrovmRefSelectedRequiresPodmanQuery(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	createCLIMicrovmInstance(t, name)
	installFakePodman(t, "exit 7\n")
	cmd := newRootCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	selected, err := microvmRefSelected(cmd, &cliOptions{}, "deadbeef")
	if selected || err == nil || !strings.Contains(err.Error(), "use --backend microvm") {
		t.Fatalf("microvmRefSelected() = %v, %v; want explicit-backend error", selected, err)
	}
}

func TestMicrovmRefSelectedFallsBackOnCorruptState(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	store := createCLIMicrovmInstance(t, name)
	dir, err := store.Dir(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "instance.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := newRootCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	selected, err := microvmRefSelected(cmd, &cliOptions{}, "deadbeef")
	if err != nil || selected {
		t.Fatalf("microvmRefSelected() = %v, %v; want podman fallback", selected, err)
	}
	if !strings.Contains(errOut.String(), "warning") {
		t.Fatalf("fallback warning = %q", errOut.String())
	}
}

func TestRunAutoLsListsMicrovmWhenPodmanFails(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	createCLIMicrovmInstance(t, name)
	installFakePodman(t, "exit 7\n")
	cmd := newRootCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := runAutoLs(cmd, &cliOptions{}, "", "", true, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "demo "+name) {
		t.Fatalf("microvm listing output = %q", out.String())
	}
	if !strings.Contains(errOut.String(), "listing microvm instances only") {
		t.Fatalf("listing warning = %q", errOut.String())
	}
}

func TestRunAutoLsJSONIncludesBothBackends(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	createCLIMicrovmInstance(t, name)
	box := testBox(t)
	podmanName := "bsb-" + box + "-proj-a1b2c3d4"
	installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_LS_ROWS"
  exit 0
fi
exit 99
`)
	t.Setenv("FAKE_LS_ROWS", podmanName+"\t"+box+"\t<no value>\trunning\tUp")
	cmd := newRootCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	if err := runAutoLs(cmd, &cliOptions{}, "", "{{json .}}", true, nil); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("JSON lines = %d, want 2: %q", len(lines), out.String())
	}
	type jsonRow struct {
		Backend string `json:"backend"`
		Status  string `json:"status"`
		Detail  string `json:"detail"`
	}
	wants := []jsonRow{
		{Backend: "podman", Status: "running", Detail: "Up"},
		{Backend: "microvm", Status: "stopped"},
	}
	for i, want := range wants {
		var row jsonRow
		if err := json.Unmarshal([]byte(lines[i]), &row); err != nil {
			t.Fatal(err)
		}
		if row != want {
			t.Errorf("row %d = %+v, want %+v: %s", i, row, want, lines[i])
		}
	}
	for _, tc := range []struct {
		name   string
		filter lsFilter
		want   string
	}{
		{name: "running", filter: lsFilter{field: "status", value: "running"}, want: "podman"},
		{name: "negated running", filter: lsFilter{field: "status", value: "running", negate: true}, want: "microvm"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var filteredOut bytes.Buffer
			filteredCmd := newRootCmd()
			filteredCmd.SetOut(&filteredOut)
			if err := runAutoLs(filteredCmd, &cliOptions{}, "", "{{json .}}", true, []lsFilter{tc.filter}); err != nil {
				t.Fatal(err)
			}
			if filteredOut.Len() == 0 {
				t.Fatal("filtered listing is empty, want one row")
			}
			filteredLines := strings.Split(strings.TrimSpace(filteredOut.String()), "\n")
			if len(filteredLines) != 1 {
				t.Fatalf("filtered JSON lines = %d, want 1: %q", len(filteredLines), filteredOut.String())
			}
			var row jsonRow
			if err := json.Unmarshal([]byte(filteredLines[0]), &row); err != nil {
				t.Fatal(err)
			}
			if row.Backend != tc.want {
				t.Errorf("filtered backend = %q, want %q", row.Backend, tc.want)
			}
		})
	}
}

func TestMicrovmLsFilterCommand(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	createCLIMicrovmInstance(t, name)
	out, err := execRoot(t, "--backend", "microvm", "ls", "all", "--filter", "status=running")
	if err != nil {
		t.Fatal(err)
	}
	if out != "" {
		t.Errorf("running filter output = %q, want empty", out)
	}
	out, err = execRoot(t, "--backend", "microvm", "ls", "all", "--filter", "status!=running")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, name) {
		t.Errorf("negated filter output = %q, want %s", out, name)
	}
}

func TestRunAutoDownAllDryRunIncludesBothBackends(t *testing.T) {
	name := "bsb-demo-work-deadbeef"
	store := createCLIMicrovmInstance(t, name)
	box := testBox(t)
	podmanName := "bsb-" + box + "-proj-a1b2c3d4"
	installFakePodman(t, `if [ "$1" = container ] && [ "$2" = ls ]; then
  printf '%s\n' "$FAKE_LS_ROWS"
  exit 0
fi
exit 99
`)
	t.Setenv("FAKE_LS_ROWS", podmanName+"\t"+box+"\t<no value>\trunning\tUp")
	cmd := newRootCmd()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	if err := runAutoDownAll(cmd, &cliOptions{dryRun: dryRunRO}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"podman rm -f " + podmanName, "microvm down " + name} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry-run output missing %q:\n%s", want, out.String())
		}
	}
	if _, err := store.Load(name); err != nil {
		t.Fatalf("dry-run removed microvm state: %v", err)
	}
}
