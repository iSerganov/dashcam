package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/termcolor"
)

func newVerifyCmd(a *app) *cobra.Command {
	return &cobra.Command{
		Use:   "verify",
		Short: "Check that no stored record was edited, deleted or reordered",
		Long: "verify checks each level's hash chain: it reads every segment, checks each record's hash and its " +
			"link to the record before, checks that the chain starts at genesis or where the last retention left it, " +
			"and checks that it reaches the head recorded in the index. It exits 1 on the first break.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return verify(cmd.Context(), cmd.OutOrStdout(), a.dataDir, a.color)
		},
	}
}

func verify(ctx context.Context, out io.Writer, dataDir string, color bool) error {
	results, err := store.Verify(ctx, dataDir)
	if err != nil {
		return err
	}
	var lines []string
	for _, res := range results {
		if res.Records > 0 || res.Head != "" {
			lines = append(lines, chainReport(res, color)...)
		}
	}
	if len(lines) == 0 {
		lines = []string{termcolor.Paint("chain intact", termcolor.Green, color) + ": the store holds no records yet"}
	}
	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

// chainReport describes one intact chain, named by its level, or "main" for the chain that holds
// CRITICAL events and the session records.
func chainReport(res store.Verification, color bool) []string {
	name := cmp.Or(res.Chain, "main")
	intact := termcolor.Paint(name+" chain intact", termcolor.Green, color)
	lines := []string{fmt.Sprintf("%s: %d records in %d segments, ending at head %s", intact, res.Records, res.Segments, res.Head)}
	if res.Anchor != chain.Genesis {
		lines = append(lines, fmt.Sprintf("  starts at %s, where the last retention left it", res.Anchor))
	}
	if res.Pending > 0 {
		lines = append(lines, fmt.Sprintf("  %d records before it are waiting for retention to remove them", res.Pending))
	}
	if res.Unindexed > 0 {
		lines = append(lines, fmt.Sprintf("  %d records after the head are not indexed yet", res.Unindexed))
	}
	return lines
}
