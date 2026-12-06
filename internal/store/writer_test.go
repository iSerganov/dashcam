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
		{name: "batch that reached the segments but not the index is indexed in place", damage: s.appendUnindexed},
		// Moved rather than removed, so Linux cannot hand the rebuilt index the freed inode.
		{name: "missing index is rebuilt", damage: func() {
			s.Require().NoError(os.Rename(IndexPath(s.dir), filepath.Join(s.T().TempDir(), "index")))
		}, wantRebuilt: true},
		{name: "index of another schema version is rebuilt", damage: s.setSchemaVersion, wantRebuilt: true},
		{name: "index whose last event is gone from the segments is rebuilt", damage: s.emptyNewestSegment, wantRebuilt: true},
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
			s.Require().ErrorContains(err, "Append takes events, session records and summary records")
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

func (s *RebuildSuite) appendUnindexed() {
	// A batch and a session summary in the segments only, as when dashcamd stops after writing a
	// batch and before indexing it.
	w, err := segment.Open(EventsDir(s.dir), s.now)
	s.Require().NoError(err)
	g := synth.New(8, s.clock.Add(time.Minute))
	recs := s.batch(g, 30)
	recs = append(recs, g.Sessions()[0])
	_, err = w.Append(recs...)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())
}

func (s *RebuildSuite) setSchemaVersion() {
	db, err := sql.Open("sqlite", "file:"+IndexPath(s.dir))
	s.Require().NoError(err)
	_, err = db.ExecContext(s.T().Context(), `UPDATE meta SET value = '0' WHERE key = 'schema_version'`)
	s.Require().NoError(err)
	s.Require().NoError(db.Close())
}

func (s *RebuildSuite) emptyNewestSegment() {
	var newest string
	s.Require().NoError(segment.Scan(EventsDir(s.dir), func(loc segment.Location, _ []byte) error {
		newest = loc.Segment
		return nil
	}))
	s.Require().NoError(os.Truncate(filepath.Join(EventsDir(s.dir), newest), 0))
}
