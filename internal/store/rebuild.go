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
	eventPrefix   = []byte(`{"record_type":"` + event.RecordTypeEvent + `"`)
	sessionPrefix = []byte(`{"record_type":"` + event.RecordTypeSession + `"`)
)

// Rebuild builds the index of the store in dataDir again from its segments, which hold every
// record: each event, the last summary of each session, and the chain head. The new index is
// written beside the old one and replaces it only once complete, so a failed rebuild leaves the
// old index as it was. The caller must hold the store's writer, so no record is appended
// meanwhile.
func Rebuild(ctx context.Context, dataDir string) error {
	final := IndexPath(dataDir)
	temp := final + ".rebuild"
	if err := removeFiles(temp, temp+"-wal", temp+"-shm"); err != nil {
		return err
	}
	ix, err := index.Open(ctx, temp)
	if err != nil {
		return err
	}
	if err := fill(ctx, ix, EventsDir(dataDir)); err != nil {
		return errors.Join(fmt.Errorf("rebuild index: %w", err), ix.Close(), removeFiles(temp, temp+"-wal", temp+"-shm"))
	}
	if err := ix.Close(); err != nil {
		return fmt.Errorf("rebuild index: %w", err)
	}
	// The old index's WAL must go before the rename, or SQLite would replay it into the new file.
	// The new index was closed cleanly, so it has no WAL of its own.
	if err := removeFiles(final+"-wal", final+"-shm"); err != nil {
		return err
	}
	if err := os.Rename(temp, final); err != nil {
		return fmt.Errorf("replace index: %w", err)
	}
	return syncDir(filepath.Dir(final))
}

func fill(ctx context.Context, ix *index.Index, eventsDir string) error {
	x := &indexer{ix: ix}
	err := segment.Scan(eventsDir, func(loc segment.Location, line []byte) error {
		return x.add(ctx, loc, line)
	})
	if err != nil {
		return err
	}
	return x.flush(ctx)
}

// An indexer adds records to an index the way the writer did: events in batches, each session's
// latest summary, and the chain head.
type indexer struct {
	ix    *index.Index
	batch []index.Entry
	head  string
}

func (x *indexer) add(ctx context.Context, loc segment.Location, line []byte) error {
	var err error
	if x.head, err = chain.HashOf(line); err != nil {
		return fmt.Errorf("%s offset %d: %w", loc.Segment, loc.Offset, err)
	}
	switch {
	case bytes.HasPrefix(line, eventPrefix):
		ev := &event.Event{}
		if err := json.Unmarshal(line, ev); err != nil {
			return fmt.Errorf("%s offset %d: %w", loc.Segment, loc.Offset, err)
		}
		x.batch = append(x.batch, index.Entry{Event: ev, Segment: loc.Segment, Offset: loc.Offset})
		if len(x.batch) == rebuildBatch {
			return x.flush(ctx)
		}
		return nil
	case bytes.HasPrefix(line, sessionPrefix):
		var rec event.SessionRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("%s offset %d: %w", loc.Segment, loc.Offset, err)
		}
		return x.ix.UpsertSession(ctx, &rec)
	}
	return fmt.Errorf("%s offset %d: unknown record type", loc.Segment, loc.Offset)
}

func (x *indexer) flush(ctx context.Context) error {
	// Every flush records the head, including the last, which may hold no events when the store
	// ends with session summaries. With no record added, there is nothing to record.
	if x.head == "" {
		return nil
	}
	err := x.ix.InsertEvents(ctx, x.batch, x.head)
	x.batch = x.batch[:0]
	return err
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
