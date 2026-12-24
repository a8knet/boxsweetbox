package podman

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// exitCode maps a command error to a process exit code: the command's own
// code when it ran, 1 otherwise.
func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}

// RunExit runs podman with args and stdio wired through, returning the exit
// code (the caller's process should exit with it).
func RunExit(args ...string) int {
	cmd := Command(args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		code := exitCode(err)
		if code == 1 && !errors.As(err, new(*exec.ExitError)) {
			fmt.Fprintln(os.Stderr, "podman:", err)
		}
		return code
	}
	return 0
}

// Query runs a read-only podman command and returns its trimmed stdout.
func Query(args ...string) (string, error) {
	out, err := Command(args...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// ExitCode maps a command error to a process exit code: the command's own
// code when it ran, 1 otherwise.
func ExitCode(err error) int {
	return exitCode(err)
}

// IsContainerMissing reports whether container exists returned its documented
// missing-container exit code 1. Storage failures and execution errors do not
// count as missing.
func IsContainerMissing(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 1
}

// RunSilent runs podman with args, discarding output, and returns the exit
// code.
func RunSilent(args ...string) int {
	return exitCode(Command(args...).Run())
}

// LoadImage streams the image tarball from the stream command into
// "podman load", returning the exit code.
func LoadImage(stream string) int {
	streamCmd := exec.Command(stream)
	loadCmd := Command(LoadArgs()...)
	pipe, err := streamCmd.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, "podman:", err)
		return 1
	}
	loadCmd.Stdin = pipe
	// stdout carries only the loaded image ID, noise for the caller;
	// stderr keeps load errors visible
	loadCmd.Stdout, loadCmd.Stderr = io.Discard, os.Stderr
	if err := loadCmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "podman:", err)
		return 1
	}
	if err := streamCmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "podman:", err)
		_ = loadCmd.Wait()
		return 1
	}
	streamErr := streamCmd.Wait()
	loadErr := loadCmd.Wait()
	if code := exitCode(loadErr); code != 0 {
		return code
	}
	return exitCode(streamErr)
}
