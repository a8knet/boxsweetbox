// Package inner implements the in-container entry point (--inner): the
// binary re-executes itself inside the sandbox through the /nix bind.
package inner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// Run prepares the container environment and replaces the process with the
// interactive shell. The sandbox tools are already on PATH: the launcher
// bakes sandboxPath into the container PATH at run time.
func Run() error {
	syscall.Umask(0o077)
	path, argv, env, err := prepare()
	if err != nil {
		return err
	}
	return syscall.Exec(path, argv, env)
}

// prepare applies the environment setup and returns the shell path, argv
// and environment for the exec. The box env file is already passed as
// explicit -e entries by the launcher, so it is not sourced here.
func prepare() (string, []string, []string, error) {
	home := os.Getenv("HOME")
	if dir := os.Getenv("XDG_RUNTIME_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", nil, nil, fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}
	// XDG base dirs must resolve to writable paths inside the container;
	// fish and anything else reading them depend on these
	setDefault("XDG_CACHE_HOME", filepath.Join(home, ".cache"))
	setDefault("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	setDefault("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	setDefault("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	for _, dir := range []string{
		filepath.Join(os.Getenv("XDG_CACHE_HOME"), "fish"),
		filepath.Join(os.Getenv("XDG_DATA_HOME"), "fish"),
		os.Getenv("XDG_CONFIG_HOME"),
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", nil, nil, fmt.Errorf("mkdir %s: %w", dir, err)
		}
	}

	shell, err := exec.LookPath("fish")
	if err != nil {
		return "", nil, nil, fmt.Errorf("fish: %w", err)
	}
	return shell, []string{"fish"}, os.Environ(), nil
}

func setDefault(key, value string) {
	if os.Getenv(key) == "" {
		os.Setenv(key, value)
	}
}
