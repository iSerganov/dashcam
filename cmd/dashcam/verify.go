package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

var errNoIndex = errors.New("no index, so the chain head is unknown and lines deleted at the end would go unnoticed")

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
	head, anchor, err := readIndex(ctx, store.IndexPath(dataDir))
	if err != nil {
		return err
	}
	sc := &chainScan{v: chain.NewVerifier(anchor, head), anchor: anchor}
	if err := segment.Scan(store.EventsDir(dataDir), sc.visit); err != nil {
		return err
	}
	if !sc.started {
		return fmt.Errorf("%w: no record links to %s, so records were removed from the start of the chain "+
			"without a retention record", chain.ErrBrokenLink, anchor)
	}
	after, err := sc.v.End()
	if err != nil {
		return fmt.Errorf("chain broken after %d records: %w", sc.records, err)
	}

	lines := []string{fmt.Sprintf("chain intact: %d records in %d segments, ending at head %s", sc.records, sc.segments, head)}
	if anchor != chain.Genesis {
		lines = append(lines, fmt.Sprintf("chain starts at %s, where the last retention left it", anchor))
	}
	if sc.pending > 0 {
		lines = append(lines, fmt.Sprintf("%d records before it are waiting for retention to remove them", sc.pending))
	}
	if after > 0 {
		lines = append(lines, fmt.Sprintf("%d records after the head are not indexed yet", after))
	}
	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

type chainScan struct {
	v        *chain.Verifier
	anchor   string
	started  bool
	current  string
	line     int
	segments int
	records  int
	pending  int
}

func (sc *chainScan) visit(loc segment.Location, l []byte) error {
	if loc.Segment != sc.current {
		sc.segments, sc.line, sc.current = sc.segments+1, 0, loc.Segment
	}
	sc.line++
	// Lines before the anchor are in segments a retention recorded but a crash kept it from
	// removing. The next retention removes them.
	if !sc.started {
		prev, err := chain.PrevOf(l)
		if err != nil {
			return fmt.Errorf("chain broken at %s line %d: %w", loc.Segment, sc.line, err)
		}
		if sc.started = prev == sc.anchor; !sc.started {
			sc.pending++
			return nil
		}
	}
	if err := sc.v.Check(l); err != nil {
		return fmt.Errorf("chain broken at %s line %d: %w", loc.Segment, sc.line, err)
	}
	sc.records++
	return nil
}

func readIndex(ctx context.Context, path string) (head, anchor string, err error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return "", "", errNoIndex
	}
	ix, err := index.OpenReadOnly(ctx, path)
	if err != nil {
		return "", "", err
	}
	defer func() { err = errors.Join(err, ix.Close()) }()
	// The chain must start at genesis, or where the last retention left it.
	if head, err = ix.Head(ctx); err != nil {
		return "", "", err
	}
	latest, _, err := ix.Retention(ctx)
	if err != nil {
		return "", "", err
	}
	anchor = chain.Genesis
	if latest != nil {
		anchor = latest.Anchor
	}
	return head, anchor, nil
}
