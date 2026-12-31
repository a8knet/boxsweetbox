package microvm

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"bsb/internal/meta"
)

type fakeProcess struct {
	pid      int
	done     chan error
	executor *fakeExecutor
	killed   bool
}

func (p *fakeProcess) PID() int           { return p.pid }
func (p *fakeProcess) Done() <-chan error { return p.done }
func (p *fakeProcess) Kill() error {
	if p.killed {
		return os.ErrProcessDone
	}
	p.killed = true
	p.executor.alive[p.pid] = false
	p.done <- errors.New("killed")
	return nil
}

type fakeExecutor struct {
	nextPID       int
	starts        []ProcessConfig
	runs          []ProcessConfig
	alive         map[int]bool
	terminated    []int
	killed        []int
	sshReadyErr   error
	commandErr    error
	cancelErr     error
	sshProbeErr   error
	sshProbeBlock bool
	failStartAt   int
	runHook       func(ProcessConfig)
}

func newFakeExecutor() *fakeExecutor {
	return &fakeExecutor{nextPID: 4100, alive: map[int]bool{}}
}

func signalKillError(t *testing.T) error {
	t.Helper()
	err := exec.Command("sh", "-c", "kill -9 $$").Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != -1 {
		t.Fatalf("signalKillError() = %v, want signal-killed exec error", err)
	}
	return err
}

func (f *fakeExecutor) Start(config ProcessConfig) (Process, error) {
	f.starts = append(f.starts, config)
	if f.failStartAt == len(f.starts) {
		return nil, errors.New("injected start failure")
	}
	f.nextPID++
	process := &fakeProcess{pid: f.nextPID, done: make(chan error, 1), executor: f}
	f.alive[process.pid] = true
	return process, nil
}

func (f *fakeExecutor) Run(ctx context.Context, config ProcessConfig) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.runs = append(f.runs, config)
	if f.runHook != nil {
		f.runHook(config)
	}
	if err := ctx.Err(); err != nil {
		if f.cancelErr != nil {
			return f.cancelErr
		}
		return err
	}
	switch config.Name {
	case "/ssh-keygen":
		for i, arg := range config.Args {
			if arg != "-f" || i+1 >= len(config.Args) {
				continue
			}
			path := config.Args[i+1]
			if err := os.WriteFile(path, []byte("private"), 0o600); err != nil {
				return err
			}
			return os.WriteFile(path+".pub", []byte("ssh-ed25519 AAA test\n"), 0o600)
		}
		return errors.New("keygen missing -f")
	case "/ssh":
		if len(config.Args) != 0 && strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			if f.sshProbeBlock {
				<-ctx.Done()
				if f.sshProbeErr != nil {
					return f.sshProbeErr
				}
				return ctx.Err()
			}
			return f.sshReadyErr
		}
		return f.commandErr
	default:
		return nil
	}
}

func newTestLauncher(t *testing.T) (*Launcher, *fakeExecutor, *Store) {
	t.Helper()
	store := NewStore(filepath.Join(t.TempDir(), "state"))
	executor := newFakeExecutor()
	launcher, err := New(store, executor)
	if err != nil {
		t.Fatal(err)
	}
	launcher.BootTimeout = 10 * time.Millisecond
	launcher.RetryInterval = time.Millisecond
	launcher.ShutdownTimeout = time.Millisecond
	launcher.AllocatePort = func() (int, error) { return 22222, nil }
	launcher.SocketReady = func(string) bool { return true }
	launcher.PrepareMounts = func([]Mount) error { return nil }
	launcher.Alive = func(ref ProcessRef) bool { return executor.alive[ref.PID] }
	launcher.Terminate = func(ref ProcessRef) error {
		executor.terminated = append(executor.terminated, ref.PID)
		executor.alive[ref.PID] = false
		return nil
	}
	launcher.Kill = func(ref ProcessRef) error {
		executor.killed = append(executor.killed, ref.PID)
		executor.alive[ref.PID] = false
		return nil
	}
	return launcher, executor, store
}

