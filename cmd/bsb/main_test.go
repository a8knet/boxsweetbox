package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"charm.land/fang/v2"

	"bsb/internal/naming"
	"bsb/internal/spec"
)

// TestMain pins fang's render width (read once per process from this env),
// disables color, and keeps command tests away from real user state.
func TestMain(m *testing.M) {
	if err := os.Setenv("__FANG_TEST_WIDTH", "100"); err != nil {
		panic(err)
	}
	if err := os.Setenv("NO_COLOR", "1"); err != nil {
		panic(err)
	}
	root, err := os.MkdirTemp("", "bsb-test-")
	if err != nil {
		panic(err)
	}
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.Mkdir(runtimeDir, 0o700); err != nil {
		panic(err)
	}
	oldRuntime, hadRuntime := os.LookupEnv("XDG_RUNTIME_DIR")
	oldHome, hadHome := os.LookupEnv("HOME")
	if err := os.Setenv("XDG_RUNTIME_DIR", runtimeDir); err != nil {
		panic(err)
	}
	if err := os.Setenv("HOME", root); err != nil {
		panic(err)
	}
	code := m.Run()
	restore := func(key, value string, present bool) {
		var err error
		if present {
			err = os.Setenv(key, value)
		} else {
			err = os.Unsetenv(key)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "restore %s: %v\n", key, err)
		}
	}
	restore("XDG_RUNTIME_DIR", oldRuntime, hadRuntime)
	restore("HOME", oldHome, hadHome)
	if err := os.RemoveAll(root); err != nil {
		fmt.Fprintf(os.Stderr, "remove test state: %v\n", err)
	}
	os.Exit(code)
}

// Helpers podman spawns inherit the podman process env, not the container
// -e env, so BSB_APP must be in the launcher's own env to reach them.
func TestExportAppName(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		t.Setenv("BSB_APP", "stale")
		if err := exportAppName(spec.Spec{AppName: "opencode"}); err != nil {
			t.Fatal(err)
		}
		if got := os.Getenv("BSB_APP"); got != "opencode" {
			t.Fatalf("BSB_APP = %q, want %q", got, "opencode")
		}
	})
	t.Run("invalid value", func(t *testing.T) {
		if err := exportAppName(spec.Spec{AppName: "bad\x00value"}); err == nil {
			t.Fatal("exportAppName() error = nil, want invalid environment value error")
		}
	})
}

func TestErrorHandler(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "already reported", err: exitError{3}},
		{name: "wrapped already reported", err: fmt.Errorf("run: %w", exitError{3})},
		{name: "ordinary error", err: errors.New("boom"), want: "\nboom.\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			errorHandler(&out, fang.Styles{}, tc.err)
			if out.String() != tc.want {
				t.Errorf("errorHandler() output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}

func TestExitCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"success", nil, 0},
		{"usage sentinel", errUsage, 2},
		{"wrapped usage", usageError{errors.New("unknown command")}, 2},
		{"naming usage sentinel", naming.ErrUsage, 2},
		{"wrapped naming usage", fmt.Errorf("resolve: %w", naming.ErrUsage), 2},
		{"podman exit code", exitError{3}, 3},
		{"wrapped podman exit code", fmt.Errorf("run: %w", exitError{3}), 3},
		{"runtime error", errors.New("boom"), 1},
	}
	for _, tc := range cases {
		if got := exitCode(tc.err); got != tc.want {
			t.Errorf("%s: exitCode(%v) = %d, want %d", tc.name, tc.err, got, tc.want)
		}
	}
}
