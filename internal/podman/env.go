package podman

import (
	"os"
	"path"
	"sort"
	"strings"

	"bsb/internal/spec"
)

// EnvArgs expands the spec env rules against the host environment and
// returns bare env entries for RunArgs to pass as -e: envPass names pass
// through as NAME, each envPrefixes glob is matched against the environment
// keys (sorted, like shell glob expansion) yielding KEY=VALUE, and the env
// file contributes explicit KEY=VALUE entries. Two names resolve from the
// spec instead of the host env: PATH gets sandboxPath prepended so the tool
// set resolves inside the container for every podman exec, not just the
// interactive --inner shell, and APP_NAME comes from appName so the
// container process carries it. Helpers podman spawns (e.g. the pasta netns
// helper) inherit the podman process env, not the container -e env, so the
// launcher exports APP_NAME itself (cmd/bsb exportAppName) to reach them.
// extraPath holds extra bin dirs (from --package) inserted between
// sandboxPath and the host PATH.
func EnvArgs(s spec.Spec, environ, extraPath []string) ([]string, error) {
	keys := make([]string, 0, len(environ))
	values := make(map[string]string, len(environ))
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		keys = append(keys, k)
		values[k] = v
	}
	sort.Strings(keys)

	args := make([]string, 0, len(s.EnvPass))
	for _, name := range s.EnvPass {
		switch {
		case name == "PATH" && s.SandboxPath != "":
			prefix := append([]string{s.SandboxPath}, extraPath...)
			args = append(args, "PATH="+strings.Join(prefix, ":")+":"+values["PATH"])
		case name == "APP_NAME":
			args = append(args, "APP_NAME="+s.AppName)
		default:
			args = append(args, name)
		}
	}
	for _, pattern := range s.EnvPrefixes {
		for _, k := range keys {
			if ok, _ := path.Match(pattern, k); ok {
				args = append(args, k+"="+values[k])
			}
		}
	}
	if s.EnvFile != "" {
		entries, err := ParseEnvFile(s.EnvFile)
		if err != nil {
			return nil, err
		}
		args = append(args, entries...)
	}
	return args, nil
}

// ParseEnvFile reads a shell-like env file: blank lines and #-comments are
// skipped, an optional "export " prefix is dropped, and single- or
// double-quoted values are unquoted. A missing file yields no entries.
func ParseEnvFile(file string) ([]string, error) {
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var entries []string
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '\'' || v[0] == '"') && v[len(v)-1] == v[0] {
			v = v[1 : len(v)-1]
		}
		entries = append(entries, k+"="+v)
	}
	return entries, nil
}
