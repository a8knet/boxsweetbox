package spec

import (
	"slices"
	"testing"
)

func TestLoadEmbeddedExample(t *testing.T) {
	s, err := Load("example")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if s.AppName == "" || s.Image == "" {
		t.Fatalf("incomplete embedded spec: %+v", s)
	}
	const wantShell = "/nix/store/00000000000000000000000000000000-bash-interactive/bin/bash"
	if s.Shell != wantShell {
		t.Errorf("Shell = %q, want %q", s.Shell, wantShell)
	}
}

func TestBoxesListsEmbeddedSpecs(t *testing.T) {
	boxes := Boxes()
	if !slices.Contains(boxes, "example") {
		t.Fatalf("Boxes() = %v, want it to contain %q", boxes, "example")
	}
}

func TestLoadUnknownBox(t *testing.T) {
	if _, err := Load("no-such-box"); err == nil {
		t.Fatal("Load(no-such-box): expected an error, got nil")
	}
}
