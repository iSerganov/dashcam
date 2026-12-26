package store

import (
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
	storeSuite
}

func TestRebuildSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RebuildSuite))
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
			s.Require().Len(want.pauses, 2, "the writer indexed the pause it ended and the one still open")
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
				want.heads[""] = index.Head{Hash: "sha256:" + strings.Repeat("0", 64), Segment: lastSegment}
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
// would. The session summaries come next, one of them twice, so the index must keep each
// session's last summary, and last a pause that was resumed and one still open.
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
	resumed := &event.PauseRecord{RecordType: event.RecordTypePause, Time: s.clock, Action: event.PauseStart, By: event.ByApp,
		Requester: &event.Requester{UID: 501, PID: 812, Exe: "/Applications/Dashcam.app/Contents/MacOS/Dashcam"}}
	s.Require().NoError(w.Append(s.T().Context(), resumed))
	s.Require().NoError(w.Append(s.T().Context(),
		&event.PauseRecord{RecordType: event.RecordTypePause, Time: s.clock.Add(time.Minute), Action: event.PauseEnd, By: event.ByTimer,
			Paused: resumed.Hash, Since: resumed.Time},
		&event.PauseRecord{RecordType: event.RecordTypePause, Time: s.clock.Add(2 * time.Minute), Action: event.PauseStart, By: event.ByCLI,
			Requester: &event.Requester{PID: 4100, Exe: "/usr/local/bin/dashcam"}},
	))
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
