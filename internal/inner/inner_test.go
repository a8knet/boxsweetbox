package inner

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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

	path, argv, env, err := prepare()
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
		filepath.Join(home, ".cache", "fish"),
		filepath.Join(home, ".local", "share", "fish"),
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

	_, _, env, err := prepare()
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "XDG_CONFIG_HOME=") && kv != "XDG_CONFIG_HOME="+custom {
			t.Errorf("existing XDG_CONFIG_HOME was overridden: %q", kv)
		}
	}
}

func TestPrepareNoFish(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("PATH", t.TempDir())
	if _, _, _, err := prepare(); err == nil {
		t.Error("expected an error when fish is not on PATH")
	}
}
