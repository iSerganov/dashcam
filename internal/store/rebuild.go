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
)

// errKeptWAL is returned when closing the new index left its WAL, which holds pages the index
// file may still need.
var errKeptWAL = errors.New("closing the new index left its WAL")

// Rebuild builds the index of the store in dataDir again from the segments of its chains, which
// hold every record: each event, the last summary of each session, the retention records, and
// each chain's head.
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
	ix, err := index.Open(ctx, temp)
	if err != nil {
		return 0, err
	}
	skipped, err := fill(ctx, ix, dataDir)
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

// An indexer adds the records of one chain to an index the way the writer did: events in
// batches, each session's latest summary, the retention records, and the chain's head. It skips a
// line that holds no record it can decode, and counts it.
type indexer struct {
	ix      *index.Index
	chain   string
	batch   []index.Entry
	head    string
	skipped int
}

func (x *indexer) add(ctx context.Context, loc segment.Location, line []byte) error {
	x.head = hashOr(line, x.head)
	switch rec := decode(line).(type) {
	case *event.Event:
		x.batch = append(x.batch, index.Entry{Event: rec, Segment: loc.Segment, Offset: loc.Offset})
		if len(x.batch) == rebuildBatch {
			return x.flush(ctx)
		}
	case *event.SessionRecord:
		return x.ix.UpsertSession(ctx, rec, loc.Segment)
	case *event.RetentionRecord:
		return x.ix.SetRetention(ctx, rec, loc.Segment)
	case *event.SummaryRecord:
		// Summary records are in the chain only: no query reads them.
	default:
		x.skipped++
	}
	return nil
}

func (x *indexer) flush(ctx context.Context) error {
	// Every flush records the head, including the last, which may hold no events when the store
	// ends with session summaries. With no hash seen, there is nothing to record.
	if x.head == "" {
		return nil
	}
	err := x.ix.InsertEvents(ctx, x.chain, x.batch, x.head)
	x.batch = x.batch[:0]
	return err
}

// decode returns the event, session summary or retention record a line holds, or nil when the
// line holds no record it can read.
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
	default:
		return nil
	}
	if json.Unmarshal(line, rec) != nil {
		return nil
	}
	return rec
}

// hashOr returns the hash of a sealed line, or head when the line has none.
func hashOr(line []byte, head string) string {
	if hash, err := chain.HashOf(line); err == nil {
		return hash
	}
	return head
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
