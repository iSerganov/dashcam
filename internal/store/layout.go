// Package store joins the two halves of the store: the segments, which hold every record in one
// hash chain per level, and the index, which finds them. It fixes where both live inside a data
// folder.
package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

// DefaultDataDir is where dashcamd keeps the store.
const DefaultDataDir = "/Library/Application Support/Dashcam"

// EventsDir returns the folder that holds the segments of the store in dataDir.
func EventsDir(dataDir string) string {
	return filepath.Join(dataDir, "events")
}

// chains are the hash chains of a store, lowest level first: one per level below CRITICAL, each
// in its own folder under EventsDir, then the main chain, "", in EventsDir itself. The main chain
// holds CRITICAL events and every record that is not an event. chainOf indexes it by level.
var chains = []string{infoChain, lowChain, mediumChain, highChain, mainChain}

// The names of the chains, as their folders and the index name them.
const (
	infoChain   = "info"
	lowChain    = "low"
	mediumChain = "medium"
	highChain   = "high"
	mainChain   = ""
)

// chainOf returns the chain rec is written to. A retention record names its own.
func chainOf(rec chain.Record) string {
	switch r := rec.(type) {
	case *event.Event:
		if r.Level >= event.LevelInfo && r.Level < event.LevelCritical {
			return chains[r.Level]
		}
	case *event.RetentionRecord:
		return r.Chain
	}
	return ""
}

func chainDir(dataDir, name string) string {
	return filepath.Join(EventsDir(dataDir), name)
}

// existingChains returns the chains of the store in dataDir that have a folder. A store written
// before the levels had chains of their own has only the main one.
func existingChains(dataDir string) ([]string, error) {
	var found []string
	for _, c := range chains {
		_, err := os.Stat(chainDir(dataDir, c))
		switch {
		case err == nil:
			found = append(found, c)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("find chain %q: %w", c, err)
		}
	}
	return found, nil
}

// scanChain is segment.ScanFrom over chain c, with segments named as the index names them.
func scanChain(dataDir, c string, from segment.Location, fn func(loc segment.Location, line []byte) error) error {
	from.Segment = strings.TrimPrefix(from.Segment, index.SegmentName(c, ""))
	return segment.ScanFrom(chainDir(dataDir, c), from, func(loc segment.Location, line []byte) error {
		loc.Segment = index.SegmentName(c, loc.Segment)
		return fn(loc, line)
	})
}

// IndexPath returns the path of the index of the store in dataDir.
func IndexPath(dataDir string) string {
	return filepath.Join(dataDir, "index.db")
}

// DiskSize returns how many bytes the files in dataDir take: the segments, the index and its
// journal. A file removed while it walks, as retention does, counts as nothing. It needs only
// read access.
func DiskSize(dataDir string) (int64, error) {
	var size int64
	err := filepath.WalkDir(dataDir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		n, err := fileSize(d)
		size += n
		return err
	})
	return size, err
}

// fileSize is the size of the file d names, or 0 when the file is gone.
func fileSize(d fs.DirEntry) (int64, error) {
	info, err := d.Info()
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
