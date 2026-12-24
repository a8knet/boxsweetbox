package main

import (
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"bsb/internal/spec"
)

// newBoxesCmd builds the root command that lists the configured boxes.
func newBoxesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "boxes",
		Short: "List configured boxes, sorted alphabetically",
		Args:  usageArgs(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := rejectNoopOutputFlags(cmd); err != nil {
				return err
			}
			return writeBoxes(cmd.OutOrStdout(), spec.Boxes())
		},
	}
}

// writeBoxes writes box names one per line in alphabetical order. It sorts a
// clone so rendering does not mutate the caller's slice.
func writeBoxes(out io.Writer, boxes []string) error {
	sorted := slices.Clone(boxes)
	slices.Sort(sorted)
	for _, box := range sorted {
		if _, err := fmt.Fprintln(out, box); err != nil {
			return err
		}
	}
	return nil
}
