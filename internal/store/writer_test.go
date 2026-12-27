package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

func (s *RebuildSuite) TestOpenWriterBringsTheIndexLevelWithTheSegments() {
	cases := []struct {
		name        string
		damage      func()
		wantRebuilt bool
	}{
		{name: "level index is kept as it was", damage: func() {}},
		{name: "batch that reached the segments but not the index is indexed in place", damage: func() {
			s.appendUnindexed(chains...)
		}},
		{name: "batch that reached one chain's segments before a crash is indexed in place", damage: func() {
			s.appendUnindexed("low")
		}},
		// Moved rather than removed, so Linux cannot hand the rebuilt index the freed inode.
		{name: "missing index is rebuilt", damage: func() {
			s.Require().NoError(os.Rename(IndexPath(s.dir), filepath.Join(s.T().TempDir(), "index")))
		}, wantRebuilt: true},
		{name: "index of another schema version is rebuilt", damage: s.setSchemaVersion, wantRebuilt: true},
		{name: "index whose last event is gone from the main chain is rebuilt", damage: s.editNewestSegment("", empty), wantRebuilt: true},
		{name: "index whose last event is gone from a level's chain is rebuilt", damage: s.editNewestSegment("info", empty), wantRebuilt: true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			original, err := os.Stat(IndexPath(s.dir))
			s.Require().NoError(err)
			c.damage()

			w, err := OpenWriter(s.T().Context(), s.dir, s.now)
			s.Require().NoError(err)
			s.Require().NoError(w.Close())
			opened, err := os.Stat(IndexPath(s.dir))
			s.Require().NoError(err)
			s.Equal(!c.wantRebuilt, os.SameFile(original, opened), "index file kept rather than rebuilt")
			got := s.snapshot()

			_, err = Rebuild(s.T().Context(), s.dir)
			s.Require().NoError(err)
			s.Equal(s.snapshot(), got, "OpenWriter leaves the index a rebuild would give")
		})
	}
}

func (s *RebuildSuite) TestOpenWriterReadsOnlyTheRecordsAfterEachChainsHead() {
	s.writeStore()
	db, err := sql.Open("sqlite", "file:"+IndexPath(s.dir))
	s.Require().NoError(err)
	_, err = db.ExecContext(s.T().Context(), `DELETE FROM sessions`)
	s.Require().NoError(err)
	s.Require().NoError(db.Close())

	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	s.Empty(s.snapshot().sessions, "the session records before the main chain's head are not read again")
}

func (s *RebuildSuite) TestOpenSessionsReadsTheLastFullRecordOfEachSessionWithNoEnd() {
	start := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	session := func(id string, started time.Duration, processes int, ended time.Time) *event.SessionRecord {
		return &event.SessionRecord{RecordType: event.RecordTypeSession, ID: id, Started: start.Add(started), Ended: ended, Processes: processes}
	}
	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(w.Close()) }()
	// Each hour goes to a segment of its own, and every segment but the last is compressed.
	for hour, recs := range [][]chain.Record{
		{session("s_ended", 0, 1, start.Add(time.Minute))},
		{session("s_late", time.Hour, 2, time.Time{}), session("s_ends_later", 0, 1, time.Time{})},
		{session("s_early", time.Minute, 3, time.Time{}), session("s_late", time.Hour, 4, time.Time{})},
		{session("s_ends_later", 0, 1, start.Add(3*time.Hour))},
	} {
		s.clock = start.Add(time.Duration(hour) * time.Hour)
		s.Require().NoError(w.Append(s.T().Context(), recs...))
	}

	open, err := w.OpenSessions(s.T().Context())

	s.Require().NoError(err)
	got := map[string]int{}
	ids := make([]string, 0, len(open))
	for _, rec := range open {
		ids = append(ids, rec.ID)
		got[rec.ID] = rec.Processes
	}
	s.Equal([]string{"s_early", "s_late"}, ids, "the earliest started first")
	s.Equal(map[string]int{"s_early": 3, "s_late": 4}, got, "with a field the index does not keep")
}

func (s *RebuildSuite) TestAppendRefusesARecordThatIsNotAnEventOrASessionBeforeWritingAnything() {
	cases := []struct {
		name string
		rec  chain.Record
	}{
		{"record of an unknown type", &unknownRecord{}},
		{"retention record, which only Retain writes", &event.RetentionRecord{RecordType: event.RecordTypeRetention, Anchor: "sha256:forged"}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			before := s.snapshot()
			w, err := OpenWriter(s.T().Context(), s.dir, s.now)
			s.Require().NoError(err)

			err = w.Append(s.T().Context(), &event.Event{ID: "e1"}, c.rec)
			s.Require().ErrorContains(err, "Append takes events, session, summary and pause records")
			s.Require().NoError(w.Close())
			s.Equal(before, s.snapshot())
		})
	}
}

func (s *RebuildSuite) TestASummaryRecordIsStoredInTheChainAndRebuildSkipsNothing() {
	s.writeStore()
	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	summary := &event.SummaryRecord{RecordType: event.RecordTypeSummary, Window: event.WindowMinute, PID: 7, Merged: 3}
	s.Require().NoError(w.Append(s.T().Context(), summary))
	s.Require().NoError(w.Close())
	s.NotEmpty(summary.Hash)

	skipped, err := Rebuild(s.T().Context(), s.dir)

	s.Require().NoError(err)
	s.Zero(skipped)
}

type unknownRecord struct {
	PrevHash string `json:"prev_hash"`
	Hash     string `json:"hash"`
}

func (r *unknownRecord) SetChain(prevHash, hash string) {
	r.PrevHash, r.Hash = prevHash, hash
}

// appendUnindexed writes a batch of every level and a session summary into the segments of the
// chains in to only, as when dashcamd stops after writing them and before indexing the batch.
func (s *RebuildSuite) appendUnindexed(to ...string) {
	g := synth.New(8, s.clock.Add(time.Minute))
	recs := s.batch(g, 300)
	recs = append(recs, g.Sessions()[0])
	for _, c := range to {
		w, err := segment.Open(chainDir(s.dir, c), s.now)
		s.Require().NoError(err)
		for _, rec := range recs {
			if chainOf(rec) == c {
				_, err = w.Append(rec)
				s.Require().NoError(err)
			}
		}
		s.Require().NoError(w.Close())
	}
}

func (s *RebuildSuite) setSchemaVersion() {
	db, err := sql.Open("sqlite", "file:"+IndexPath(s.dir))
	s.Require().NoError(err)
	_, err = db.ExecContext(s.T().Context(), `UPDATE meta SET value = '0' WHERE key = 'schema_version'`)
	s.Require().NoError(err)
	s.Require().NoError(db.Close())
}

func empty([]byte) []byte {
	return nil
}
