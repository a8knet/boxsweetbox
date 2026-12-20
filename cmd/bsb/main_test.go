package main

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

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

func TestCompleteArgs(t *testing.T) {
	boxes := spec.Boxes()
	if len(boxes) == 0 {
		t.Fatal("no embedded boxes")
	}
	first := boxes[0]
	all := append(slices.Clone(boxes), "all")
	// candidates with a prefix, computed independently of completeArgs so
	// the test stays correct for any embedded box set (dev builds embed
	// example, specsdir builds embed user boxes)
	withPrefix := func(cands []string, prefix string) []string {
		var out []string
		for _, c := range cands {
			if strings.HasPrefix(c, prefix) {
				out = append(out, c)
			}
		}
		return out
	}
	cases := []struct {
		name       string
		args       []string
		toComplete string
		want       []string
		directive  cobra.ShellCompDirective
	}{
		{"box names plus all", nil, "", all, cobra.ShellCompDirectiveNoFileComp},
		{"prefix filter", nil, first[:1], withPrefix(all, first[:1]), cobra.ShellCompDirectiveNoFileComp},
		{"no match", nil, "zzz", withPrefix(all, "zzz"), cobra.ShellCompDirectiveNoFileComp},
		{"subcommands", []string{first}, "", []string{"start", "stop", "exec", "ls"}, cobra.ShellCompDirectiveNoFileComp},
		{"all restricts subcommands", []string{"all"}, "", []string{"stop", "ls"}, cobra.ShellCompDirectiveNoFileComp},
		{"subcommand prefix", []string{first}, "st", []string{"start", "stop"}, cobra.ShellCompDirectiveNoFileComp},
		{"dirs fall back to files", []string{first, "start"}, "", nil, cobra.ShellCompDirectiveDefault},
	}
	for _, tc := range cases {
		got, directive := completeArgs(nil, tc.args, tc.toComplete)
		if !slices.Equal(got, tc.want) || directive != tc.directive {
			t.Errorf("%s: completeArgs(%v, %q) = %v, %v; want %v, %v",
				tc.name, tc.args, tc.toComplete, got, directive, tc.want, tc.directive)
		}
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
