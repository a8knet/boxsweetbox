package microvm

import (
	"encoding/json"
	"strings"
	"testing"

	"bsb/internal/spec"
)

func testMicrovmSpec() spec.Spec {
	return spec.Spec{
		AppName:     "demo",
		Backend:     "microvm",
		SandboxPath: "/nix/store/tools/bin",
		Shell:       "/nix/store/bash/bin/bash",
		EnvPass:     []string{"PATH", "HOME", "BSB_APP"},
		Microvm: &spec.MicrovmSpec{
			Runner:    "/runner",
			Shutdown:  "/shutdown",
			Virtiofsd: "/virtiofsd",
			SSH:       "/ssh",
			SSHKeygen: "/ssh-keygen",
			User:      "user",
		},
	}
}

func TestSpecBackendDefaultsAndJSONCompatibility(t *testing.T) {
	legacy := spec.Spec{AppName: "legacy"}
	if got := legacy.BackendName(); got != "podman" {
		t.Fatalf("BackendName() = %q, want podman", got)
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "backend") || strings.Contains(string(data), "microvm") {
		t.Fatalf("legacy JSON gained microvm fields: %s", data)
	}
	if got := testMicrovmSpec().BackendName(); got != "microvm" {
		t.Fatalf("BackendName() = %q, want microvm", got)
	}
}

func TestInstanceJSONLegacyWorkspaceCompatibility(t *testing.T) {
	data, err := json.Marshal(Instance{Version: Version, Name: "box", Box: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"workspace"`) {
		t.Fatalf("new instance JSON contains an empty legacy workspace: %s", data)
	}
	legacy := []byte(`{"version":1,"name":"box","box":"demo","workspace":{"pid":42}}`)
	var instance Instance
	if err := json.Unmarshal(legacy, &instance); err != nil {
		t.Fatal(err)
	}
	if instance.Workspace.PID != 42 {
		t.Fatalf("legacy workspace PID = %d, want 42", instance.Workspace.PID)
	}
}

func TestValidateSpec(t *testing.T) {
	valid := testMicrovmSpec()
	if err := ValidateSpec(valid); err != nil {
		t.Fatalf("ValidateSpec(valid): %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*spec.Spec)
		want   string
	}{
		{name: "missing microvm", mutate: func(s *spec.Spec) { s.Microvm = nil }, want: "missing microvm spec"},
		{name: "missing runner", mutate: func(s *spec.Spec) { s.Microvm.Runner = "" }, want: "missing runner"},
		{name: "invalid user", mutate: func(s *spec.Spec) { s.Microvm.User = "-oProxyCommand" }, want: "invalid guest user"},
		{name: "relative workspace", mutate: func(s *spec.Spec) { s.Microvm.Workspace = "workspace" }, want: "invalid guest workspace"},
		{name: "root workspace", mutate: func(s *spec.Spec) { s.Microvm.Workspace = "/" }, want: "invalid guest workspace"},
		{name: "missing shell", mutate: func(s *spec.Spec) { s.Shell = "" }, want: "missing guest shell"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := testMicrovmSpec()
			tc.mutate(&s)
			err := ValidateSpec(s)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ValidateSpec() error = %v, want text %q", err, tc.want)
			}
		})
	}
}

func TestSandboxModeDefaultsToNamespace(t *testing.T) {
	s := testMicrovmSpec()
	if got := sandboxMode(s); got != "namespace" {
		t.Fatalf("sandboxMode() = %q, want namespace", got)
	}
	s.Microvm.VirtiofsdSandbox = "none"
	if got := sandboxMode(s); got != "none" {
		t.Fatalf("sandboxMode() = %q, want none", got)
	}
}

func TestErrorCodeRejectsInvalidStatus(t *testing.T) {
	for _, code := range []int{-1, 256} {
		if _, ok := ErrorCode(ExitError{Code: code}); ok {
			t.Errorf("ErrorCode(%d) unexpectedly succeeded", code)
		}
	}
}
