package main

import (
	"context"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
)

func (s *RecordSuite) TestARestartEndsTheSessionsLeftOpen() {
	const id = "s_left"
	started := t0.Add(-3 * time.Hour)
	alreadyEnded := started.Add(time.Hour)
	cases := []struct {
		name  string
		ended time.Time
		last  *health.File
		want  time.Time
	}{
		{name: "at the last report of the run that recorded it",
			last: &health.File{Started: started.Add(-time.Hour), Written: t0.Add(-time.Hour)}, want: t0.Add(-time.Hour)},
		{name: "at the last report of a run that wrote its record as it started",
			last: &health.File{Started: started.Add(30*time.Minute + 900*time.Millisecond), Written: t0.Add(-time.Hour)}, want: t0.Add(-time.Hour)},
		{name: "at its last record when an earlier run recorded it",
			last: &health.File{Started: t0.Add(-2 * time.Hour), Written: t0.Add(-time.Hour)}, want: started.Add(30 * time.Minute)},
		{name: "at its last record when the last report is older",
			last: &health.File{Started: started.Add(-time.Hour), Written: started}, want: started.Add(30 * time.Minute)},
		{name: "at its last record with no health file", want: started.Add(30 * time.Minute)},
		{name: "not a second time when it already ended", ended: alreadyEnded,
			last: &health.File{Started: started, Written: t0.Add(-time.Hour)}, want: alreadyEnded},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r := s.recorder(&fakeSource{})
			left := event.SessionRecord{
				RecordType: event.RecordTypeSession, ID: id, Agent: event.Agent{Name: claude}, Started: started, Ended: c.ended,
				DurationS: 1800, Processes: 7, Files: event.FileCounts{Read: 3}, CPUS: 1.5,
			}
			w, err := store.OpenWriter(context.Background(), r.cfg.dataDir, r.now)
			s.Require().NoError(err)
			s.Require().NoError(w.Append(context.Background(), &left))
			s.Require().NoError(w.Close())
			if c.last != nil {
				s.Require().NoError(health.Write(r.cfg.dataDir, c.last))
			}

			s.Require().NoError(r.run(context.Background()))

			var recs []event.SessionRecord
			for _, rec := range segmentRecords[event.SessionRecord](s, r.cfg.dataDir, event.RecordTypeSession) {
				if rec.ID == id {
					recs = append(recs, rec)
				}
			}
			if !c.ended.IsZero() {
				s.Len(recs, 1)
				return
			}
			s.Require().Len(recs, 2)
			got, want := recs[1], left
			want.Ended, want.DurationS = c.want, int64(c.want.Sub(started).Seconds())
			want.PrevHash, want.Hash = got.PrevHash, got.Hash
			s.Equal(want, got, "the counts of the last record are kept")
			_, err = store.Verify(context.Background(), r.cfg.dataDir)
			s.NoError(err)
		})
	}
}

func (s *RecordSuite) TestAnAgentThatOutlivesDashcamdGetsANewSession() {
	first := s.recorder(&fakeSource{recs: []eslogger.Record{rec(event.KindFileDelete, event.Proc{PID: seeded})}})
	s.Require().NoError(first.run(context.Background()))
	before := s.sessions(first.cfg.dataDir)
	s.Require().Len(before, 1)
	s.Zero(before[0].Ended, "the agent still runs when dashcamd stops")

	second := s.recorder(&fakeSource{})
	second.cfg.dataDir = first.cfg.dataDir
	s.Require().NoError(second.run(context.Background()))

	after := s.sessions(first.cfg.dataDir)
	s.Require().Len(after, 2)
	for _, sess := range after {
		s.Equal(sess.ID == before[0].ID, !sess.Ended.IsZero(), "only the session of the first run ended")
	}
}
