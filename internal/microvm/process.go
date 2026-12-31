package microvm

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
)

// ProcessConfig describes one external process without invoking a shell.
type ProcessConfig struct {
	Name   string
	Args   []string
	Dir    string
	Env    []string
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// Process is a started operating-system process.
type Process interface {
	PID() int
	Done() <-chan error
	Kill() error
}

// Executor starts long-running processes and runs bounded commands. The
// fake executor in tests implements the same boundary.
type Executor interface {
	Start(ProcessConfig) (Process, error)
	Run(context.Context, ProcessConfig) error
}

// OSExecutor executes processes directly with os/exec.
type OSExecutor struct{}

type osProcess struct {
	cmd  *exec.Cmd
	done chan error
}

func (p *osProcess) PID() int           { return p.cmd.Process.Pid }
func (p *osProcess) Done() <-chan error { return p.done }
func (p *osProcess) Kill() error        { return p.cmd.Process.Kill() }

func command(config ProcessConfig, ctx context.Context) *exec.Cmd {
	var cmd *exec.Cmd
	if ctx == nil {
		cmd = exec.Command(config.Name, config.Args...)
	} else {
		cmd = exec.CommandContext(ctx, config.Name, config.Args...)
	}
	cmd.Dir = config.Dir
	cmd.Env = config.Env
	cmd.Stdin = config.Stdin
	cmd.Stdout = config.Stdout
	cmd.Stderr = config.Stderr
	return cmd
}

func (OSExecutor) Start(config ProcessConfig) (Process, error) {
	cmd := command(config, nil)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	process := &osProcess{cmd: cmd, done: make(chan error, 1)}
	go func() { process.done <- cmd.Wait() }()
	return process, nil
}

func (OSExecutor) Run(ctx context.Context, config ProcessConfig) error {
	return command(config, ctx).Run()
}

// NewProcessRef captures the identity of a started process.
func NewProcessRef(pid int) ProcessRef {
	return ProcessRef{PID: pid, Start: processStart(pid)}
}

// Alive reports whether ref still identifies the same live process.
func Alive(ref ProcessRef) bool {
	if ref.PID <= 0 {
		return false
	}
	if ref.Start != "" && processStart(ref.PID) != ref.Start {
		return false
	}
	process, err := os.FindProcess(ref.PID)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Terminate sends SIGTERM to a process if its identity still matches.
func Terminate(ref ProcessRef) error {
	if !Alive(ref) {
		return os.ErrProcessDone
	}
	process, err := os.FindProcess(ref.PID)
	if err != nil {
		return err
	}
	return process.Signal(syscall.SIGTERM)
}

// Kill sends SIGKILL to a process if its identity still matches.
func Kill(ref ProcessRef) error {
	if !Alive(ref) {
		return os.ErrProcessDone
	}
	process, err := os.FindProcess(ref.PID)
	if err != nil {
		return err
	}
	return process.Kill()
}
