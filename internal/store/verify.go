package store

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// ErrNoIndex is returned by Verify for a store without an index.
var ErrNoIndex = errors.New("no index, so the chain head is unknown and lines deleted at the end would go unnoticed")

// Verification is what Verify found in an intact chain.
type Verification struct {
	// Records counts the lines checked, from the anchor on, and Segments the segments read.
	Records, Segments int
	// Head is the chain head the index records, "" before the first record.
	Head string
	// Anchor is what the chain's first record links to: chain.Genesis, or where the latest
	// retention left the chain.
	Anchor string
	// Pending counts the lines before the anchor, in segments a retention recorded but a crash
	// kept it from removing. The next Retain removes them.
	Pending int
	// Unindexed counts the records after the head, written to the segments but not indexed yet.
	Unindexed int
}

// Verify reads every segment of the store in dataDir, checks each record's hash and its link to
// the record before, checks that the chain starts at its anchor, and checks that it reaches the
// head the index records. A store with no records and no head is intact. It fails on the first
// break, and never writes to the store.
func Verify(ctx context.Context, dataDir string) (Verification, error) {
	res, err := readChainEnds(ctx, IndexPath(dataDir))
	if err != nil {
		return Verification{}, err
	}
	sc := &chainScan{v: chain.NewVerifier(res.Anchor, res.Head), res: &res}
	if err := segment.Scan(EventsDir(dataDir), sc.visit); err != nil {
		return Verification{}, err
	}
	switch {
	case !sc.started && res.Pending > 0:
		return Verification{}, fmt.Errorf("%w: no record links to %s, so records were removed from the start "+
			"of the chain without a retention record", chain.ErrBrokenLink, res.Anchor)
	case !sc.started && res.Head == "":
		return res, nil
	}
	if res.Unindexed, err = sc.v.End(); err != nil {
		return Verification{}, fmt.Errorf("chain broken after %d records: %w", res.Records, err)
	}
	return res, nil
}

type chainScan struct {
	v       *chain.Verifier
	res     *Verification
	started bool
	current string
	line    int
}

func (sc *chainScan) visit(loc segment.Location, l []byte) error {
	if loc.Segment != sc.current {
		sc.res.Segments, sc.line, sc.current = sc.res.Segments+1, 0, loc.Segment
	}
	sc.line++
	if !sc.started {
		prev, err := chain.PrevOf(l)
		if err != nil {
			return fmt.Errorf("chain broken at %s line %d: %w", loc.Segment, sc.line, err)
		}
		if sc.started = prev == sc.res.Anchor; !sc.started {
			sc.res.Pending++
			return nil
		}
	}
	if err := sc.v.Check(l); err != nil {
		return fmt.Errorf("chain broken at %s line %d: %w", loc.Segment, sc.line, err)
	}
	sc.res.Records++
	return nil
}

// readChainEnds reads the head and the anchor the chain must start at from the index.
func readChainEnds(ctx context.Context, path string) (res Verification, err error) {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return Verification{}, ErrNoIndex
	}
	ix, err := index.OpenReadOnly(ctx, path)
	if err != nil {
		return Verification{}, err
	}
	defer func() { err = errors.Join(err, ix.Close()) }()
	if res.Head, err = ix.Head(ctx); err != nil {
		return Verification{}, err
	}
	latest, _, err := ix.Retention(ctx)
	if err != nil {
		return Verification{}, err
	}
	res.Anchor = chain.Genesis
	if latest != nil {
		res.Anchor = latest.Anchor
	}
	return res, nil
}