func testUpRequest(revision string) UpRequest {
	s := testMicrovmSpec()
	return UpRequest{
		Box:     "demo",
		Name:    "bsb-demo-work-deadbeef",
		Project: "/work",
		Spec:    s,
		Mounts:  []Mount{{Source: "/work", Target: "/work", Mode: "rw", Tag: "bsbmount0"}},
		Meta: meta.Meta{
			Version:  meta.Version,
			Project:  "/work",
			Mounts:   []meta.Mount{{Src: "/work", Mode: "rw"}},
			Shell:    s.Shell,
			Revision: revision,
		},
		Env: []string{"PATH=/tools"},
	}
}

func TestRuntimeArgs(t *testing.T) {
	instance := Instance{
		Port: 22222,
		Spec: testMicrovmSpec(),
		Mounts: []Mount{
			{Source: "/work", Target: "/work", Mode: "rw", Tag: "bsbmount0"},
			{Source: "/shared", Target: "/mnt/shared", Mode: "ro", Tag: "bsbmount1"},
		},
	}
	got := runtimeArgs(instance, "/state/id_ed25519.pub", "/state/environment", "/state/mounts")
	want := []string{
		"-chardev", "socket,id=bsbmount0,path=bsbmount0.sock",
		"-device", "vhost-user-fs-pci,chardev=bsbmount0,tag=bsbmount0",
		"-chardev", "socket,id=bsbmount1,path=bsbmount1.sock",
		"-device", "vhost-user-fs-pci,chardev=bsbmount1,tag=bsbmount1",
		"-netdev", "user,id=bsbnet,hostfwd=tcp:127.0.0.1:22222-:22",
		"-device", "virtio-net-pci,netdev=bsbnet,mac=52:54:00:12:34:56",
		"-fw_cfg", "name=opt/io.systemd.credentials/bsb_ssh_pub,file=/state/id_ed25519.pub",
		"-fw_cfg", "name=opt/io.systemd.credentials/bsb_env,file=/state/environment",
		"-fw_cfg", "name=opt/io.systemd.credentials/bsb_mounts,file=/state/mounts",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("runtimeArgs() = %q, want %q", got, want)
	}
}

