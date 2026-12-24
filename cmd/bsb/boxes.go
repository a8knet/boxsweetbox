package main

import (
	"fmt"
	"io"
	"slices"

	"github.com/spf13/cobra"

	"bsb/internal/spec"
)

// newBoxesCmd lists configured box names, or prints one box's embedded spec
// when given a box arg.
func newBoxesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "boxes [box]",
		Short: "List configured boxes or print one box spec",
		Long:  "List configured box names sorted alphabetically, or print the embedded spec JSON of the given box.",
		Args: usageArgs(cobra.MatchAll(
			cobra.MaximumNArgs(1),
			validateBoxArg,
		)),
		ValidArgsFunction: func(_ *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return completeBoxNames(toComplete), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := rejectNoopOutputFlags(cmd); err != nil {
				return err
			}
			if len(args) == 1 {
				data, err := spec.JSON(args[0])
				if err != nil {
					return err
				}
				fmt.Fprint(cmd.OutOrStdout(), string(data))
				return nil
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
