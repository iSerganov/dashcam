package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

const rebuildBatch = 1000

// Every record's JSON starts with its record_type, so a line's type is known before decoding it.
var (
	eventPrefix     = []byte(`{"record_type":"` + event.RecordTypeEvent + `"`)
	sessionPrefix   = []byte(`{"record_type":"` + event.RecordTypeSession + `"`)
	retentionPrefix = []byte(`{"record_type":"` + event.RecordTypeRetention + `"`)
	summaryPrefix   = []byte(`{"record_type":"` + event.RecordTypeSummary + `"`)
	pausePrefix     = []byte(`{"record_type":"` + event.RecordTypePause + `"`)
)

// errKeptWAL is returned when closing the new index left its WAL, which holds pages the index
// file may still need.
var errKeptWAL = errors.New("closing the new index left its WAL")

// Rebuild builds the index of the store in dataDir again from the segments of its chains, which
// hold every record: each event, the last summary of each session, the retention records, the
// pauses, and each chain's head.
// It skips a line that does not hold a record it can decode, so one damaged line does not leave the store
// without an index, and returns how many lines it skipped. The head is the hash of the last line
// that has one, skipped or not.
//
// The new index is written beside the old one and replaces it only once complete, so a failed
// rebuild leaves the old index as it was. The caller must hold the store's writer, so no record
// is appended meanwhile, and nothing may have the index open for writing: a handle opened before
// the rebuild would go on writing to the replaced file.
func Rebuild(ctx context.Context, dataDir string) (int, error) {
	final := IndexPath(dataDir)
	temp := final + ".rebuild"
	if err := removeIndex(temp); err != nil {
		return 0, err
	}
	ix, err := index.Create(ctx, temp)
	if err != nil {
		return 0, err
	}
	skipped, err := fill(ctx, ix, dataDir)
	if err == nil {
		err = ix.CreateIndexes(ctx)
	}
	if err != nil {
		return 0, errors.Join(fmt.Errorf("rebuild index: %w", err), ix.Close(), removeIndex(temp))
	}
	if err := ix.Close(); err != nil {
		return 0, fmt.Errorf("rebuild index: %w", err)
	}
	if err := replace(temp, final); err != nil {
		return 0, errors.Join(err, removeIndex(temp))
	}
	return skipped, nil
}

func fill(ctx context.Context, ix *index.Index, dataDir string) (int, error) {
	found, err := existingChains(dataDir)
	if err != nil {
		return 0, err
	}
	skipped := 0
	for _, c := range found {
		x := &indexer{ix: ix, chain: c}
		err := scanChain(dataDir, c, segment.Location{}, func(loc segment.Location, line []byte) error {
			return x.add(ctx, loc, line)
		})
		if err == nil {
			err = x.flush(ctx)
		}
		if err != nil {
			return 0, fmt.Errorf("chain %q: %w", c, err)
		}
		skipped += x.skipped
	}
	return skipped, nil
}

// An indexer adds the records of one chain to an index the way the writer did: the events, each
// session's latest summary, the retention records and the pause records, with the chain's head,
// in batches of rebuildBatch records, each in one transaction. It skips a line that holds no
// record it can decode, and counts it. The head is the last line that has a hash, skipped or not.
type indexer struct {
	ix    *index.Index
	chain string
	batch index.Batch
	// head is the chain's head after the lines added so far, and indexed the one the index holds.
	head, indexed index.Head
	skipped       int
}

func (x *indexer) add(ctx context.Context, loc segment.Location, line []byte) error {
	if hash, err := chain.HashOf(line); err == nil {
		x.head = index.Head{Hash: hash, Segment: loc.Segment, Offset: loc.Offset}
	}
	if !addRecord(&x.batch, decode(line), loc) {
		x.skipped++
	}
	if x.records() >= rebuildBatch {
		return x.flush(ctx)
	}
	return nil
}

func (x *indexer) records() int {
	return len(x.batch.Events) + len(x.batch.Sessions) + len(x.batch.Retentions) + len(x.batch.Pauses)
}

func (x *indexer) flush(ctx context.Context) error {
	if x.head == x.indexed && x.records() == 0 {
		return nil
	}
	x.batch.Heads = map[string]index.Head{x.chain: x.head}
	if err := x.ix.Write(ctx, x.batch); err != nil {
		return err
	}
	x.batch, x.indexed = index.Batch{Events: x.batch.Events[:0]}, x.head
	return nil
}

// addRecord adds rec, whose line starts at loc, to b, and reports false when rec is not a record
// the store writes. A summary record is in the chain only: no query reads it.
func addRecord(b *index.Batch, rec chain.Record, loc segment.Location) bool {
	switch r := rec.(type) {
	case *event.Event:
		b.Events = append(b.Events, index.Entry{Event: r, Segment: loc.Segment, Offset: loc.Offset})
	case *event.SessionRecord:
		b.Sessions = append(b.Sessions, index.SessionLine{Record: r, Segment: loc.Segment})
	case *event.RetentionRecord:
		b.Retentions = append(b.Retentions, index.RetentionLine{Record: r, Segment: loc.Segment})
	case *event.PauseRecord:
		b.Pauses = append(b.Pauses, index.PauseLine{Record: r, Segment: loc.Segment})
	case *event.SummaryRecord:
	default:
		return false
	}
	return true
}

func decode(line []byte) chain.Record {
	var rec chain.Record
	switch {
	case bytes.HasPrefix(line, eventPrefix):
		rec = &event.Event{}
	case bytes.HasPrefix(line, sessionPrefix):
		rec = &event.SessionRecord{}
	case bytes.HasPrefix(line, retentionPrefix):
		rec = &event.RetentionRecord{}
	case bytes.HasPrefix(line, summaryPrefix):
		rec = &event.SummaryRecord{}
	case bytes.HasPrefix(line, pausePrefix):
		rec = &event.PauseRecord{}
	default:
		return nil
	}
	if json.Unmarshal(line, rec) != nil {
		return nil
	}
	return rec
}

// replace renames the closed index at temp over final. The old index's WAL goes first, or SQLite
// would replay it into the new file. The new index must have none of its own: a final checkpoint
// that failed leaves the WAL beside temp, and the rename would leave it behind.
func replace(temp, final string) error {
	switch _, err := os.Stat(temp + "-wal"); {
	case err == nil:
		return errKeptWAL
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("check the new index's WAL: %w", err)
	}
	if err := removeFiles(walFiles(final)...); err != nil {
		return err
	}
	if err := os.Rename(temp, final); err != nil {
		return fmt.Errorf("replace index: %w", err)
	}
	return syncDir(filepath.Dir(final))
}

// walFiles are the files SQLite keeps beside a database in WAL mode.
func walFiles(db string) []string {
	return []string{db + "-wal", db + "-shm"}
}

func removeIndex(path string) error {
	return removeFiles(append(walFiles(path), path)...)
}

func removeFiles(paths ...string) error {
	for _, p := range paths {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", p, err)
		}
	}
	return nil
}

func syncDir(dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