func TestUpStartsProcessesAndPersistsState(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	name, err := launcher.Up(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if name != request.Name {
		t.Fatalf("Up() name = %q, want %q", name, request.Name)
	}
	if len(executor.starts) != 3 {
		t.Fatalf("Start() calls = %d, want 3", len(executor.starts))
	}
	if !slices.Contains(executor.starts[0].Args, "--readonly") {
		t.Error("store daemon is not read-only")
	}
	if slices.Contains(executor.starts[1].Args, "--readonly") {
		t.Error("project daemon is read-only")
	}
	runnerArgs := strings.Join(executor.starts[2].Args, " ")
	for _, want := range []string{"bsb_ssh_pub", "bsb_env", "bsb_mounts"} {
		if !strings.Contains(runnerArgs, want) {
			t.Errorf("runner args missing %s credential: %s", want, runnerArgs)
		}
	}
	instance, err := store.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	if instance.Port != 22222 || instance.Runner.PID == 0 || instance.Store.PID == 0 || len(instance.Mounts) != 1 || instance.Mounts[0].Process.PID == 0 {
		t.Fatalf("stored instance = %+v", instance)
	}
	info, err := os.Stat(filepath.Join(instance.Dir, "instance.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %o, want 600", info.Mode().Perm())
	}
	environmentPath := filepath.Join(instance.Dir, "environment")
	environment, err := os.ReadFile(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(environment) != "PATH=/tools\n" {
		t.Fatalf("environment contents = %q", environment)
	}
	environmentInfo, err := os.Stat(environmentPath)
	if err != nil {
		t.Fatal(err)
	}
	if environmentInfo.Mode().Perm() != 0o600 {
		t.Fatalf("environment mode = %o, want 600", environmentInfo.Mode().Perm())
	}
}

func TestUpAdditionalMountsLifecycle(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	request.Mounts = append(request.Mounts, Mount{Source: "/shared", Target: "/mnt/shared", Mode: "ro", Tag: "bsbmount1"})
	name, err := launcher.Up(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if len(executor.starts) != 4 {
		t.Fatalf("Start() calls = %d, want 4", len(executor.starts))
	}
	if slices.Contains(executor.starts[1].Args, "--readonly") {
		t.Error("RW project daemon is read-only")
	}
	for _, want := range []string{"--readonly", "--shared-dir=/shared", "bsbmount1.sock"} {
		if !slices.Contains(executor.starts[2].Args, want) && !strings.Contains(strings.Join(executor.starts[2].Args, " "), want) {
			t.Errorf("RO mount daemon args missing %q: %q", want, executor.starts[2].Args)
		}
	}
	runnerArgs := strings.Join(executor.starts[3].Args, " ")
	for _, want := range []string{"chardev=bsbmount0", "chardev=bsbmount1", "bsb_mounts"} {
		if !strings.Contains(runnerArgs, want) {
			t.Errorf("runner args missing %q: %s", want, runnerArgs)
		}
	}
	instance, err := store.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	if len(instance.Mounts) != 2 || instance.Mounts[0].Process.PID == 0 || instance.Mounts[1].Process.PID == 0 {
		t.Fatalf("stored mounts = %+v, want two live process refs", instance.Mounts)
	}
	mountsPath := filepath.Join(instance.Dir, "mounts")
	contents, err := os.ReadFile(mountsPath)
	if err != nil {
		t.Fatal(err)
	}
	wantContents := "bsbmount0\t/work\trw\nbsbmount1\t/mnt/shared\tro\n"
	if string(contents) != wantContents {
		t.Fatalf("mount credential = %q, want %q", contents, wantContents)
	}
	info, err := os.Stat(mountsPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mount credential mode = %o, want 600", info.Mode().Perm())
	}
	if err := launcher.Down(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	wantTerminated := []int{instance.Runner.PID, instance.Mounts[1].Process.PID, instance.Mounts[0].Process.PID, instance.Store.PID}
	if !slices.Equal(executor.terminated, wantTerminated) {
		t.Fatalf("termination order = %v, want %v", executor.terminated, wantTerminated)
	}
}

func TestUpFailureCleansAdditionalMounts(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	request.Mounts = append(request.Mounts, Mount{Source: "/shared", Target: "/mnt/shared", Mode: "ro", Tag: "bsbmount1"})
	executor.failStartAt = 4
	if _, err := launcher.Up(context.Background(), request); err == nil || !strings.Contains(err.Error(), "injected start failure") {
		t.Fatalf("Up() error = %v, want injected start failure", err)
	}
	if _, err := store.Load(request.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state remains after failure: %v", err)
	}
	for pid, alive := range executor.alive {
		if alive {
			t.Errorf("process %d remains alive after failure", pid)
		}
	}
	if len(executor.terminated) != 3 {
		t.Fatalf("Terminate() calls = %d, want store and two mount daemons", len(executor.terminated))
	}
}

func TestUpPrepareFailurePreservesExisting(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	prepareCalls := 0
	launcher.PrepareMounts = func([]Mount) error {
		prepareCalls++
		return nil
	}
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if prepareCalls != 1 {
		t.Fatalf("PrepareMounts calls after reuse = %d, want 1", prepareCalls)
	}
	changed := request
	changed.Meta.Revision = "rev2"
	if _, err := launcher.Up(context.Background(), changed); err == nil {
		t.Fatal("Up() accepted a changed revision without recreate")
	}
	if prepareCalls != 1 {
		t.Fatalf("PrepareMounts calls after revision rejection = %d, want 1", prepareCalls)
	}
	launcher.PrepareMounts = func([]Mount) error { return errors.New("prepare denied") }
	changed.Recreate = true
	if _, err := launcher.Up(context.Background(), changed); err == nil || !strings.Contains(err.Error(), "prepare denied") {
		t.Fatalf("Up() error = %v, want prepare denied", err)
	}
	existing, err := store.Load(request.Name)
	if err != nil {
		t.Fatalf("existing state was removed: %v", err)
	}
	if existing.Meta.Revision != "rev1" || !launcher.Running(existing) {
		t.Fatalf("existing instance was not preserved: %+v", existing)
	}
	if len(executor.terminated) != 0 {
		t.Fatalf("existing processes were stopped after prepare failure: %v", executor.terminated)
	}
}

func TestUpReconciliation(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatalf("reuse: %v", err)
	}
	if len(executor.starts) != 3 {
		t.Fatalf("reuse started %d processes, want 3", len(executor.starts))
	}
	changed := request
	changed.Meta.Revision = "rev2"
	if _, err := launcher.Up(context.Background(), changed); err == nil || !strings.Contains(err.Error(), "--recreate") {
		t.Fatalf("different revision error = %v, want --recreate", err)
	}
	changed.Recreate = true
	if _, err := launcher.Up(context.Background(), changed); err != nil {
		t.Fatalf("recreate: %v", err)
	}
	if len(executor.starts) != 6 {
		t.Fatalf("recreate started %d total processes, want 6", len(executor.starts))
	}
}

func TestUpFailureCleansProcessesAndState(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	executor.sshReadyErr = errors.New("ssh unavailable")
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err == nil {
		t.Fatal("Up() unexpectedly succeeded")
	}
	if _, err := store.Load(request.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state remains after failure: %v", err)
	}
	for pid, alive := range executor.alive {
		if alive {
			t.Errorf("process %d remains alive after failure", pid)
		}
	}
}

func TestUpRejectsInvalidEnvironmentBeforeMutation(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	request.Env = []string{"PATH=/tools\nINJECTED=value"}
	if _, err := launcher.Up(context.Background(), request); err == nil {
		t.Fatal("Up() unexpectedly succeeded")
	}
	if len(executor.runs) != 0 || len(executor.starts) != 0 {
		t.Fatal("Up() executed a process before rejecting the environment")
	}
	if _, err := store.Load(request.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state remains after environment rejection: %v", err)
	}
}

func TestDownStopsProcessesAndDeletesState(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if err := launcher.Down(context.Background(), "deadbeef"); err != nil {
		t.Fatal(err)
	}
	if len(executor.terminated) != 3 {
		t.Fatalf("Terminate() calls = %d, want 3", len(executor.terminated))
	}
	if _, err := store.Load(request.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state remains after down: %v", err)
	}
}

func TestRunningRequiresProjectProcess(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	instance := Instance{Runner: ProcessRef{PID: 9101}, Store: ProcessRef{PID: 9102}}
	executor.alive[9101] = true
	executor.alive[9102] = true
	if launcher.Running(instance) {
		t.Fatal("Running accepted state with no project mount process")
	}
}

func TestLegacyWorkspaceStateRemainsOperational(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	s := testMicrovmSpec()
	s.Microvm.Workspace = "/workspace"
	instance := Instance{
		Version:   Version,
		Name:      "bsb-demo-work-deadbeef",
		Box:       "demo",
		Project:   "/work",
		Spec:      s,
		Meta:      meta.Meta{Shell: s.Shell},
		Runner:    ProcessRef{PID: 9001},
		Store:     ProcessRef{PID: 9002},
		Workspace: ProcessRef{PID: 9003},
	}
	for _, ref := range []ProcessRef{instance.Runner, instance.Store, instance.Workspace} {
		executor.alive[ref.PID] = true
	}
	if err := store.Create(instance); err != nil {
		t.Fatal(err)
	}
	if err := launcher.Enter(context.Background(), instance.Name, "/nix/store/bsb", false); err != nil {
		t.Fatal(err)
	}
	enter := executor.runs[len(executor.runs)-1]
	if joined := strings.Join(enter.Args, " "); !strings.Contains(joined, "cd '/workspace'") {
		t.Fatalf("legacy enter argv = %s, want fixed workspace cwd", joined)
	}
	if err := launcher.Down(context.Background(), instance.Name); err != nil {
		t.Fatal(err)
	}
	wantTerminated := []int{9001, 9003, 9002}
	if !slices.Equal(executor.terminated, wantTerminated) {
		t.Fatalf("legacy termination order = %v, want %v", executor.terminated, wantTerminated)
	}
	if _, err := store.Load(instance.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy state remains after down: %v", err)
	}
}

func TestEnterAndExecRemoteArgv(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	request := testUpRequest("rev1")
	request.Env = []string{"PATH=/tools", "TOKEN=super secret"}
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	executor.runs = nil
	if err := launcher.Enter(context.Background(), request.Name, "/nix/store/bsb", true); err != nil {
		t.Fatal(err)
	}
	enter := executor.runs[len(executor.runs)-1]
	joined := strings.Join(enter.Args, " ")
	for _, want := range []string{"-t", "cd '/work'", "'BSB_ENTRYPOINT=1'", "entrypoint", request.Spec.Shell} {
		if !strings.Contains(joined, want) {
			t.Errorf("enter argv missing %q: %s", want, joined)
		}
	}
	for _, unwanted := range []string{"super secret", "TOKEN=super", "SendEnv="} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("enter argv contains %q: %s", unwanted, joined)
		}
	}
	if len(enter.Env) != 0 {
		t.Error("enter SSH process received box environment overrides")
	}
	if err := launcher.Exec(context.Background(), request.Name, []string{"sh", "-c", "echo hi; exit 3"}, ExecOptions{}); err != nil {
		t.Fatal(err)
	}
	execConfig := executor.runs[len(executor.runs)-1]
	joined = strings.Join(execConfig.Args, " ")
	for _, want := range []string{"-n", "-T", "cd '/work'", "'echo hi; exit 3'"} {
		if !strings.Contains(joined, want) {
			t.Errorf("exec argv missing %q: %s", want, joined)
		}
	}
	for _, unwanted := range []string{"super secret", "SendEnv=", "BSB_ENTRYPOINT"} {
		if strings.Contains(joined, unwanted) {
			t.Errorf("exec argv contains %q: %s", unwanted, joined)
		}
	}
	if len(execConfig.Env) != 0 {
		t.Error("exec SSH process received box environment overrides")
	}
}

func TestExecPreservesRemoteExitStatus(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	commandErr := exec.Command("sh", "-c", "exit 3").Run()
	var exitErr *exec.ExitError
	if !errors.As(commandErr, &exitErr) {
		t.Fatalf("test command error = %v", commandErr)
	}
	executor.commandErr = commandErr
	err := launcher.Exec(context.Background(), request.Name, []string{"false"}, ExecOptions{})
	if code, ok := ErrorCode(err); !ok || code != 3 {
		t.Fatalf("ErrorCode() = %d, %v; want 3, true (err %v)", code, ok, err)
	}
}

func TestRemoteCommandQuotesArgv(t *testing.T) {
	instance := Instance{Project: "/work", Spec: testMicrovmSpec()}
	got := remoteCommand(instance, []string{"sh", "-c", "echo 'hi'"})
	want := "cd '/work' && exec /run/current-system/sw/bin/env 'sh' '-c' 'echo '\\''hi'\\'''"
	if got != want {
		t.Fatalf("remoteCommand() = %s, want %s", got, want)
	}
}

func TestRemoteCommandUsesRealizedProject(t *testing.T) {
	s := testMicrovmSpec()
	s.Microvm.Workspace = "/workspace"
	instance := Instance{
		Project: "/work",
		Spec:    s,
		Mounts:  []Mount{{Target: "/work", Mode: "rw"}},
	}
	got := remoteCommand(instance, []string{"true"})
	if !strings.Contains(got, "cd '/work'") || strings.Contains(got, "cd '/workspace'") {
		t.Fatalf("remoteCommand() = %s, want realized project cwd", got)
	}
}

func TestReadinessScript(t *testing.T) {
	mounts := []Mount{
		{Target: "/work space", Mode: "rw"},
		{Target: "/mnt/shared", Mode: "ro"},
		{Target: "/work';echo inject", Mode: "rw"},
	}
	script := readinessScript(mounts)
	for _, want := range []string{
		"findmnt -n -o OPTIONS --mountpoint",
		"check_mount '/work space' 'rw'",
		"check_mount '/mnt/shared' 'ro'",
		"check_mount " + shellQuote("/work';echo inject") + " 'rw'",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("readiness script missing %q:\n%s", want, script)
		}
	}
	if output, err := exec.Command("sh", "-n", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("readiness script syntax: %v: %s\n%s", err, output, script)
	}
}

