package podman

import "os/exec"

func Command(args ...string) *exec.Cmd {
	return exec.Command("podman", args...)
}
