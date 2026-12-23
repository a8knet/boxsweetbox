// Package nix realises extra packages from the pinned nixpkgs at launch
// time, so a not-installed package can still be used inside the sandbox: the
// /nix bind makes any realised store path visible in the container.
package nix

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

// BuildArgs is the pure argv for realising ALL outputs of a flake attr
// without creating a result link. The ^* matters: multi-output packages
// (systemd) keep their binaries in "out", which is not necessarily the
// first printed path.
func BuildArgs(ref string) []string {
	return []string{
		"build", "--no-link", "--print-out-paths",
		"--extra-experimental-features", "nix-command flakes",
		ref + "^*",
	}
}

// Ref joins a nixpkgs source path and a bare top-level attribute name into a
// flake ref; a store path is a valid flake ref, so this stays pure eval
// against exactly the pinned nixpkgs.
func Ref(nixpkgsPath, name string) string {
	return nixpkgsPath + "#" + name
}

// Resolve realises all outputs of ref and returns their store paths, one per
// printed line. nix's stderr passes through so eval/build errors are visible.
func Resolve(ref string) ([]string, error) {
	cmd := exec.Command("nix", BuildArgs(ref)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("nix build %s: %w", ref, err)
	}
	var paths []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line != "" {
			paths = append(paths, line)
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("nix build %s: no output path", ref)
	}
	return paths, nil
}

// PrintDevEnvArgs is the pure argv for dumping a flake's default devShell
// environment as JSON. When nixpkgsPath is non-empty the flake's nixpkgs
// input is overridden with that source path, so the devShell evaluates
// against the same nixpkgs the host system was built with instead of the
// project's own locked (and possibly not yet fetched) nixpkgs.
// --no-write-lock-file keeps that intentional override from making nix
// want to rewrite (and warn about) the project's lock file.
func PrintDevEnvArgs(dir, nixpkgsPath string) []string {
	args := []string{
		"print-dev-env", "--json",
		"--no-write-lock-file",
		"--extra-experimental-features", "nix-command flakes",
	}
	if nixpkgsPath != "" {
		args = append(args, "--override-input", "nixpkgs", nixpkgsPath)
	}
	return append(args, dir)
}

// PrintDevEnv runs nix print-dev-env for the flake in dir, capturing stderr
// for the caller to classify (no devShell vs evaluation failure) and show
// in verbose mode. The child gets a minimal environment so host variables
// (tokens, SSH_AUTH_SOCK, interactive shell state) do not leak into the
// printed variables.
func PrintDevEnv(dir, nixpkgsPath string) (data, errOut []byte, err error) {
	nixPath, err := exec.LookPath("nix")
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(nixPath, PrintDevEnvArgs(dir, nixpkgsPath)...)
	cmd.Env = []string{
		"PATH=/usr/bin:/bin:/run/current-system/sw/bin",
		"HOME=" + os.Getenv("HOME"),
	}
	for _, k := range []string{"SSL_CERT_FILE", "NIX_SSL_CERT_FILE", "NIX_CONFIG"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err = cmd.Output()
	return data, stderr.Bytes(), err
}

// NoDevShell reports whether captured nix stderr is the "flake provides no
// devShell" error, as opposed to a genuine evaluation failure.
func NoDevShell(stderr []byte) bool {
	s := string(stderr)
	return strings.Contains(s, "does not provide attribute") &&
		strings.Contains(s, "devShell")
}

// devEnvDenylist holds variable names that must never enter the container:
// identity fixed by the spec, tmp dirs that must stay container-local, and
// interactive-shell state.
var devEnvDenylist = map[string]bool{
	"HOME":                true,
	"USER":                true,
	"LOGNAME":             true,
	"SHELL":               true,
	"BASH":                true,
	"CONFIG_SHELL":        true,
	"TERM":                true,
	"BSB_APP":             true,
	"XDG_RUNTIME_DIR":     true,
	"SHELL_PROMPT_SUFFIX": true,
	"TMP":                 true,
	"TMPDIR":              true,
	"TEMP":                true,
	"NIX_BUILD_TOP":       true,
	"IFS":                 true,
	"PS1":                 true,
	"PS2":                 true,
	"PS4":                 true,
	"LINENO":              true,
	"OLDPWD":              true,
	"OPTIND":              true,
	"OPTERR":              true,
	"_":                   true,
	"HOSTTYPE":            true,
	"MACHTYPE":            true,
	"OSTYPE":              true,
	"HOST_PATH":           true,
	"shellHook":           true,
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type printDevEnvJSON struct {
	Variables map[string]struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"variables"`
}

// DevEnv extracts the container-relevant parts of a print-dev-env JSON
// document: /nix/store/* PATH entries, and every other exported variable as
// sorted KEY=VALUE entries (host paths in PATH do not exist in the container).
func DevEnv(data []byte) (path, env []string, err error) {
	var doc printDevEnvJSON
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, err
	}
	for name, v := range doc.Variables {
		if v.Type != "exported" || !envNameRE.MatchString(name) {
			continue
		}
		var value string
		if err := json.Unmarshal(v.Value, &value); err != nil {
			// array-valued variables (buildInputs, deps*...) are not env vars
			continue
		}
		if name == "PATH" {
			for _, p := range strings.Split(value, ":") {
				if strings.HasPrefix(p, "/nix/store/") {
					path = append(path, p)
				}
			}
			continue
		}
		if devEnvDenylist[name] {
			continue
		}
		env = append(env, name+"="+value)
	}
	sort.Strings(env)
	return path, env, nil
}
