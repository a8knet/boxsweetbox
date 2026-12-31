// Package microvm implements the Linux/amd64-only microvm box backend.
package microvm

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"bsb/internal/meta"
	"bsb/internal/spec"
)

const (
	// Version is the on-disk instance state schema version.
	Version = 1

	storeSocket     = "store.sock"
	networkID       = "bsbnet"
	networkMAC      = "52:54:00:12:34:56"
	sshCredential   = "bsb_ssh_pub"
	envCredential   = "bsb_env"
	mountCredential = "bsb_mounts"
)

var (
	// ErrNotFound indicates that no owned microvm instance matches a ref.
	ErrNotFound = errors.New("microvm: instance not found")
	// ErrAmbiguous indicates that a ref matches more than one instance.
	ErrAmbiguous = errors.New("microvm: ambiguous ref")
	// ErrNotRunning indicates that the selected instance is not alive.
	ErrNotRunning = errors.New("microvm: instance is not running")
)

// ProcessRef identifies a process across CLI invocations. Start is the
// Linux /proc start-time value when available, which protects against PID
// reuse when a stale state file is removed.
type ProcessRef struct {
	PID   int    `json:"pid"`
	Start string `json:"start,omitempty"`
}

// Instance is the persistent state of one running microvm box. Env can
// contain secrets, so Store writes it only with mode 0600.
type Instance struct {
	Version   int        `json:"version"`
	Name      string     `json:"name"`
	Box       string     `json:"box"`
	Project   string     `json:"project"`
	Spec      spec.Spec  `json:"spec"`
	Meta      meta.Meta  `json:"meta"`
	Env       []string   `json:"env"`
	Port      int        `json:"port"`
	Runner    ProcessRef `json:"runner"`
	Store     ProcessRef `json:"store"`
	Mounts    []Mount    `json:"mounts,omitempty"`
	Workspace ProcessRef `json:"workspace,omitzero"`
	Dir       string     `json:"-"`
}

// UpRequest contains the already-resolved configuration for one instance.
type UpRequest struct {
	Box      string
	Name     string
	Project  string
	Spec     spec.Spec
	Meta     meta.Meta
	Mounts   []Mount
	Env      []string
	Recreate bool
}

// ExecOptions controls stdio and TTY allocation for an SSH command.
// An empty LogLevel selects ERROR.
type ExecOptions struct {
	Interactive bool
	TTY         bool
	LogLevel    string
}

// ExitError preserves a remote command's exit status for the CLI boundary.
type ExitError struct {
	Code int
}

func (e ExitError) Error() string {
	return fmt.Sprintf("microvm command exited with status %d", e.Code)
}

// ErrorCode extracts a remote command status from err.
func ErrorCode(err error) (int, bool) {
	var exitErr ExitError
	if errors.As(err, &exitErr) && exitErr.Code >= 0 && exitErr.Code <= 255 {
		return exitErr.Code, true
	}
	return 0, false
}

var userPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

// ValidateSpec rejects incomplete or unsafe microvm configurations before
// any process or filesystem mutation is attempted.
func ValidateSpec(s spec.Spec) error {
	if s.BackendName() != "microvm" {
		return fmt.Errorf("microvm: box backend is %q", s.BackendName())
	}
	if s.Microvm == nil {
		return errors.New("microvm: missing microvm spec")
	}
	required := []struct {
		name  string
		value string
	}{
		{name: "runner", value: s.Microvm.Runner},
		{name: "shutdown", value: s.Microvm.Shutdown},
		{name: "virtiofsd", value: s.Microvm.Virtiofsd},
		{name: "ssh", value: s.Microvm.SSH},
		{name: "sshKeygen", value: s.Microvm.SSHKeygen},
		{name: "user", value: s.Microvm.User},
	}
	for _, field := range required {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("microvm: missing %s", field.name)
		}
	}
	if !userPattern.MatchString(s.Microvm.User) {
		return fmt.Errorf("microvm: invalid guest user %q", s.Microvm.User)
	}
	if workspace := s.Microvm.Workspace; workspace != "" {
		if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace || workspace == "/" {
			return fmt.Errorf("microvm: invalid guest workspace %q", workspace)
		}
	}
	if s.Shell == "" {
		return errors.New("microvm: missing guest shell")
	}
	return nil
}

func sandboxMode(s spec.Spec) string {
	if s.Microvm.VirtiofsdSandbox == "" {
		return "namespace"
	}
	return s.Microvm.VirtiofsdSandbox
}
