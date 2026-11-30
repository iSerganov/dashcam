package store

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
)

type RebuildSuite struct {
	suite.Suite

	dir   string
	clock time.Time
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

// rowView is an index row without its rowid, which only has to keep the rows' order: after
// retention deletes rows, a rebuilt index numbers them from 1 again.
type rowView struct {
	ID      string
	Time    time.Time
	Level   event.Level
	Score   int
	Segment string
	Offset  int64
}

type indexSnapshot struct {
	rows      []rowView
	counts    map[index.GroupBy][]index.Group
	sessions  []event.SessionRecord
	head      string
	retention [2]*event.RetentionRecord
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

			skipped, err := Rebuild(s.T().Context(), s.dir)
			s.Require().NoError(err)

			s.Zero(skipped)
			s.Equal(want, s.snapshot())
			for _, suffix := range c.wantGoneOf {
				s.NoFileExists(IndexPath(s.dir) + suffix)
			}
		})
	}
}

func (s *RebuildSuite) TestRebuildSkipsALineItCannotReadAndCountsIt() {
	sealed := `,"prev_hash":"sha256:genesis","hash":"sha256:` + strings.Repeat("0", 64) + `"}`
	cases := []struct {
		name string
		line string
		// hashed says the line still has a hash, which becomes the head.
		hashed bool
	}{
		{name: "line that is not a record", line: "not a record"},
		{name: "record of an unknown type", line: `{"record_type":"checkpoint"` + sealed, hashed: true},
		{name: "event that does not decode", line: `{"record_type":"event","id":7` + sealed, hashed: true},
		{name: "session that does not decode", line: `{"record_type":"session","id":7` + sealed, hashed: true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			want := s.snapshot()
			s.writeSegment(lastSegment, []byte(c.line+"\n"))

			skipped, err := Rebuild(s.T().Context(), s.dir)
			s.Require().NoError(err)

			s.Equal(1, skipped)
			if c.hashed {
				want.head = "sha256:" + strings.Repeat("0", 64)
			}
			s.Equal(want, s.snapshot())
		})
	}
}

func (s *RebuildSuite) TestRebuildLeavesTheOldIndexWhenASegmentCannotBeRead() {
	s.writeStore()
	want := s.snapshot()
	s.writeSegment(lastSegment+".zst", []byte("not zstd"))

	_, err := Rebuild(s.T().Context(), s.dir)
	s.Require().Error(err)
	s.Equal(want, s.snapshot())
	s.NoFileExists(IndexPath(s.dir) + ".rebuild")
}

func (s *RebuildSuite) TestReplaceRefusesANewIndexThatKeptItsWAL() {
	final := filepath.Join(s.dir, "index.db")
	temp := final + ".rebuild"
	for path, content := range map[string]string{final: "old", final + "-wal": "old wal", temp: "new", temp + "-wal": "new wal"} {
		s.Require().NoError(os.WriteFile(path, []byte(content), 0o600))
	}

	s.Require().ErrorIs(replace(temp, final), errKeptWAL)

	root, err := os.OpenRoot(s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(root.Close()) }()
	for name, content := range map[string]string{"index.db": "old", "index.db-wal": "old wal"} {
		got, err := root.ReadFile(name)
		s.Require().NoError(err)
		s.Equal(content, string(got), name)
	}
}

// lastSegment sorts after every segment writeStore writes.
const lastSegment = "events-00000099-2026112723.ndjson"

func (s *RebuildSuite) writeSegment(name string, content []byte) {
	s.Require().NoError(os.WriteFile(filepath.Join(EventsDir(s.dir), name), content, 0o600))
}

// writeStore records synthetic events over a few hours through the store's Writer, as dashcamd
// would. The session summaries come last, one of them twice, so the index must keep each
// session's last summary.
func (s *RebuildSuite) writeStore() {
	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	g := synth.New(7, time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC))
	for range 8 {
		s.Require().NoError(w.Append(s.T().Context(), s.batch(g, 250)...))
	}
	sessions := g.Sessions()
	updated := *sessions[0]
	updated.WorstScore, updated.Ended = 99, s.clock
	for _, rec := range append(sessions, &updated) {
		s.Require().NoError(w.Append(s.T().Context(), rec))
	}
	s.Require().NoError(w.Close())
}

func (s *RebuildSuite) batch(g *synth.Generator, n int) []chain.Record {
	recs := make([]chain.Record, n)
	for i := range recs {
		ev := g.Next()
		s.clock = ev.Time
		recs[i] = ev
	}
	return recs
}

func (s *RebuildSuite) now() time.Time {
	return s.clock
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
		for _, r := range rows {
			snap.rows = append(snap.rows, rowView{r.ID, r.Time, r.Level, r.Score, r.Segment, r.Offset})
		}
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
	snap.retention[0], snap.retention[1], err = ix.Retention(ctx)
	s.Require().NoError(err)
	return snap
}
