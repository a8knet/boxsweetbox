package microvm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"bsb/internal/entrypoint"
	"bsb/internal/spec"
)

// Launcher owns microvm processes and their on-disk instance state.
type Launcher struct {
	Store           *Store
	Executor        Executor
	Stdin           io.Reader
	Stdout          io.Writer
	Stderr          io.Writer
	BootTimeout     time.Duration
	RetryInterval   time.Duration
	ShutdownTimeout time.Duration
	SSHProbeTimeout time.Duration
	AllocatePort    func() (int, error)
	Alive           func(ProcessRef) bool
	Terminate       func(ProcessRef) error
	Kill            func(ProcessRef) error
	SocketReady     func(string) bool
	PrepareMounts   func([]Mount) error
}

// New constructs a launcher with operating-system defaults.
func New(store *Store, executor Executor) (*Launcher, error) {
	if store == nil {
		return nil, errors.New("microvm: nil state store")
	}
	if executor == nil {
		executor = OSExecutor{}
	}
	return &Launcher{
		Store:           store,
		Executor:        executor,
		Stdin:           os.Stdin,
		Stdout:          os.Stdout,
		Stderr:          os.Stderr,
		BootTimeout:     90 * time.Second,
		RetryInterval:   2 * time.Second,
		ShutdownTimeout: 10 * time.Second,
		SSHProbeTimeout: 5 * time.Second,
		AllocatePort:    freePort,
		Alive:           Alive,
		Terminate:       Terminate,
		Kill:            Kill,
		SocketReady:     isSocket,
		PrepareMounts:   prepareMounts,
	}, nil
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func isSocket(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

func (l *Launcher) output() io.Writer {
	if l.Stdout != nil {
		return l.Stdout
	}
	return io.Discard
}

func (l *Launcher) errorOutput() io.Writer {
	if l.Stderr != nil {
		return l.Stderr
	}
	return io.Discard
}

func (l *Launcher) input() io.Reader {
	if l.Stdin != nil {
		return l.Stdin
	}
	return strings.NewReader("")
}

func (l *Launcher) startLogged(config ProcessConfig, dir, name string) (Process, error) {
	log, err := os.OpenFile(filepath.Join(dir, name+".log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("microvm: create %s log: %w", name, err)
	}
	config.Stdout = log
	config.Stderr = log
	process, startErr := l.Executor.Start(config)
	closeErr := log.Close()
	if startErr != nil {
		return nil, fmt.Errorf("microvm: start %s: %w", name, startErr)
	}
	if closeErr != nil {
		_ = process.Kill()
		select {
		case <-process.Done():
		case <-time.After(2 * time.Second):
		}
		return nil, fmt.Errorf("microvm: close %s log: %w", name, closeErr)
	}
	return process, nil
}

// Up creates or reuses an instance. A different revision requires an
// explicit recreate, matching the existing Podman reconciliation contract.
func (l *Launcher) Up(ctx context.Context, request UpRequest) (string, error) {
	if err := ValidateSpec(request.Spec); err != nil {
		return "", err
	}
	if request.Name == "" || request.Project == "" || request.Meta.Revision == "" || len(request.Mounts) == 0 {
		return "", errors.New("microvm: incomplete up request")
	}
	if err := validateMounts(request.Spec, request.Mounts); err != nil {
		return "", err
	}
	projectMounted := false
	for _, mount := range request.Mounts {
		if mount.Target == request.Project {
			projectMounted = true
			break
		}
	}
	if !projectMounted {
		return "", errors.New("microvm: project has no realized mount")
	}
	if err := validateEnvironment(request.Env); err != nil {
		return "", err
	}
	existing, loadErr := l.Store.Load(request.Name)
	hasExisting := loadErr == nil
	if hasExisting {
		if !request.Recreate {
			if err := ValidateSpec(existing.Spec); err != nil {
				return "", fmt.Errorf("microvm: invalid instance state: %w", err)
			}
		}
		if !request.Recreate && existing.Meta.Revision == request.Meta.Revision && l.Running(existing) {
			return request.Name, nil
		}
		if !request.Recreate && existing.Meta.Revision != request.Meta.Revision {
			return "", fmt.Errorf("microvm: instance %s has a different configuration; rerun with --recreate", request.Name)
		}
	} else if !errors.Is(loadErr, ErrNotFound) {
		return "", loadErr
	}

	plannedMounts := slices.Clone(request.Mounts)
	if err := l.PrepareMounts(plannedMounts); err != nil {
		return "", err
	}
	if hasExisting {
		if err := l.stopInstance(ctx, existing); err != nil {
			return "", err
		}
	}
	initial := Instance{
		Version: Version,
		Name:    request.Name,
		Box:     request.Box,
		Project: request.Project,
		Spec:    request.Spec,
		Meta:    request.Meta,
		Mounts:  plannedMounts,
		Env:     request.Env,
	}
	if err := l.Store.Create(initial); err != nil {
		return "", err
	}
	instance, err := l.start(ctx, initial)
	if err != nil {
		cleanupErr := l.stopInstance(context.WithoutCancel(ctx), instance)
		return "", errors.Join(err, cleanupErr)
	}
	if err := l.Store.Save(instance); err != nil {
		cleanupErr := l.stopInstance(context.WithoutCancel(ctx), instance)
		return "", errors.Join(err, cleanupErr)
	}
	return request.Name, nil
}

func (l *Launcher) start(ctx context.Context, instance Instance) (Instance, error) {
	dir, err := l.Store.Dir(instance.Name)
	if err != nil {
		return instance, err
	}
	instance.Dir = dir

	keyPath := filepath.Join(dir, "id_ed25519")
	keyCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = l.Executor.Run(keyCtx, ProcessConfig{
		Name: instance.Spec.Microvm.SSHKeygen,
		Args: []string{"-q", "-t", "ed25519", "-N", "", "-f", keyPath},
	})
	cancel()
	if err != nil {
		return instance, fmt.Errorf("microvm: generate SSH key: %w", err)
	}
	publicKey := keyPath + ".pub"
	if _, err := os.Stat(publicKey); err != nil {
		return instance, fmt.Errorf("microvm: read SSH public key: %w", err)
	}
	environmentPath := filepath.Join(dir, "environment")
	if err := writeEnvironmentFile(environmentPath, instance.Env); err != nil {
		return instance, fmt.Errorf("microvm: write environment credential: %w", err)
	}
	storeProcess, err := l.startLogged(l.daemonConfig(instance.Spec, dir, storeSocket, "/nix/store", true), dir, "store")
	if err != nil {
		return instance, err
	}
	instance.Store = NewProcessRef(storeProcess.PID())
	if err := l.Store.Save(instance); err != nil {
		return instance, err
	}
	if err := l.waitSocket(ctx, filepath.Join(dir, storeSocket), storeProcess); err != nil {
		return instance, err
	}

	for i := range instance.Mounts {
		mount := &instance.Mounts[i]
		socket := mountSocket(mount.Tag)
		process, err := l.startLogged(l.daemonConfig(instance.Spec, dir, socket, mount.Source, mount.Mode == "ro"), dir, mount.Tag)
		if err != nil {
			return instance, err
		}
		mount.Process = NewProcessRef(process.PID())
		if err := l.Store.Save(instance); err != nil {
			return instance, err
		}
		if err := l.waitSocket(ctx, filepath.Join(dir, socket), process); err != nil {
			return instance, err
		}
	}
	mountsPath := filepath.Join(dir, "mounts")
	if err := writeMountFile(mountsPath, instance.Mounts); err != nil {
		return instance, fmt.Errorf("microvm: write mount credential: %w", err)
	}

	port, err := l.AllocatePort()
	if err != nil {
		return instance, fmt.Errorf("microvm: allocate SSH port: %w", err)
	}
	instance.Port = port
	if err := l.Store.Save(instance); err != nil {
		return instance, err
	}

	runnerProcess, err := l.startLogged(ProcessConfig{
		Name: instance.Spec.Microvm.Runner,
		Args: runtimeArgs(instance, publicKey, environmentPath, mountsPath),
		Dir:  dir,
	}, dir, "runner")
	if err != nil {
		return instance, err
	}
	instance.Runner = NewProcessRef(runnerProcess.PID())
	if err := l.Store.Save(instance); err != nil {
		return instance, err
	}
	if err := l.waitSSH(ctx, instance, runnerProcess); err != nil {
		return instance, err
	}
	return instance, nil
}

func (l *Launcher) daemonConfig(s spec.Spec, dir, socket, source string, readOnly bool) ProcessConfig {
	args := []string{
		"--sandbox=" + sandboxMode(s),
		"--socket-path=" + filepath.Join(dir, socket),
		"--shared-dir=" + source,
		"--cache=auto",
		"--posix-acl",
		"--xattr",
	}
	if readOnly {
		args = append(args, "--readonly")
	}
	return ProcessConfig{Name: s.Microvm.Virtiofsd, Args: args, Dir: dir}
}

func runtimeArgs(instance Instance, publicKey, environmentPath, mountsPath string) []string {
	port := strconv.Itoa(instance.Port)
	var args []string
	for _, mount := range instance.Mounts {
		args = append(args,
			"-chardev", "socket,id="+mount.Tag+",path="+mountSocket(mount.Tag),
			"-device", "vhost-user-fs-pci,chardev="+mount.Tag+",tag="+mount.Tag,
		)
	}
	return append(args,
		"-netdev", "user,id="+networkID+",hostfwd=tcp:127.0.0.1:"+port+"-:22",
		"-device", "virtio-net-pci,netdev="+networkID+",mac="+networkMAC,
		"-fw_cfg", "name=opt/io.systemd.credentials/"+sshCredential+",file="+publicKey,
		"-fw_cfg", "name=opt/io.systemd.credentials/"+envCredential+",file="+environmentPath,
		"-fw_cfg", "name=opt/io.systemd.credentials/"+mountCredential+",file="+mountsPath,
	)
}

func (l *Launcher) waitSocket(ctx context.Context, path string, process Process) error {
	deadline := time.Now().Add(10 * time.Second)
	for {
		if l.SocketReady(path) {
			return nil
		}
		if !l.Alive(NewProcessRef(process.PID())) {
			return fmt.Errorf("microvm: process exited before creating %s", filepath.Base(path))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("microvm: timeout waiting for %s", filepath.Base(path))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func withSSHStderr(err error, stderr string) error {
	if stderr == "" {
		return err
	}
	return fmt.Errorf("%w (last SSH error: %s)", err, stderr)
}

func (l *Launcher) waitSSH(ctx context.Context, instance Instance, process Process) error {
	deadline := time.Now().Add(l.BootTimeout)
	lastSSHStderr := ""
	for {
		config, configErr := l.sshConfig(instance, readinessCommand(instance), ExecOptions{LogLevel: "DEBUG1"})
		if configErr != nil {
			return configErr
		}
		var stderr bytes.Buffer
		config.Stdout = io.Discard
		config.Stderr = &stderr
		config.Stdin = nil
		runCtx, cancel := context.WithTimeout(ctx, l.SSHProbeTimeout)
		err := l.Executor.Run(runCtx, config)
		probeErr := runCtx.Err()
		cancel()
		if err == nil {
			return nil
		}
		lastSSHStderr = strings.TrimSpace(stderr.String())
		if len(lastSSHStderr) > 4096 {
			lastSSHStderr = lastSSHStderr[len(lastSSHStderr)-4096:]
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !l.Alive(NewProcessRef(process.PID())) {
			return fmt.Errorf("microvm: runner exited before SSH became ready: %w", err)
		}
		if time.Now().After(deadline) {
			if probeErr != nil {
				err = probeErr
			}
			var exitErr *exec.ExitError
			if probeErr == nil && errors.As(err, &exitErr) {
				code := exitErr.ExitCode()
				if code > 0 && code != 255 {
					readinessErr := fmt.Errorf("microvm: timeout waiting for SSH readiness (declared mounts must have their configured modes and /nix/store must be readable): %w", err)
					return withSSHStderr(readinessErr, lastSSHStderr)
				}
			}
			timeoutErr := fmt.Errorf("microvm: timeout waiting for SSH: %w", err)
			return withSSHStderr(timeoutErr, lastSSHStderr)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(l.RetryInterval):
		}
	}
}

// Down resolves ref and removes the instance and all of its processes.
func (l *Launcher) Down(ctx context.Context, ref string) error {
	instance, err := l.Store.Find(ref)
	if err != nil {
		return err
	}
	return l.stopInstance(ctx, instance)
}

// Running reports whether all processes recorded for an instance are alive.
func (l *Launcher) Running(instance Instance) bool {
	if !l.Alive(instance.Runner) || !l.Alive(instance.Store) {
		return false
	}
	if len(instance.Mounts) == 0 && instance.Workspace.PID == 0 {
		return false
	}
	if instance.Workspace.PID != 0 && !l.Alive(instance.Workspace) {
		return false
	}
	for _, mount := range instance.Mounts {
		if !l.Alive(mount.Process) {
			return false
		}
	}
	return true
}

func (l *Launcher) stopInstance(ctx context.Context, instance Instance) error {
	var errs []error
	if l.Alive(instance.Runner) && instance.Spec.Microvm != nil && instance.Spec.Microvm.Shutdown != "" {
		shutdownCtx, cancel := context.WithTimeout(ctx, l.ShutdownTimeout)
		// Graceful shutdown is best-effort. The force cleanup below is
		// authoritative when ACPI or the guest userspace is unavailable.
		_ = l.Executor.Run(shutdownCtx, ProcessConfig{
			Name:   instance.Spec.Microvm.Shutdown,
			Dir:    instance.Dir,
			Stdout: l.errorOutput(),
			Stderr: l.errorOutput(),
		})
		cancel()
	}
	refs := []ProcessRef{instance.Runner}
	for i := len(instance.Mounts) - 1; i >= 0; i-- {
		refs = append(refs, instance.Mounts[i].Process)
	}
	refs = append(refs, instance.Workspace, instance.Store)
	for _, ref := range refs {
		if err := l.stopRef(ref); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) != 0 {
		return errors.Join(errs...)
	}
	return l.Store.Delete(instance.Name)
}

func (l *Launcher) waitExit(ref ProcessRef, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for l.Alive(ref) {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(25 * time.Millisecond)
	}
	return true
}

func (l *Launcher) stopRef(ref ProcessRef) error {
	if !l.Alive(ref) {
		return nil
	}
	if err := l.Terminate(ref); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	if l.waitExit(ref, 2*time.Second) {
		return nil
	}
	if err := l.Kill(ref); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	if !l.waitExit(ref, 2*time.Second) {
		return fmt.Errorf("microvm: process %d did not exit", ref.PID)
	}
	return nil
}

// List returns all microvm instances known to the store.
func (l *Launcher) List() ([]Instance, error) { return l.Store.List() }

// HasRef reports whether ref resolves to a microvm instance.
func (l *Launcher) HasRef(ref string) (bool, error) {
	_, err := l.Store.Find(ref)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// Enter opens the recorded shell through SSH.
func (l *Launcher) Enter(ctx context.Context, ref, self string, tty bool) error {
	instance, err := l.Store.Find(ref)
	if err != nil {
		return err
	}
	if !l.Running(instance) {
		return ErrNotRunning
	}
	if self == "" {
		return errors.New("microvm: empty launcher executable")
	}
	shell := instance.Meta.Shell
	if shell == "" {
		shell = entrypoint.DefaultShell
	}
	remote := remoteCommand(instance, []string{
		entrypoint.EnvName + "=" + entrypoint.EnvValue,
		self,
		entrypoint.Command,
		"--",
		shell,
	})
	return l.runSSH(ctx, instance, remote, ExecOptions{Interactive: true, TTY: tty})
}

// Exec runs argv through SSH without invoking a host-side shell.
func (l *Launcher) Exec(ctx context.Context, ref string, command []string, options ExecOptions) error {
	if len(command) == 0 {
		return errors.New("microvm: empty exec command")
	}
	instance, err := l.Store.Find(ref)
	if err != nil {
		return err
	}
	if !l.Running(instance) {
		return ErrNotRunning
	}
	return l.runSSH(ctx, instance, remoteCommand(instance, command), options)
}

func sshExitCode(exitErr *exec.ExitError) int {
	if code := exitErr.ExitCode(); code >= 0 {
		return code
	}
	if exitErr.ProcessState != nil {
		if status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
	}
	return 1
}

func (l *Launcher) runSSH(ctx context.Context, instance Instance, remote string, options ExecOptions) error {
	config, err := l.sshConfig(instance, remote, options)
	if err != nil {
		return err
	}
	err = l.Executor.Run(ctx, config)
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return ExitError{Code: sshExitCode(exitErr)}
	}
	return err
}

func (l *Launcher) sshConfig(instance Instance, remote string, options ExecOptions) (ProcessConfig, error) {
	if err := ValidateSpec(instance.Spec); err != nil {
		return ProcessConfig{}, fmt.Errorf("microvm: invalid instance state: %w", err)
	}
	logLevel := options.LogLevel
	if logLevel == "" {
		logLevel = "ERROR"
	}
	args := []string{
		"-i", filepath.Join(instance.Dir, "id_ed25519"),
		"-p", strconv.Itoa(instance.Port),
		"-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "UserKnownHostsFile=" + filepath.Join(instance.Dir, "known_hosts"),
		"-o", "LogLevel=" + logLevel,
		"-o", "ConnectTimeout=5",
	}
	if options.TTY {
		args = append(args, "-t")
	} else {
		args = append(args, "-T")
	}
	if !options.Interactive {
		args = append(args, "-n")
	}
	config := ProcessConfig{
		Name:   instance.Spec.Microvm.SSH,
		Stdout: l.output(),
		Stderr: l.errorOutput(),
	}
	args = append(args, instance.Spec.Microvm.User+"@127.0.0.1", remote)
	config.Args = args
	if options.Interactive {
		config.Stdin = l.input()
	}
	return config, nil
}

func guestProject(instance Instance) string {
	if len(instance.Mounts) == 0 && instance.Spec.Microvm != nil && instance.Spec.Microvm.Workspace != "" {
		return instance.Spec.Microvm.Workspace
	}
	return instance.Project
}

func remoteCommand(instance Instance, argv []string) string {
	var command strings.Builder
	command.WriteString("cd ")
	command.WriteString(shellQuote(guestProject(instance)))
	command.WriteString(" && exec ")
	command.WriteString(guestSystemPath)
	command.WriteString("/env")
	for _, arg := range argv {
		command.WriteByte(' ')
		command.WriteString(shellQuote(arg))
	}
	return command.String()
}

func readinessScript(mounts []Mount) string {
	var script strings.Builder
	script.WriteString(`check_mount() {
  target=$1
  mode=$2
  options=$(findmnt -n -o OPTIONS --mountpoint "$target") || return 1
  if [ "$mode" = ro ]; then
    case ",$options," in *,ro,*) return 0 ;; *) return 1 ;; esac
  fi
  case ",$options," in *,ro,*) return 1 ;; esac
  test -w "$target"
}
test -r /nix/store`)
	for _, mount := range mounts {
		script.WriteString(" && check_mount ")
		script.WriteString(shellQuote(mount.Target))
		script.WriteByte(' ')
		script.WriteString(shellQuote(mount.Mode))
	}
	return script.String()
}

func readinessCommand(instance Instance) string {
	mounts := instance.Mounts
	if len(mounts) == 0 && instance.Spec.Microvm != nil && instance.Spec.Microvm.Workspace != "" {
		mounts = []Mount{{Target: instance.Spec.Microvm.Workspace, Mode: "rw"}}
	}
	return remoteCommand(instance, []string{"/bin/sh", "-c", readinessScript(mounts)})
}