func TestHasRef(t *testing.T) {
	launcher, _, store := newTestLauncher(t)
	if err := store.Create(Instance{Version: Version, Name: "bsb-demo-work-deadbeef", Box: "demo"}); err != nil {
		t.Fatal(err)
	}
	found, err := launcher.HasRef("deadbeef")
	if err != nil || !found {
		t.Fatalf("HasRef() = %v, %v", found, err)
	}
	found, err = launcher.HasRef("missing")
	if err != nil || found {
		t.Fatalf("HasRef(missing) = %v, %v", found, err)
	}
}

func TestValidateUpRequest(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*UpRequest)
		want   string
	}{
		{name: "missing revision", mutate: func(r *UpRequest) { r.Meta.Revision = "" }, want: "incomplete"},
		{name: "missing mounts", mutate: func(r *UpRequest) { r.Mounts = nil }, want: "incomplete"},
		{name: "project not mounted", mutate: func(r *UpRequest) { r.Mounts[0].Target = "/other" }, want: "project has no realized mount"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			launcher, executor, _ := newTestLauncher(t)
			request := testUpRequest("rev1")
			tc.mutate(&request)
			if _, err := launcher.Up(context.Background(), request); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Up() error = %v, want text %q", err, tc.want)
			}
			if len(executor.starts) != 0 {
				t.Fatal("Up() started processes for an invalid request")
			}
		})
	}
}

