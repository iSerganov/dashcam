package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

const (
	defaultDataDir = "/Library/Application Support/Dashcam"
	eventsDir      = "events"
	indexFile      = "index.db"
)

var errNoIndex = errors.New("no index, so the chain head is unknown and lines deleted at the end would go unnoticed")

func newVerifyCmd() *cobra.Command {
	dataDir := defaultDataDir
	cmd := &cobra.Command{
		Use:   "verify",
		Short: "Check that no stored record was edited, deleted or reordered",
		Long: "verify reads every segment, checks each record's hash and its link to the record before, " +
			"and checks that the chain reaches the head recorded in the index. It exits 1 on the first break.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return verify(cmd.Context(), cmd.OutOrStdout(), dataDir)
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", dataDir, "folder holding the events and the index")
	return cmd
}

func verify(ctx context.Context, out io.Writer, dataDir string) error {
	head, err := readHead(ctx, filepath.Join(dataDir, indexFile))
	if err != nil {
		return err
	}
	v := chain.NewVerifier("", head)
	records, segments, line, current := 0, 0, 0, ""
	err = segment.Scan(filepath.Join(dataDir, eventsDir), func(loc segment.Location, l []byte) error {
		seg := loc.Segment
		if seg != current {
			segments, line, current = segments+1, 0, seg
		}
		line++
		if err := v.Check(l); err != nil {
			return fmt.Errorf("chain broken at %s line %d: %w", seg, line, err)
		}
		records++
		return nil
	})
	if err != nil {
		return err
	}
	after, err := v.End()
	if err != nil {
		return fmt.Errorf("chain broken after %d records: %w", records, err)
	}

	_, err = fmt.Fprintf(out, "chain intact: %d records in %d segments, ending at head %s\n", records, segments, head)
	if err == nil && v.Anchor() != chain.Genesis {
		_, err = fmt.Fprintf(out, "chain starts at %s: the segments before it were dropped\n", v.Anchor())
	}
	if err == nil && after > 0 {
		_, err = fmt.Fprintf(out, "%d records after the head are not indexed yet\n", after)
	}
	return err
}

func readHead(ctx context.Context, path string) (string, error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return "", errNoIndex
	}
	ix, err := index.OpenReadOnly(ctx, path)
	if err != nil {
		return "", err
	}
	head, err := ix.Head(ctx)
	return head, errors.Join(err, ix.Close())
}
