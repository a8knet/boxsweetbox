package main

import (
	"errors"
	"os"
	"testing"

	"bsb/internal/spec"
)

// TestMain pins fang's render width (read once per process from this env)
// so help output tests are deterministic, and disables color so output
// comparisons see plain text.
func TestMain(m *testing.M) {
	os.Setenv("__FANG_TEST_WIDTH", "100")
	os.Setenv("NO_COLOR", "1")
	os.Exit(m.Run())
}

// Helpers podman spawns inherit the podman process env, not the container
// -e env, so APP_NAME must be in the launcher's own env to reach them.
func TestExportAppName(t *testing.T) {
	t.Setenv("APP_NAME", "stale")
	exportAppName(spec.Spec{AppName: "opencode"})
	if got := os.Getenv("APP_NAME"); got != "opencode" {
		t.Fatalf("APP_NAME = %q, want %q", got, "opencode")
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
		{"podman exit code", exitError{3}, 3},
		{"runtime error", errors.New("boom"), 1},
	}
	for _, tc := range cases {
		if got := exitCode(tc.err); got != tc.want {
			t.Errorf("%s: exitCode(%v) = %d, want %d", tc.name, tc.err, got, tc.want)
		}
	}
}