func TestFakeExecutorRecordsNoShell(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	for _, config := range executor.starts {
		if config.Name == "sh" || config.Name == "bash" {
			t.Fatalf("unexpected shell process: %s", config.Name)
		}
	}
	if len(executor.runs) == 0 {
		t.Fatal("no commands recorded")
	}
}

func TestUpCancellationCleansPersistedProcesses(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	ctx, cancel := context.WithCancel(context.Background())
	var persisted Instance
	executor.cancelErr = signalKillError(t)
	executor.runHook = func(config ProcessConfig) {
		if config.Name != "/ssh" || len(config.Args) == 0 || !strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			return
		}
		persisted, _ = store.Load(request.Name)
		cancel()
	}
	_, err := launcher.Up(ctx, request)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Up() error = %v, want context cancellation", err)
	}
	if persisted.Runner.PID == 0 || persisted.Store.PID == 0 || len(persisted.Mounts) != 1 || persisted.Mounts[0].Process.PID == 0 {
		t.Fatalf("state during boot has incomplete process refs: %+v", persisted)
	}
	if _, err := store.Load(request.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("state remains after cancellation cleanup: %v", err)
	}
	for pid, alive := range executor.alive {
		if alive {
			t.Errorf("process %d remains alive after cancellation", pid)
		}
	}
}

