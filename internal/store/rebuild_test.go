package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

type RebuildSuite struct {
	suite.Suite

	dir string
}

func TestRebuildSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RebuildSuite))
}

func (s *RebuildSuite) SetupTest() {
	s.dir = s.T().TempDir()
}

func (s *RebuildSuite) SetupSubTest() {
	s.SetupTest()
}

type indexSnapshot struct {
	rows     []index.Row
	counts   map[index.GroupBy][]index.Group
	sessions []event.SessionRecord
	head     string
}

func (s *RebuildSuite) TestRebuildGivesTheIndexTheWriterBuilt() {
	cases := []struct {
		name       string
		damage     func()
		wantGoneOf []string
	}{
		{"rebuilding an intact index changes nothing", func() {}, nil},
		{"lost index is built again", func() { s.Require().NoError(os.Remove(IndexPath(s.dir))) }, nil},
		{
			name:       "leftover of an interrupted rebuild is replaced",
			damage:     func() { s.Require().NoError(os.WriteFile(IndexPath(s.dir)+".rebuild", []byte("partial"), 0o600)) },
			wantGoneOf: []string{".rebuild"},
		},
		{
			name:       "old index's WAL is removed, so SQLite cannot replay it into the new index",
			damage:     func() { s.Require().NoError(os.WriteFile(IndexPath(s.dir)+"-wal", []byte("stale"), 0o600)) },
			wantGoneOf: []string{"-wal", "-shm"},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			want := s.snapshot()
			c.damage()

			s.Require().NoError(Rebuild(s.T().Context(), s.dir))

			s.Equal(want, s.snapshot())
			for _, suffix := range c.wantGoneOf {
				s.NoFileExists(IndexPath(s.dir) + suffix)
			}
		})
	}
}

func (s *RebuildSuite) TestRebuildLeavesTheOldIndexWhenASegmentCannotBeRead() {
	s.writeStore()
	want := s.snapshot()
	s.Require().NoError(os.WriteFile(filepath.Join(EventsDir(s.dir), "events-00000099-2026112723.ndjson"), []byte("not a record\n"), 0o600))

	s.Require().Error(Rebuild(s.T().Context(), s.dir))
	s.Equal(want, s.snapshot())
	s.NoFileExists(IndexPath(s.dir) + ".rebuild")
}

// writeStore records synthetic events over a few hours, as dashcamd would: each batch appended
// to the segments and indexed. The session summaries come last, one of them twice, so the
// rebuilt index must keep each session's last summary.
func (s *RebuildSuite) writeStore() {
	ctx := context.Background()
	g := synth.New(7, time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC))
	var clock time.Time
	w, err := segment.Open(EventsDir(s.dir), func() time.Time { return clock })
	s.Require().NoError(err)
	ix, err := index.Open(ctx, IndexPath(s.dir))
	s.Require().NoError(err)

	for range 8 {
		evs := make([]*event.Event, 250)
		recs := make([]chain.Record, len(evs))
		for i := range evs {
			evs[i] = g.Next()
			recs[i] = evs[i]
		}
		clock = evs[len(evs)-1].Time
		locs, err := w.Append(recs...)
		s.Require().NoError(err)
		entries := make([]index.Entry, len(evs))
		for i, ev := range evs {
			entries[i] = index.Entry{Event: ev, Segment: locs[i].Segment, Offset: locs[i].Offset}
		}
		s.Require().NoError(ix.InsertEvents(ctx, entries, w.Head()))
	}

	sessions := g.Sessions()
	updated := *sessions[0]
	updated.WorstScore, updated.Ended = 99, clock
	for _, rec := range append(sessions, &updated) {
		_, err := w.Append(rec)
		s.Require().NoError(err)
		s.Require().NoError(ix.UpsertSession(ctx, rec))
	}
	s.Require().NoError(ix.InsertEvents(ctx, nil, w.Head()))
	s.Require().NoError(w.Close())
	s.Require().NoError(ix.Close())
}

func (s *RebuildSuite) snapshot() indexSnapshot {
	ctx := context.Background()
	ix, err := index.OpenReadOnly(ctx, IndexPath(s.dir))
	s.Require().NoError(err)
	defer func() { s.Require().NoError(ix.Close()) }()

	snap := indexSnapshot{counts: map[index.GroupBy][]index.Group{}}
	q := index.Query{Ascending: true, Limit: 1000}
	for {
		rows, err := ix.Query(ctx, q)
		s.Require().NoError(err)
		snap.rows = append(snap.rows, rows...)
		if len(rows) < q.Limit {
			break
		}
		q.After = &rows[len(rows)-1]
	}
	for _, by := range []index.GroupBy{index.GroupAgent, index.GroupModel, index.GroupSession} {
		snap.counts[by], err = ix.Count(ctx, index.Query{}, by)
		s.Require().NoError(err)
	}
	snap.sessions, err = ix.Sessions(ctx, index.SessionFilter{})
	s.Require().NoError(err)
	snap.head, err = ix.Head(ctx)
	s.Require().NoError(err)
	return snap
}
