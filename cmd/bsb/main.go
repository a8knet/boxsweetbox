package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
)

// prog is the binary name, used as the command tree root and in diagnostics.
const prog = "bsb"

// version is printed by --version. Dev builds show "dev"; the nix package
// injects its own version via -ldflags -X.
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:]))
}

// exitError carries a process exit code through RunE: the failing command
// already reported itself (e.g. podman printed its own error), so neither
// run nor the error handler prints it again.
type exitError struct{ code int }

func (e exitError) Error() string { return fmt.Sprintf("exit status %d", e.code) }

// exitCodeErr wraps a command exit code as an error for RunE; 0 becomes nil.
func exitCodeErr(code int) error {
	if code == 0 {
		return nil
	}
	return exitError{code}
}

// execute runs the command tree through fang: styled, width-capped help
// and errors with color profile detection, plus --version. Completions
// stay cobra's built-in command (fang's default keeps it), which
// nix/package.nix postInstall invokes at build time. Body text uses the
// terminal default foreground instead of a detected light/dark color.
func execute(root *cobra.Command) error {
	return fang.Execute(context.Background(), root,
		fang.WithVersion(version),
		fang.WithErrorHandler(errorHandler),
		fang.WithColorSchemeFunc(colorScheme),
	)
}

// TODO: Revisit the fang OSC 11/DA1 probe; upstream tracking:
// https://github.com/charmbracelet/fang/issues/104
func colorScheme(c lipgloss.LightDarkFunc) fang.ColorScheme {
	scheme := fang.AnsiColorScheme(c)
	scheme.Base = lipgloss.NoColor{}
	scheme.Description = lipgloss.NoColor{}
	scheme.Argument = lipgloss.NoColor{}
	scheme.Comment = lipgloss.NoColor{}
	return scheme
}

// errorHandler lets fang print errors, except exitError: those commands
// already reported themselves.
func errorHandler(w io.Writer, styles fang.Styles, err error) {
	var ee exitError
	if errors.As(err, &ee) {
		return
	}
	fang.DefaultErrorHandler(w, styles, err)
}

// run builds the command tree, executes it and maps the outcome to a
// process exit code: 0 success, 1 runtime error, 2 usage error; exitError
// codes (podman failures) pass through. Errors are printed by fang's
// error handler.
func run(args []string) int {
	root := newRootCmd()
	root.SetArgs(args)
	return exitCode(execute(root))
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