func TestUpRecreatesWhenDaemonDies(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	first, err := store.Load(request.Name)
	if err != nil {
		t.Fatal(err)
	}
	executor.alive[first.Mounts[0].Process.PID] = false
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if len(executor.starts) != 6 {
		t.Fatalf("Start() calls = %d, want 6 after daemon failure", len(executor.starts))
	}
	second, err := store.Load(request.Name)
	if err != nil {
		t.Fatal(err)
	}
	if second.Mounts[0].Process.PID == first.Mounts[0].Process.PID {
		t.Fatal("project process was not replaced")
	}
}

func TestDownRetainsStateWhenTerminationFails(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	running, err := store.Load(request.Name)
	if err != nil {
		t.Fatal(err)
	}
	launcher.Terminate = func(ref ProcessRef) error {
		if ref.PID == running.Runner.PID {
			return errors.New("termination denied")
		}
		executor.alive[ref.PID] = false
		return nil
	}
	if err := launcher.Down(context.Background(), request.Name); err == nil {
		t.Fatal("Down() unexpectedly succeeded")
	}
	if _, err := store.Load(request.Name); err != nil {
		t.Fatalf("state was deleted after failed termination: %v", err)
	}
	if !executor.alive[running.Runner.PID] {
		t.Fatal("test runner unexpectedly stopped")
	}
}

