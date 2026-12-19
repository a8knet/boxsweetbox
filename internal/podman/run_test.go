package podman

import (
	"errors"
	"os/exec"
	"testing"
)

func TestExitCode(t *testing.T) {
	if got := exitCode(nil); got != 0 {
		t.Errorf("exitCode(nil) = %d, want 0", got)
	}
	if got := exitCode(exec.Command("sh", "-c", "exit 3").Run()); got != 3 {
		t.Errorf("exitCode(exit 3) = %d, want 3", got)
	}
	if got := exitCode(exec.Command("sh", "-c", "exit 0").Run()); got != 0 {
		t.Errorf("exitCode(exit 0) = %d, want 0", got)
	}
	if got := exitCode(errors.New("boom")); got != 1 {
		t.Errorf("exitCode(boom) = %d, want 1", got)
	}
}
