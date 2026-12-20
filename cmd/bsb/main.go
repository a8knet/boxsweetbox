package main

import (
	"errors"
	"fmt"
	"os"
)

// prog is the binary name, used as the command tree root and in diagnostics.
const prog = "bsb"

func main() {
	os.Exit(run(os.Args[1:]))
}

// exitError carries a process exit code through RunE: the failing command
// already reported itself (e.g. podman printed its own error), so run does
// not print it again.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// exitCodeErr wraps a command exit code as an error for RunE; 0 becomes nil.
func exitCodeErr(code int) error {
	if code == 0 {
		return nil
	}
	return exitError{code}
}

// run builds the command tree, executes it and maps the outcome to a process
// exit code: 0 success, 1 runtime error, 2 usage error; exitError codes
// (podman failures) pass through.
func run(args []string) int {
	root := newRootCmd()
	root.SetArgs(args)
	err := root.Execute()
	if err != nil {
		var ee exitError
		if !errors.As(err, &ee) {
			fmt.Fprintln(os.Stderr, prog+":", err)
		}
	}
	return exitCode(err)
}

// exitCode maps an execution error to a process exit code.
func exitCode(err error) int {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		return 2
	default:
		var ee exitError
		if errors.As(err, &ee) {
			return ee.code
		}
		return 1
	}
}
