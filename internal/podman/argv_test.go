package podman

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"bsb/internal/meta"
	"bsb/internal/naming"
	"bsb/internal/spec"
)

func exampleSpec(t *testing.T) spec.Spec {
	t.Helper()
	s, err := spec.Load("example")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSimpleArgs(t *testing.T) {
	s := exampleSpec(t)
	cases := []struct {
		name string
		got  []string
		want []string
	}{
		{"image exists", ImageExistsArgs(s.Image), []string{"image", "exists", "localhost/bsb-example-container:latest"}},
		{"load", LoadArgs(), []string{"load", "-q"}},
		{"container exists", ContainerExistsArgs("bsb-example-x-1de05146"), []string{"container", "exists", "bsb-example-x-1de05146"}},
		{"inspect", InspectRunningArgs("bsb-example-x-1de05146"), []string{"container", "inspect", "bsb-example-x-1de05146", "--format", "{{.State.Running}}"}},
		{"inspect meta", InspectMetaArgs("bsb-example-x-1de05146"), []string{"container", "inspect", "bsb-example-x-1de05146", "--format", `{{index .Config.Labels "bsb.meta"}}`}},
		{"rm", RemoveArgs("bsb-example-x-1de05146"), []string{"rm", "-f", "bsb-example-x-1de05146"}},
		{"ls box", ListArgs("box=example", "{{.Names}}"), []string{"container", "ls", "-a", "--filter", "label=box=example", "--format", "{{.Names}}"}},
		{"ls all", ListArgs(AppLabel, `{{.Label "box"}} {{.Names}}`), []string{"container", "ls", "-a", "--filter", "label=app=bsb", "--format", `{{.Label "box"}} {{.Names}}`}},
	}
	for _, c := range cases {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
}

func TestRunArgsGolden(t *testing.T) {
	s := exampleSpec(t)
	envs := []string{"PATH", "HOME", "OPENCODE_TOKEN=abc"}
	mounts := []string{"/etc/nix:/etc/nix:ro", "/home/u/proj:/home/u/proj:rw"}
	metaJSON := `{"v":1,"project":"/home/u/proj","mounts":[{"src":"/home/u/proj","mode":"rw"}]}`
	got := RunArgs(s, "example", "bsb-example-myproj-1de05146", "/home/u/proj", envs, mounts, "1000", metaJSON)
	want := []string{
		"run", "-d", "--pull=never",
		"--name", "bsb-example-myproj-1de05146",
		"--label", "app=bsb",
		"--label", "box=example",
		"--label", "bsb.meta=" + metaJSON,
		"--init", "--init-path", "/nix/store/00000000000000000000000000000000-catatonit/bin/catatonit",
		"--userns=keep-id", "--group-add", "keep-groups", "--network", "pasta",
		"--cap-drop=ALL", "--security-opt", "no-new-privileges", "--pids-limit=4096",
		"-e", "XDG_RUNTIME_DIR=/run/user/1000",
		"-e", "SHELL_PROMPT_SUFFIX=[example] ",
		"-v", "/nix:/nix:ro",
		"-e", "PATH", "-e", "HOME", "-e", "OPENCODE_TOKEN=abc",
		"-v", "/etc/nix:/etc/nix:ro", "-v", "/home/u/proj:/home/u/proj:rw",
		"-w", "/home/u/proj",
		"localhost/bsb-example-container:latest",
		"/nix/store/00000000000000000000000000000000-coreutils/bin/sleep",
		"infinity",
	}
	if !slices.Equal(got, want) {
		t.Errorf("RunArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestEnterArgsGolden(t *testing.T) {
	got := EnterArgs("bsb-example-myproj-1de05146", "/home/u/proj", true, "/nix/store/abc-bsb/bin/bsb")
	want := []string{"exec", "-i", "-t", "-e", "BSB_ENTRYPOINT=1", "-w", "/home/u/proj", "bsb-example-myproj-1de05146",
		"/nix/store/abc-bsb/bin/bsb", "entrypoint"}
	if !slices.Equal(got, want) {
		t.Errorf("EnterArgs(tty) = %q, want %q", got, want)
	}
	got = EnterArgs("bsb-example-myproj-1de05146", "/home/u/proj", false, "/self")
	want = []string{"exec", "-i", "-e", "BSB_ENTRYPOINT=1", "-w", "/home/u/proj", "bsb-example-myproj-1de05146", "/self", "entrypoint"}
	if !slices.Equal(got, want) {
		t.Errorf("EnterArgs(no tty) = %q, want %q", got, want)
	}
}

func TestExecArgsGolden(t *testing.T) {
	const name = "bsb-example-myproj-1de05146"
	command := []string{"sh", "-c", "echo hi; exit 3"}
	cases := []struct {
		name        string
		interactive bool
		tty         bool
		wantPrefix  []string
	}{
		{name: "defaults", wantPrefix: []string{"exec", name}},
		{name: "interactive", interactive: true, wantPrefix: []string{"exec", "-i", name}},
		{name: "tty", tty: true, wantPrefix: []string{"exec", "-t", name}},
		{name: "interactive tty", interactive: true, tty: true, wantPrefix: []string{"exec", "-i", "-t", name}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExecArgs(name, tc.interactive, tc.tty, command)
			want := append(slices.Clone(tc.wantPrefix), command...)
			if !slices.Equal(got, want) {
				t.Errorf("ExecArgs() = %q, want %q", got, want)
			}
		})
	}
}

func TestMountsGolden(t *testing.T) {
	dir := t.TempDir()
	ro := filepath.Join(dir, "ro")
	rw := filepath.Join(dir, "rw-new")
	tryHit := filepath.Join(dir, "try-hit")
	tryMiss := filepath.Join(dir, "try-miss")
	tryROHit := filepath.Join(dir, "try-ro-hit")
	tryROMiss := filepath.Join(dir, "try-ro-miss")
	for _, d := range []string{ro, tryHit, tryROHit} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	projectMounts := []meta.Mount{
		{Src: naming.Realpath(ro), Mode: "rw"},
		{Src: naming.Realpath(tryROHit), Mode: "ro"},
	}
	mounts, logical, err := Mounts(
		[]string{ro},
		[]string{rw},
		[]string{tryHit, tryMiss},
		[]string{tryROHit, tryROMiss},
		projectMounts,
		true,
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		naming.Realpath(ro) + ":" + ro + ":ro",
		naming.Realpath(rw) + ":" + rw + ":rw",
		naming.Realpath(tryHit) + ":" + tryHit + ":rw",
		naming.Realpath(tryROHit) + ":" + tryROHit + ":ro",
		naming.Realpath(ro) + ":" + naming.Realpath(ro) + ":rw",
		naming.Realpath(tryROHit) + ":" + naming.Realpath(tryROHit) + ":ro",
	}
	if !slices.Equal(mounts, want) {
		t.Errorf("Mounts = %q, want %q", mounts, want)
	}
	wantLogical := []string{
		ro + ":" + ro + ":ro",
		rw + ":" + rw + ":rw",
		tryHit + ":" + tryHit + ":rw",
		tryROHit + ":" + tryROHit + ":ro",
		naming.Realpath(ro) + ":" + naming.Realpath(ro) + ":rw",
		naming.Realpath(tryROHit) + ":" + naming.Realpath(tryROHit) + ":ro",
	}
	if !slices.Equal(logical, wantLogical) {
		t.Errorf("logical mounts = %q, want %q", logical, wantLogical)
	}
	if _, err := os.Stat(rw); err != nil {
		t.Errorf("rw bind was not created: %v", err)
	}
}

func TestMountsMissingWithoutCreation(t *testing.T) {
	root := t.TempDir()
	missing := filepath.Join(root, "a", "b")
	mounts, _, err := Mounts(nil, []string{missing}, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(naming.Realpath(root), "a", "b") + ":" + missing + ":rw"}
	if !slices.Equal(mounts, want) {
		t.Errorf("Mounts() = %q, want %q", mounts, want)
	}
	if _, err := os.Stat(filepath.Join(root, "a")); !os.IsNotExist(err) {
		t.Errorf("Mounts created a missing parent: %v", err)
	}
}

func TestMountsMissingROKeepsEmptySource(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	mounts, _, err := Mounts([]string{missing}, nil, nil, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{":" + missing + ":ro"}
	if !slices.Equal(mounts, want) {
		t.Errorf("Mounts() = %q, want %q", mounts, want)
	}
}

func TestMountsPairedDst(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	dst := filepath.Join(dir, "dst")
	srcNew := filepath.Join(dir, "src-new")
	dstNew := filepath.Join(dir, "dst-new")
	srcMiss := filepath.Join(dir, "src-miss")
	dstMiss := filepath.Join(dir, "dst-miss")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}

	mounts, logical, err := Mounts(
		[]string{src + ":" + dst},
		[]string{srcNew + ":" + dstNew},
		[]string{src + ":" + dst, srcMiss + ":" + dstMiss},
		nil,
		nil,
		true,
	)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		naming.Realpath(src) + ":" + dst + ":ro",
		naming.Realpath(srcNew) + ":" + dstNew + ":rw",
		naming.Realpath(src) + ":" + dst + ":rw",
	}
	if !slices.Equal(mounts, want) {
		t.Errorf("Mounts = %q, want %q", mounts, want)
	}
	wantLogical := []string{
		src + ":" + dst + ":ro",
		srcNew + ":" + dstNew + ":rw",
		src + ":" + dst + ":rw",
	}
	if !slices.Equal(logical, wantLogical) {
		t.Errorf("logical mounts = %q, want %q", logical, wantLogical)
	}
	if _, err := os.Stat(srcNew); err != nil {
		t.Errorf("rw paired source was not created: %v", err)
	}
}

func TestExtraROMounts(t *testing.T) {
	dir := t.TempDir()
	hit := filepath.Join(dir, "hit")
	miss := filepath.Join(dir, "miss")
	if err := os.Mkdir(hit, 0o755); err != nil {
		t.Fatal(err)
	}

	got, logical := ExtraROMounts([]string{hit, miss, ""})
	want := []string{naming.Realpath(hit) + ":" + hit + ":ro"}
	if !slices.Equal(got, want) {
		t.Errorf("ExtraROMounts = %q, want %q", got, want)
	}
	wantLogical := []string{hit + ":" + hit + ":ro"}
	if !slices.Equal(logical, wantLogical) {
		t.Errorf("logical ExtraROMounts = %q, want %q", logical, wantLogical)
	}
}

func TestValidateUnsafeBinds(t *testing.T) {
	dir := t.TempDir()
	hit := filepath.Join(dir, "hit")
	if err := os.Mkdir(hit, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := ValidateUnsafeBinds([]string{hit})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{naming.Realpath(hit)}; !slices.Equal(got, want) {
		t.Errorf("ValidateUnsafeBinds = %q, want %q", got, want)
	}
	if _, err := ValidateUnsafeBinds([]string{filepath.Join(dir, "miss")}); !errors.Is(err, naming.ErrUsage) {
		t.Errorf("missing dir err = %v, want ErrUsage", err)
	}
	// "/" is refused unconditionally, flag or not
	if _, err := ValidateUnsafeBinds([]string{"/"}); !errors.Is(err, naming.ErrUsage) {
		t.Errorf("/ err = %v, want ErrUsage", err)
	}
}

func TestCheckBlockedProjects(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	proj := filepath.Join(home, "proj")
	for _, d := range []string{xdg, proj} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	homeReal := naming.Realpath(home)
	xdgReal := naming.Realpath(xdg)
	projReal := naming.Realpath(proj)

	if err := CheckBlockedProjects([]string{projReal}, nil, home, ""); err != nil {
		t.Errorf("normal project blocked: %v", err)
	}
	if err := CheckBlockedProjects([]string{homeReal}, nil, home, ""); !errors.Is(err, naming.ErrUsage) {
		t.Errorf("home as project err = %v, want ErrUsage", err)
	}
	if err := CheckBlockedProjects([]string{homeReal}, []string{homeReal}, home, ""); err != nil {
		t.Errorf("home with --unsafe-bind blocked: %v", err)
	}
	if err := CheckBlockedProjects([]string{xdgReal}, nil, home, xdg); !errors.Is(err, naming.ErrUsage) {
		t.Errorf("explicit xdg err = %v, want ErrUsage", err)
	}
	if err := CheckBlockedProjects([]string{xdgReal}, nil, home, ""); !errors.Is(err, naming.ErrUsage) {
		t.Errorf("default xdg err = %v, want ErrUsage", err)
	}
	if err := CheckBlockedProjects([]string{"/"}, nil, home, ""); !errors.Is(err, naming.ErrUsage) {
		t.Errorf("/ as project err = %v, want ErrUsage", err)
	}
}

func TestMountsLogicalOptionalExistence(t *testing.T) {
	dir := t.TempDir()
	optional := filepath.Join(dir, "optional")
	projects := []meta.Mount{{Src: naming.Realpath(dir), Mode: "rw"}}
	_, before, err := Mounts(nil, nil, []string{optional}, nil, projects, false)
	if err != nil {
		t.Fatal(err)
	}
	logicalMount := optional + ":" + optional + ":rw"
	if slices.Contains(before, logicalMount) {
		t.Fatalf("missing optional mount present in logical mounts: %q", before)
	}
	if err := os.Mkdir(optional, 0o755); err != nil {
		t.Fatal(err)
	}
	_, after, err := Mounts(nil, nil, []string{optional}, nil, projects, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(after, logicalMount) {
		t.Errorf("existing optional mount missing from logical mounts: %q", after)
	}
}

func TestUnsafeMounts(t *testing.T) {
	dir := t.TempDir()
	hit := filepath.Join(dir, "hit")
	if err := os.Mkdir(hit, 0o755); err != nil {
		t.Fatal(err)
	}
	got, logical := UnsafeMounts([]string{hit, filepath.Join(dir, "miss"), ""})
	want := []string{naming.Realpath(hit) + ":" + hit + ":rw"}
	if !slices.Equal(got, want) {
		t.Errorf("UnsafeMounts = %q, want %q", got, want)
	}
	wantLogical := []string{hit + ":" + hit + ":rw"}
	if !slices.Equal(logical, wantLogical) {
		t.Errorf("logical UnsafeMounts = %q, want %q", logical, wantLogical)
	}
}

func TestEnvArgsGolden(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "env")
	content := "# comment\n\nexport OPENCODE_TOKEN=\"abc 123\"\nPLAIN=simple\nQUOTED='single'\nNOVALUE=\nnot-a-pair\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	s := spec.Spec{
		EnvPass:     []string{"PATH", "HOME"},
		EnvPrefixes: []string{"OPENCODE_*"},
		EnvFile:     envFile,
	}
	environ := []string{"PATH=/usr/bin", "HOME=/home/u", "OPENCODE_B=2", "OPENCODE_A=1", "OTHER=x"}
	got, err := EnvArgs(s, environ, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"PATH", "HOME",
		"OPENCODE_A=1", "OPENCODE_B=2",
		"OPENCODE_TOKEN=abc 123", "PLAIN=simple", "QUOTED=single", "NOVALUE=",
	}
	if !slices.Equal(got, want) {
		t.Errorf("EnvArgs = %q, want %q", got, want)
	}
}

func TestEnvArgsSandboxPathPrependsPATH(t *testing.T) {
	s := spec.Spec{
		AppName:     "opencode",
		SandboxPath: "/nix/store/abc-tools/bin",
		EnvPass:     []string{"PATH", "HOME", "BSB_APP"},
	}
	environ := []string{"PATH=/usr/bin:/bin", "HOME=/home/u"}
	got, err := EnvArgs(s, environ, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=/nix/store/abc-tools/bin:/usr/bin:/bin", "HOME", "BSB_APP=opencode"}
	if !slices.Equal(got, want) {
		t.Errorf("EnvArgs = %q, want %q", got, want)
	}
}

func TestEnvArgsExtraPath(t *testing.T) {
	s := spec.Spec{
		SandboxPath: "/nix/store/abc-tools/bin",
		EnvPass:     []string{"PATH"},
	}
	got, err := EnvArgs(s, []string{"PATH=/usr/bin"}, []string{"/nix/store/def-jq/bin", "/nix/store/ghi-ripgrep/bin"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PATH=/nix/store/abc-tools/bin:/nix/store/def-jq/bin:/nix/store/ghi-ripgrep/bin:/usr/bin"}
	if !slices.Equal(got, want) {
		t.Errorf("EnvArgs = %q, want %q", got, want)
	}
}

func TestEnvArgsMissingFile(t *testing.T) {
	s := spec.Spec{EnvPass: []string{"PATH"}, EnvFile: filepath.Join(t.TempDir(), "absent")}
	got, err := EnvArgs(s, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"PATH"}) {
		t.Errorf("EnvArgs = %q, want just the pass-through", got)
	}
}

func TestShellQuote(t *testing.T) {
	cases := []struct{ in, want string }{
		{"--pull=never", "--pull=never"},
		{"/nix/store/abc/bin/x", "/nix/store/abc/bin/x"},
		{"a=b:c,d.e/f", "a=b:c,d.e/f"},
		{"", `''`},
		{"[test] ", `'[test] '`},
		{"two words", `'two words'`},
		{"it's", `'it'\''s'`},
		{"line\nbreak", "'line\nbreak'"}, // single quotes keep the literal newline
		{"üñí", `'üñí'`},
	}
	for _, c := range cases {
		if got := shellQuote(c.in); got != c.want {
			t.Errorf("shellQuote(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPrintArgs(t *testing.T) {
	var buf bytes.Buffer
	PrintArgs(&buf, []string{"run", "-d", "--name", "x"})
	if buf.String() != "podman run -d --name x\n" {
		t.Errorf("PrintArgs wrote %q", buf.String())
	}
	buf.Reset()
	PrintArgs(&buf, []string{"run", "-e", "SHELL_PROMPT_SUFFIX=[test] ", "-e", "Q='a'"})
	want := "podman run -e 'SHELL_PROMPT_SUFFIX=[test] ' -e 'Q='\\''a'\\'''\n"
	if buf.String() != want {
		t.Errorf("PrintArgs quoting = %q, want %q", buf.String(), want)
	}
}
