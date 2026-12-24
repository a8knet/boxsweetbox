package main

import (
	"bytes"
	"strings"
	"testing"

	"bsb/internal/spec"
)

func TestBoxesCommand(t *testing.T) {
	out, err := execRoot(t, "boxes")
	if err != nil {
		t.Fatalf("bsb boxes: %v", err)
	}
	want := strings.Join(spec.Boxes(), "\n")
	if want != "" {
		want += "\n"
	}
	if out != want {
		t.Errorf("bsb boxes output = %q, want %q", out, want)
	}
}

func TestWriteBoxes(t *testing.T) {
	cases := []struct {
		name  string
		boxes []string
		want  string
	}{
		{
			name:  "sorted alphabetically",
			boxes: []string{"zeta", "alpha", "middle"},
			want:  "alpha\nmiddle\nzeta\n",
		},
		{
			name:  "empty configuration",
			boxes: []string{},
			want:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writeBoxes(&out, tc.boxes); err != nil {
				t.Fatalf("writeBoxes: %v", err)
			}
			if out.String() != tc.want {
				t.Errorf("writeBoxes output = %q, want %q", out.String(), tc.want)
			}
		})
	}
}
