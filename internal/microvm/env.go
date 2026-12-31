package microvm

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"

	"bsb/internal/podman"
	"bsb/internal/spec"
)

const (
	guestSystemPath = "/run/current-system/sw/bin"
	// Leave headroom for sshd's own variables under its 1000-entry limit.
	maxEnvironmentVariables = 900
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Environment computes the guest environment using the existing box env rules
// and resolves Podman's bare NAME entries into NAME=value entries.
func Environment(s spec.Spec, environ []string) ([]string, error) {
	raw, err := podman.EnvArgs(s, environ, nil)
	if err != nil {
		return nil, err
	}
	values := make(map[string]string, len(environ))
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		values[key] = value
	}
	result := make([]string, 0, len(raw))
	for _, entry := range raw {
		key, value, hasValue := strings.Cut(entry, "=")
		if !hasValue {
			value = values[key]
		}
		if key == "PATH" && !slices.Contains(strings.Split(value, ":"), guestSystemPath) {
			if value == "" || strings.HasSuffix(value, ":") {
				value += guestSystemPath
			} else {
				value += ":" + guestSystemPath
			}
		}
		result = append(result, key+"="+value)
	}
	if err := validateEnvironment(result); err != nil {
		return nil, err
	}
	return result, nil
}

func validateEnvironment(env []string) error {
	if len(env) > maxEnvironmentVariables {
		return fmt.Errorf("microvm: too many environment variables: %d", len(env))
	}
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			return errors.New("microvm: environment entry has no value")
		}
		if !envKeyPattern.MatchString(key) {
			return fmt.Errorf("microvm: invalid environment variable name %q", key)
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("microvm: environment variable %s contains an unsupported newline or NUL", key)
		}
	}
	return nil
}

// writeEnvironmentFile writes the literal NAME=VALUE format read by OpenSSH
// from ~/.ssh/environment. Values are not shell-evaluated or unquoted.
func writeEnvironmentFile(path string, env []string) error {
	if err := validateEnvironment(env); err != nil {
		return err
	}
	var contents strings.Builder
	for _, entry := range env {
		contents.WriteString(entry)
		contents.WriteByte('\n')
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(contents.String()); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}

// shellQuote quotes one word for the POSIX shell used by SSH remote commands.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