func TestEnterRejectsInvalidPersistedSpec(t *testing.T) {
	launcher, executor, store := newTestLauncher(t)
	s := testMicrovmSpec()
	s.Microvm = nil
	instance := Instance{
		Version:   Version,
		Name:      "bsb-demo-work-deadbeef",
		Box:       "demo",
		Spec:      s,
		Runner:    ProcessRef{PID: 9001},
		Store:     ProcessRef{PID: 9002},
		Workspace: ProcessRef{PID: 9003},
	}
	for _, ref := range []ProcessRef{instance.Runner, instance.Store, instance.Workspace} {
		executor.alive[ref.PID] = true
	}
	if err := store.Create(instance); err != nil {
		t.Fatal(err)
	}
	err := launcher.Enter(context.Background(), instance.Name, "/nix/store/bsb", false)
	if err == nil || !strings.Contains(err.Error(), "invalid instance state") {
		t.Fatalf("Enter() error = %v, want invalid instance state", err)
	}
}

func TestUpReadinessFailureRetriesAndReportsLastError(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	launcher.BootTimeout = 30 * time.Millisecond
	readinessErr := exec.Command("sh", "-c", "exit 1").Run()
	transportErr := exec.Command("sh", "-c", "exit 255").Run()
	readyCalls := 0
	var lastReadyErr error
	executor.runHook = func(config ProcessConfig) {
		if config.Name != "/ssh" || len(config.Args) == 0 || !strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			return
		}
		readyCalls++
		if readyCalls%2 == 1 {
			executor.sshReadyErr = readinessErr
		} else {
			executor.sshReadyErr = transportErr
		}
		lastReadyErr = executor.sshReadyErr
	}
	_, err := launcher.Up(context.Background(), testUpRequest("rev1"))
	if err == nil {
		t.Fatal("Up() unexpectedly succeeded")
	}
	if readyCalls < 2 {
		t.Fatalf("readiness calls = %d, want retries", readyCalls)
	}
	if lastReadyErr == readinessErr {
		for _, want := range []string{
			"timeout waiting for SSH readiness",
			"declared mounts must have their configured modes",
			"exit status 1",
		} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("Up() error = %v, want text %q", err, want)
			}
		}
	} else if lastReadyErr == transportErr {
		for _, want := range []string{"timeout waiting for SSH", "exit status 255"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("Up() error = %v, want text %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "declared mounts must have their configured modes") {
			t.Fatalf("transport failure was misclassified as guest readiness failure: %v", err)
		}
	} else {
		t.Fatalf("last readiness error = %v, want one of the probe errors", lastReadyErr)
	}
}

func TestUpSignalKilledProbeIsNotReadinessFailure(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	launcher.BootTimeout = 20 * time.Millisecond
	executor.sshReadyErr = signalKillError(t)
	_, err := launcher.Up(context.Background(), testUpRequest("rev1"))
	if err == nil || !strings.Contains(err.Error(), "timeout waiting for SSH") {
		t.Fatalf("Up() error = %v, want overall SSH timeout", err)
	}
	if strings.Contains(err.Error(), "declared mounts must have their configured modes") {
		t.Fatalf("signal-killed probe was misclassified as guest readiness failure: %v", err)
	}
}

func TestUpRunnerDeathDuringReadinessFailsImmediately(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	executor.sshReadyErr = errors.New("ssh unavailable")
	readyCalls := 0
	executor.runHook = func(config ProcessConfig) {
		if config.Name != "/ssh" || len(config.Args) == 0 || !strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			return
		}
		readyCalls++
		executor.alive[executor.nextPID] = false
	}
	_, err := launcher.Up(context.Background(), testUpRequest("rev1"))
	if err == nil || !strings.Contains(err.Error(), "runner exited before SSH became ready") {
		t.Fatalf("Up() error = %v, want runner death", err)
	}
	if readyCalls != 1 {
		t.Fatalf("readiness calls = %d, want 1", readyCalls)
	}
}

func TestUpProbeTimeoutRetries(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	launcher.SSHProbeTimeout = time.Millisecond
	launcher.BootTimeout = 20 * time.Millisecond
	launcher.RetryInterval = time.Millisecond
	executor.sshProbeBlock = true
	executor.sshProbeErr = signalKillError(t)
	_, err := launcher.Up(context.Background(), testUpRequest("rev1"))
	if err == nil || !strings.Contains(err.Error(), "timeout waiting for SSH") {
		t.Fatalf("Up() error = %v, want overall SSH timeout", err)
	}
	if strings.Contains(err.Error(), "declared mounts must have their configured modes") {
		t.Fatalf("probe timeout was misclassified as guest readiness failure: %v", err)
	}
	readyCalls := 0
	for _, config := range executor.runs {
		if config.Name == "/ssh" && len(config.Args) != 0 && strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			readyCalls++
		}
	}
	if readyCalls < 2 {
		t.Fatalf("readiness calls = %d, want retries", readyCalls)
	}
}

