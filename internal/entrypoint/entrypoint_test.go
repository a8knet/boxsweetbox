package entrypoint

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAuthorize(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		wantErr bool
		wantEnv string
	}{
		{name: "missing", value: "", wantErr: true, wantEnv: ""},
		{name: "wrong", value: "0", wantErr: true, wantEnv: "0"},
		{name: "valid", value: EnvValue, wantEnv: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(EnvName, tc.value)
			err := authorize()
			if tc.wantErr {
				if !errors.Is(err, errMissingMarker) {
					t.Fatalf("authorize() error = %v, want errMissingMarker", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if got := os.Getenv(EnvName); got != tc.wantEnv {
				t.Errorf("%s after authorize = %q, want %q", EnvName, got, tc.wantEnv)
			}
		})
	}
}

func TestRunRejectsDirectInvocation(t *testing.T) {
	home := t.TempDir()
	runtimeDir := filepath.Join(home, "runtime")
	t.Setenv(EnvName, "")
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	for _, key := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(key, filepath.Join(home, key))
	}
	if err := Run(""); !errors.Is(err, errMissingMarker) {
		t.Fatalf("Run error = %v, want errMissingMarker", err)
	}
	if _, err := os.Stat(runtimeDir); !os.IsNotExist(err) {
		t.Errorf("direct invocation created runtime dir or returned an unexpected stat error: %v", err)
	}
}

func TestPrepare(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	bin := filepath.Join(dir, "bin")
	sandbox := filepath.Join(dir, "sandbox", "bin")
	for _, d := range []string{home, bin, sandbox} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	fish := filepath.Join(bin, "fish")
	if err := os.WriteFile(fish, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))
	for _, k := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}

	path, argv, env, err := prepare("fish")
	if err != nil {
		t.Fatal(err)
	}
	if path != fish {
		t.Errorf("shell path = %q, want %q", path, fish)
	}
	if !slices.Equal(argv, []string{"fish"}) {
		t.Errorf("argv = %q", argv)
	}
	get := func(k string) string {
		for _, kv := range env {
			if strings.HasPrefix(kv, k+"=") {
				return strings.TrimPrefix(kv, k+"=")
			}
		}
		return ""
	}
	if got := get("XDG_CONFIG_HOME"); got != filepath.Join(home, ".config") {
		t.Errorf("XDG_CONFIG_HOME = %q", got)
	}
	if got := get("XDG_CACHE_HOME"); got != filepath.Join(home, ".cache") {
		t.Errorf("XDG_CACHE_HOME = %q", got)
	}
	if got := get("XDG_DATA_HOME"); got != filepath.Join(home, ".local", "share") {
		t.Errorf("XDG_DATA_HOME = %q", got)
	}
	if got := get("XDG_STATE_HOME"); got != filepath.Join(home, ".local", "state") {
		t.Errorf("XDG_STATE_HOME = %q", got)
	}
	if got := get("PATH"); got != bin {
		t.Errorf("PATH = %q, want unchanged (sandboxPath is baked in at run time)", got)
	}
	for _, d := range []string{
		filepath.Join(dir, "run"),
		filepath.Join(home, ".config"),
	} {
		if _, err := os.Stat(d); err != nil {
			t.Errorf("expected dir %s: %v", d, err)
		}
	}
}

func TestPrepareKeepsExistingXDG(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_RUNTIME_DIR", "")
	custom := filepath.Join(dir, "custom")
	t.Setenv("XDG_CONFIG_HOME", custom)
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "fish"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	_, _, env, err := prepare("fish")
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "XDG_CONFIG_HOME=") && kv != "XDG_CONFIG_HOME="+custom {
			t.Errorf("existing XDG_CONFIG_HOME was overridden: %q", kv)
		}
	}
}

func TestPrepareMissingShell(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("PATH", t.TempDir())
	if _, _, _, err := prepare("fish"); err == nil {
		t.Error("expected an error when fish is not on PATH")
	} else if !strings.Contains(err.Error(), "fish") {
		t.Errorf("error = %q, want it to name the missing shell", err)
	}
}

func TestPrepareDefaultsToBash(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{home, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bash := filepath.Join(bin, "bash")
	if err := os.WriteFile(bash, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("SHELL", "/host/fish")
	for _, k := range []string{"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}

	path, argv, env, err := prepare("")
	if err != nil {
		t.Fatal(err)
	}
	if path != bash {
		t.Errorf("shell path = %q, want %q", path, bash)
	}
	if !slices.Equal(argv, []string{"bash"}) {
		t.Errorf("argv = %q, want bash", argv)
	}
	var shellEnv []string
	for _, kv := range env {
		if strings.HasPrefix(kv, "SHELL=") {
			shellEnv = append(shellEnv, kv)
		}
	}
	if !slices.Equal(shellEnv, []string{"SHELL=" + bash}) {
		t.Errorf("SHELL entries = %q, want only %q", shellEnv, "SHELL="+bash)
	}
}

func TestPrepareAbsoluteShellPath(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{home, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	zsh := filepath.Join(bin, "zsh")
	if err := os.WriteFile(zsh, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "")

	path, argv, env, err := prepare(zsh)
	if err != nil {
		t.Fatal(err)
	}
	if path != zsh {
		t.Errorf("shell path = %q, want %q", path, zsh)
	}
	if !slices.Equal(argv, []string{zsh}) {
		t.Errorf("argv = %q, want the absolute path", argv)
	}
	if !slices.Contains(env, "SHELL="+zsh) {
		t.Errorf("environment does not contain SHELL=%s", zsh)
	}
}
