package main

import (
	"errors"
	"os"
	"slices"
	"testing"

	"bsb/internal/spec"
)

// Helpers podman spawns inherit the podman process env, not the container
// -e env, so APP_NAME must be in the launcher's own env to reach them.
func TestExportAppName(t *testing.T) {
	t.Setenv("APP_NAME", "stale")
	exportAppName(spec.Spec{AppName: "opencode"})
	if got := os.Getenv("APP_NAME"); got != "opencode" {
		t.Fatalf("APP_NAME = %q, want %q", got, "opencode")
	}
}

func TestParseCLI(t *testing.T) {
	boxes := []string{"example", "other"}
	valid := []struct {
		args []string
		want cli
	}{
		{[]string{"example", "start", "/a", "/b"}, cli{box: "example", sub: "start", dirs: []string{"/a", "/b"}}},
		{[]string{"other", "exec", "/a"}, cli{box: "other", sub: "exec", dirs: []string{"/a"}}},
		{[]string{"example", "stop", "/a"}, cli{box: "example", sub: "stop", dirs: []string{"/a"}}},
		{[]string{"example", "ls"}, cli{box: "example", sub: "ls"}},
		{[]string{"all", "stop"}, cli{box: "all", sub: "stop"}},
		{[]string{"all", "ls"}, cli{box: "all", sub: "ls"}},
	}
	for _, tc := range valid {
		got, err := parseCLI(tc.args, boxes)
		if err != nil {
			t.Fatalf("parseCLI(%v) = %v, want no error", tc.args, err)
		}
		if got.box != tc.want.box || got.sub != tc.want.sub || !slices.Equal(got.dirs, tc.want.dirs) {
			t.Fatalf("parseCLI(%v) = %+v, want %+v", tc.args, got, tc.want)
		}
	}
	invalid := [][]string{
		{"example"},                // missing command: bare bsb <box> is a usage error
		{"bogus", "ls"},            // unknown box
		{"Bad_Box", "ls"},          // invalid box name (^[a-z0-9-]+$)
		{"example", "bogus", "/a"}, // unknown command
		{"all", "start", "/a"},     // all does not support start
		{"all", "exec", "/a"},      // all does not support exec
		{"all", "stop", "/a"},      // all stop takes no dirs
		{"all", "ls", "/a"},        // ls takes no dirs
		{"example", "ls", "/a"},    // ls takes no dirs
	}
	for _, args := range invalid {
		if _, err := parseCLI(args, boxes); !errors.Is(err, errUsage) {
			t.Fatalf("parseCLI(%v) error = %v, want errUsage", args, err)
		}
	}
}