func TestUpRetriesSSHTransport255(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	transportErr := exec.Command("sh", "-c", "exit 255").Run()
	readyCalls := 0
	executor.runHook = func(config ProcessConfig) {
		if config.Name != "/ssh" || len(config.Args) == 0 || !strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			return
		}
		readyCalls++
		if readyCalls == 1 {
			executor.sshReadyErr = transportErr
		} else {
			executor.sshReadyErr = nil
		}
	}
	if _, err := launcher.Up(context.Background(), testUpRequest("rev1")); err != nil {
		t.Fatal(err)
	}
	if readyCalls != 2 {
		t.Fatalf("readiness calls = %d, want 2", readyCalls)
	}
}

func TestUpRetriesReadinessExit1(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	readinessErr := exec.Command("sh", "-c", "exit 1").Run()
	readyCalls := 0
	executor.runHook = func(config ProcessConfig) {
		if config.Name != "/ssh" || len(config.Args) == 0 || !strings.Contains(config.Args[len(config.Args)-1], "test -w") {
			return
		}
		readyCalls++
		if readyCalls == 1 {
			executor.sshReadyErr = readinessErr
		} else {
			executor.sshReadyErr = nil
		}
	}
	if _, err := launcher.Up(context.Background(), testUpRequest("rev1")); err != nil {
		t.Fatal(err)
	}
	if readyCalls != 2 {
		t.Fatalf("readiness calls = %d, want 2", readyCalls)
	}
}

func TestDefaultSSHProbeTiming(t *testing.T) {
	launcher, err := New(NewStore(t.TempDir()), newFakeExecutor())
	if err != nil {
		t.Fatal(err)
	}
	if launcher.RetryInterval != 2*time.Second {
		t.Fatalf("RetryInterval = %v, want 2s", launcher.RetryInterval)
	}
	if launcher.SSHProbeTimeout != 5*time.Second {
		t.Fatalf("SSHProbeTimeout = %v, want 5s", launcher.SSHProbeTimeout)
	}
}

func TestUpTimeoutIncludesSSHStderr(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	launcher.BootTimeout = 20 * time.Millisecond
	executor.sshReadyErr = exec.Command("sh", "-c", "exit 255").Run()
	executor.runHook = func(config ProcessConfig) {
		if config.Name == "/ssh" && config.Stderr != nil &&
			slices.Contains(config.Args, "LogLevel=DEBUG1") {
			_, _ = config.Stderr.Write([]byte("Not allowed at this time\n"))
		}
	}
	_, err := launcher.Up(context.Background(), testUpRequest("rev1"))
	if err == nil {
		t.Fatal("Up() unexpectedly succeeded")
	}
	for _, want := range []string{"exit status 255", "Not allowed at this time"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("Up() error = %v, want text %q", err, want)
		}
	}
}

func TestSSHConfigDefaultLogLevel(t *testing.T) {
	launcher, _, _ := newTestLauncher(t)
	instance := Instance{Spec: testMicrovmSpec(), Dir: "/state", Port: 22222}
	config, err := launcher.sshConfig(instance, "true", ExecOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(config.Args, "LogLevel=ERROR") {
		t.Fatalf("sshConfig() args = %q, want LogLevel=ERROR", config.Args)
	}
}

func TestExecMapsSignalExit(t *testing.T) {
	launcher, executor, _ := newTestLauncher(t)
	request := testUpRequest("rev1")
	if _, err := launcher.Up(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	executor.commandErr = signalKillError(t)
	err := launcher.Exec(context.Background(), request.Name, []string{"false"}, ExecOptions{})
	code, ok := ErrorCode(err)
	want := 128 + int(syscall.SIGKILL)
	if !ok || code != want {
		t.Fatalf("ErrorCode() = %d, %v; want %d (err %v)", code, ok, want, err)
	}
}
