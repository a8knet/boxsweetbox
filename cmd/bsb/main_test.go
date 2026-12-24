package main

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"bsb/internal/spec"
)

// TestMain pins fang's render width (read once per process from this env)
// so help output tests are deterministic, and disables color so output
// comparisons see plain text.
func TestMain(m *testing.M) {
	if err := os.Setenv("__FANG_TEST_WIDTH", "100"); err != nil {
		panic(err)
	}
	if err := os.Setenv("NO_COLOR", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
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

func TestExitCode(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"success", nil, 0},
		{"usage sentinel", errUsage, 2},
		{"wrapped usage", usageError{errors.New("unknown command")}, 2},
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
