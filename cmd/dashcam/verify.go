package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

func newVerifyCmd() *cobra.Command {
	dataDir := store.DefaultDataDir
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check that no stored record was edited, deleted or reordered",
		Long: "verify reads every segment, checks each record's hash and its link to the record before, " +
			"checks that the chain starts at genesis or where the last retention left it, " +
			"and checks that it reaches the head recorded in the index. It exits 1 on the first break.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return verify(cmd.Context(), cmd.OutOrStdout(), dataDir)
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", dataDir, "folder holding the events and the index")
	return cmd
}

func verify(ctx context.Context, out io.Writer, dataDir string) error {
	res, err := store.Verify(ctx, dataDir)
	if err != nil {
		return err
	}
	if res.Records == 0 {
		_, err = fmt.Fprintln(out, "chain intact: the store holds no records yet")
		return err
	}
	lines := []string{fmt.Sprintf("chain intact: %d records in %d segments, ending at head %s", res.Records, res.Segments, res.Head)}
	if res.Anchor != chain.Genesis {
		lines = append(lines, fmt.Sprintf("chain starts at %s, where the last retention left it", res.Anchor))
	}
	if res.Pending > 0 {
		lines = append(lines, fmt.Sprintf("%d records before it are waiting for retention to remove them", res.Pending))
	}
	if res.Unindexed > 0 {
		lines = append(lines, fmt.Sprintf("%d records after the head are not indexed yet", res.Unindexed))
	}
	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}
