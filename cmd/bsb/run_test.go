package main

import (
	"strings"
	"testing"
)

func TestMatchContainerID(t *testing.T) {
	names := []string{"bsb-vibe-proj-a1b2c3d4", "bsb-vibe-other-e5f6a7b8"}
	cases := []struct {
		name    string
		names   []string
		id      string
		want    string
		wantErr bool
	}{
		{"full name", names, "bsb-vibe-proj-a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"digest", names, "a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"slug and digest", names, "proj-a1b2c3d4", "bsb-vibe-proj-a1b2c3d4", false},
		{"no match", names, "deadbeef", "", true},
		{"empty list", nil, "a1b2c3d4", "", true},
		{"ambiguous digest", []string{"bsb-vibe-a-deadbeef", "bsb-vibe-b-deadbeef"}, "deadbeef", "", true},
	}
	for _, tc := range cases {
		got, err := matchContainerID(tc.names, tc.id)
		if tc.wantErr {
			if err == nil {
				t.Errorf("%s: matchContainerID(%v, %q) = %q, want error", tc.name, tc.names, tc.id, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got != tc.want {
			t.Errorf("%s: matchContainerID(%v, %q) = %q, want %q", tc.name, tc.names, tc.id, got, tc.want)
		}
	}

	// the ambiguous error lists the candidates so the user can pick one
	_, err := matchContainerID([]string{"bsb-vibe-a-deadbeef", "bsb-vibe-b-deadbeef"}, "deadbeef")
	if err == nil || !strings.Contains(err.Error(), "bsb-vibe-a-deadbeef") {
		t.Errorf("ambiguous error = %v, want it to list the candidates", err)
	}
}
