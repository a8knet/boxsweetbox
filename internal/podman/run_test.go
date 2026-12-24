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

func TestIsContainerMissing(t *testing.T) {
	if err := exec.Command("sh", "-c", "exit 1").Run(); !IsContainerMissing(err) {
		t.Errorf("IsContainerMissing(exit 1) = false, want true")
	}
	if err := exec.Command("sh", "-c", "exit 125").Run(); IsContainerMissing(err) {
		t.Errorf("IsContainerMissing(exit 125) = true, want false")
	}
	if IsContainerMissing(errors.New("boom")) {
		t.Errorf("IsContainerMissing(boom) = true, want false")
	}
	if IsContainerMissing(nil) {
		t.Errorf("IsContainerMissing(nil) = true, want false")
	}
}
