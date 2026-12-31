package microvm

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestEnvironmentResolvesBareNamesAndAddsGuestPath(t *testing.T) {
	s := testMicrovmSpec()
	env, err := Environment(s, []string{"PATH=/usr/bin", "HOME=/home/user", "BSB_APP=wrong"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"PATH=/nix/store/tools/bin:/usr/bin:" + guestSystemPath,
		"HOME=/home/user",
		"BSB_APP=demo",
	}
	if !slices.Equal(env, want) {
		t.Fatalf("Environment() = %q, want %q", env, want)
	}
}

func TestEnvironmentPathAppendDoesNotAddEmptyElement(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{name: "empty", path: "", want: "/nix/store/tools/bin:" + guestSystemPath},
		{name: "trailing colon", path: "/usr/bin:", want: "/nix/store/tools/bin:/usr/bin:" + guestSystemPath},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, err := Environment(testMicrovmSpec(), []string{"PATH=" + tc.path})
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for _, entry := range env {
				if value, ok := strings.CutPrefix(entry, "PATH="); ok {
					got = value
				}
			}
			if got != tc.want {
				t.Fatalf("PATH = %q, want %q", got, tc.want)
			}
			if slices.Contains(strings.Split(got, ":"), "") {
				t.Fatalf("PATH contains an empty element: %q", got)
			}
		})
	}
}

func TestEnvironmentEmptyPathWithoutSandboxPath(t *testing.T) {
	s := testMicrovmSpec()
	s.SandboxPath = ""
	s.EnvPass = []string{"PATH"}
	env, err := Environment(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=" + guestSystemPath}
	if !slices.Equal(env, want) {
		t.Fatalf("Environment() = %q, want %q", env, want)
	}
}

func TestEnvironmentRejectsUnsupportedValues(t *testing.T) {
	for _, value := range []string{"line\nbreak", "carriage\rreturn", "nul\x00value"} {
		if _, err := Environment(testMicrovmSpec(), []string{"PATH=" + value}); err == nil {
			t.Errorf("Environment() accepted PATH value %q", value)
		}
	}
}

func TestWriteEnvironmentFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "environment")
	env := []string{
		"PATH=/tools:/usr/bin",
		"TOKEN=secret value",
		"QUOTES=\"literal\"",
		"EQUALS=a=b",
		"EMPTY=",
	}
	if err := writeEnvironmentFile(path, env); err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "PATH=/tools:/usr/bin\nTOKEN=secret value\nQUOTES=\"literal\"\nEQUALS=a=b\nEMPTY=\n"
	if string(contents) != want {
		t.Fatalf("environment contents = %q, want %q", contents, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("environment mode = %o, want 600", info.Mode().Perm())
	}
}

func TestWriteEnvironmentFileRejectsInvalidEntries(t *testing.T) {
	for _, entry := range []string{
		"TOKEN",
		"BAD-NAME=value",
		"=value",
		"TOKEN=line\nbreak",
		"TOKEN=carriage\rreturn",
		"TOKEN=nul\x00value",
	} {
		path := filepath.Join(t.TempDir(), "environment")
		if err := writeEnvironmentFile(path, []string{entry}); err == nil {
			t.Errorf("writeEnvironmentFile(%q) unexpectedly succeeded", entry)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("writeEnvironmentFile(%q) created a file after validation failure", entry)
		}
	}
}

func TestValidateEnvironmentRejectsTooManyVariables(t *testing.T) {
	env := make([]string, maxEnvironmentVariables+1)
	for i := range env {
		env[i] = fmt.Sprintf("KEY%d=value", i)
	}
	if err := validateEnvironment(env); err == nil {
		t.Fatalf("validateEnvironment() accepted more than %d variables", maxEnvironmentVariables)
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("echo hi; exit 3"); got != "'echo hi; exit 3'" {
		t.Fatalf("shellQuote() = %q", got)
	}
	if got := shellQuote("it's"); got != "'it'\\''s'" {
		t.Fatalf("shellQuote() = %q", got)
	}
	if strings.Contains(shellQuote("a\nb"), "\\n") {
		t.Fatal("shellQuote() escaped a literal newline instead of preserving it")
	}
}
