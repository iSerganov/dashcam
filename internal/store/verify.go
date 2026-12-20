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

// Verification is what Verify found in one intact chain.
type Verification struct {
	// Chain names the chain: "" for the main one, else the level its folder holds, such as "info".
	Chain string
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

// Verify checks every chain of the store in dataDir: it reads each segment, checks each record's
// hash and its link to the record before, checks that the chain starts at its anchor, and checks
// that it reaches the head the index records. A chain with no records and no head is intact, and
// so is a missing chain folder whose head the index does not record. It returns one Verification
// per chain folder, lowest level first, fails on the first break, and never writes to the store.
func Verify(ctx context.Context, dataDir string) (_ []Verification, err error) {
	if _, err := os.Stat(IndexPath(dataDir)); errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoIndex
	}
	ix, err := index.OpenReadOnly(ctx, IndexPath(dataDir))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, ix.Close()) }()
	var out []Verification
	for _, c := range chains {
		res, found, err := verifyChain(ctx, ix, dataDir, c)
		if err != nil {
			return nil, fmt.Errorf("chain %q: %w", c, err)
		}
		if found {
			out = append(out, res)
		}
	}
	return out, nil
}

// verifyChain verifies chain c, and reports false when the chain has no folder.
func verifyChain(ctx context.Context, ix *index.Index, dataDir, c string) (Verification, bool, error) {
	res, err := readChainEnds(ctx, ix, c)
	if err != nil {
		return Verification{}, false, err
	}
	switch _, err := os.Stat(chainDir(dataDir, c)); {
	case errors.Is(err, fs.ErrNotExist) && res.Head == "":
		return Verification{}, false, nil
	case errors.Is(err, fs.ErrNotExist):
		return Verification{}, false, fmt.Errorf("%w: the index records head %s, but the chain's folder is gone", chain.ErrHeadMismatch, res.Head)
	case err != nil:
		return Verification{}, false, err
	}
	sc := &chainScan{v: chain.NewVerifier(res.Anchor, res.Head), res: &res}
	if err := scanChain(dataDir, c, segment.Location{}, sc.visit); err != nil {
		return Verification{}, false, err
	}
	switch {
	case !sc.started && res.Pending > 0:
		return Verification{}, false, fmt.Errorf("%w: no record links to %s, so records were removed from the start "+
			"of the chain without a retention record", chain.ErrBrokenLink, res.Anchor)
	case !sc.started && res.Head == "":
		return res, true, nil
	}
	if res.Unindexed, err = sc.v.End(); err != nil {
		return Verification{}, false, fmt.Errorf("chain broken after %d records: %w", res.Records, err)
	}
	return res, true, nil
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

// readChainEnds reads the head of chain c and the anchor it must start at from the index.
func readChainEnds(ctx context.Context, ix *index.Index, c string) (Verification, error) {
	res := Verification{Chain: c, Anchor: chain.Genesis}
	head, err := ix.Head(ctx, c)
	if err != nil {
		return Verification{}, err
	}
	res.Head = head.Hash
	latest, ok, err := ix.RetentionOf(ctx, c)
	if err != nil {
		return Verification{}, err
	}
	if ok {
		res.Anchor = latest.Anchor
	}
	return res, nil
}
