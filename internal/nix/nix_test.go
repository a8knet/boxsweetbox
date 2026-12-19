package nix

import (
	"slices"
	"testing"
)

func TestBuildArgsGolden(t *testing.T) {
	got := BuildArgs("/nix/store/abc-source#systemd")
	want := []string{
		"build", "--no-link", "--print-out-paths",
		"--extra-experimental-features", "nix-command flakes",
		"/nix/store/abc-source#systemd^*",
	}
	if !slices.Equal(got, want) {
		t.Errorf("BuildArgs = %q, want %q", got, want)
	}
}

func TestRef(t *testing.T) {
	if got := Ref("/nix/store/abc-source", "jq"); got != "/nix/store/abc-source#jq" {
		t.Errorf("Ref = %q", got)
	}
}

func TestPrintDevEnvArgsGolden(t *testing.T) {
	got := PrintDevEnvArgs("/home/u/proj", "")
	want := []string{
		"print-dev-env", "--json",
		"--extra-experimental-features", "nix-command flakes",
		"/home/u/proj",
	}
	if !slices.Equal(got, want) {
		t.Errorf("PrintDevEnvArgs = %q, want %q", got, want)
	}
}

func TestPrintDevEnvArgsPinnedNixpkgs(t *testing.T) {
	got := PrintDevEnvArgs("/home/u/proj", "/nix/store/abc-source")
	want := []string{
		"print-dev-env", "--json",
		"--extra-experimental-features", "nix-command flakes",
		"--override-input", "nixpkgs", "/nix/store/abc-source",
		"/home/u/proj",
	}
	if !slices.Equal(got, want) {
		t.Errorf("PrintDevEnvArgs = %q, want %q", got, want)
	}
}

func TestDevEnv(t *testing.T) {
	doc := `{"variables": {
		"PATH": {"type": "exported", "value": "/nix/store/aaa-jq/bin:/usr/bin:/bin:/nix/store/bbb-gcc/bin"},
		"MY_PROJECT_VAR": {"type": "exported", "value": "fromA"},
		"EMPTY_VAR": {"type": "exported", "value": ""},
		"HOME": {"type": "exported", "value": "/home/u"},
		"TMPDIR": {"type": "exported", "value": "/build/tmp"},
		"shellHook": {"type": "exported", "value": "echo hi"},
		"buildInputs": {"type": "exported", "value": ""},
		"notExported": {"type": "private", "value": "x"},
		"BASH_FUNC_x%%": {"type": "exported", "value": "y"},
		"depsHostHost": {"type": "exported", "value": ["/nix/store/ccc-pkg"]}
	}}`
	path, env, err := DevEnv([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	wantPath := []string{"/nix/store/aaa-jq/bin", "/nix/store/bbb-gcc/bin"}
	if !slices.Equal(path, wantPath) {
		t.Errorf("DevEnv path = %q, want %q", path, wantPath)
	}
	wantEnv := []string{"EMPTY_VAR=", "MY_PROJECT_VAR=fromA", "buildInputs="}
	if !slices.Equal(env, wantEnv) {
		t.Errorf("DevEnv env = %q, want %q", env, wantEnv)
	}
}

func TestDevEnvBadJSON(t *testing.T) {
	if _, _, err := DevEnv([]byte("{")); err == nil {
		t.Error("DevEnv accepted invalid JSON")
	}
}
