package store

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

var retainNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

type RetainSuite struct {
	storeSuite
}

func TestRetainSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(RetainSuite))
}

func (s *RetainSuite) TestRetainRemovesTheOldestSegmentsByAgeThenBySize() {
	cases := []struct {
		name        string
		r           Retention
		wantRemoved int
		wantBySize  bool
	}{
		{"nothing past the period and under the cap stays", Retention{MaxAge: 30 * day, MaxBytes: 1 << 40}, 0, false},
		{"segments past the period go, oldest first", Retention{MaxAge: 14 * day, MaxBytes: 1 << 40}, 2, false},
		{"size cap removes younger segments too, never the newest, and says so", Retention{MaxAge: 14 * day, MaxBytes: 1}, 4, true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeSegments(ago(20*day), ago(16*day), ago(10*day), ago(3*day), retainNow)

			w := s.openWriter()
			recs, err := w.Retain(s.T().Context(), retainNow, c.r)
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			s.Len(s.segmentFiles(), 5-c.wantRemoved)
			if c.wantRemoved == 0 {
				s.Empty(recs)
				return
			}
			s.Require().Len(recs, 1)
			s.Equal(c.wantRemoved, recs[0].Segments)
			s.Equal(c.wantBySize, recs[0].BySize)
			s.Equal(recs[0].Anchor, s.verify().Anchor)
			s.requireRebuildGivesTheSameIndex()
		})
	}
}

func (s *RetainSuite) TestSizeCapNoticeOutlivesLaterRetentionsByAge() {
	s.writeSegments(ago(20*day), ago(16*day), ago(10*day), ago(3*day), retainNow)
	w := s.openWriter()
	// The record goes into a new segment, so the retention by age below can remove the segment
	// before it and keep the record.
	s.clock = retainNow
	capped := s.retainOne(w, retainNow, Retention{MaxAge: 30 * day, MaxBytes: 1})
	s.Require().True(capped.BySize)
	s.writeHours(w, retainNow.Add(2*time.Hour))
	aged := s.retainOne(w, retainNow.Add(30*day+30*time.Minute), Retention{MaxAge: 30 * day, MaxBytes: 1 << 40})
	s.Require().NoError(w.Close())

	r, err := OpenReader(s.T().Context(), s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(r.Close()) }()
	latest, cuts, err := r.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Equal(&aged, latest)
	s.Equal([]event.RetentionRecord{capped}, cuts)
	s.requireRebuildGivesTheSameIndex()
}

func (s *RetainSuite) TestRetainFinishesARetentionThatACrashStopped() {
	cases := []struct {
		name  string
		write func(w *Writer, rec *event.RetentionRecord)
	}{
		{name: "crash after the record was indexed", write: func(w *Writer, rec *event.RetentionRecord) {
			s.Require().NoError(w.record(s.T().Context(), []*event.RetentionRecord{rec}))
		}},
		{name: "crash before the record was indexed", write: func(w *Writer, rec *event.RetentionRecord) {
			_, err := w.chains[""].Append(rec)
			s.Require().NoError(err)
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeSegments(ago(20*day), ago(16*day), ago(3*day), retainNow)
			w := s.openWriter()
			recs, err := w.plan(s.T().Context(), retainNow, DefaultRetention)
			s.Require().NoError(err)
			s.Require().Len(recs, 1)
			rec := recs[0]
			c.write(w, rec)
			s.Require().NoError(w.Close())
			s.Len(s.segmentFiles(), 4, "the crash kept every segment")

			w = s.openWriter()
			got, err := w.Retain(s.T().Context(), retainNow, Retention{MaxAge: 365 * day, MaxBytes: 1 << 40})
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			s.Empty(got, "nothing past the longer period")
			s.Len(s.segmentFiles(), 2)
			v := s.verify()
			s.Zero(v.Pending)
			s.Equal(rec.Anchor, v.Anchor)
			s.requireRebuildGivesTheSameIndex()
		})
	}
}

func (s *RetainSuite) TestRetainRemovesAnEmptyClosedSegment() {
	s.writeSegments(ago(20 * day))
	empty := fmt.Sprintf("events-00000002-%s.ndjson", ago(19*day+time.Hour).Format("2006010215"))
	s.Require().NoError(os.WriteFile(filepath.Join(EventsDir(s.dir), empty), nil, 0o600))
	w := s.openWriter()
	s.writeHours(w, retainNow)

	rec := s.retainOne(w, retainNow, DefaultRetention)
	s.Require().NoError(w.Close())

	s.Equal(2, rec.Segments)
	s.Len(s.segmentFiles(), 1)
	s.Equal(rec.Anchor, s.verify().Anchor)
}

func (s *RetainSuite) TestRetainForgetsTheSessionsARebuildWouldNotFind() {
	running := &event.SessionRecord{RecordType: event.RecordTypeSession, ID: "s_only_in_removed",
		Agent: event.Agent{Name: "claude-code"}, Started: ago(21 * day)}
	late := &event.SessionRecord{RecordType: event.RecordTypeSession, ID: "s_summary_kept",
		Agent: event.Agent{Name: "claude-code"}, Started: ago(23 * day), Ended: ago(22 * day)}
	w := s.openWriter()
	s.clock = ago(21 * day)
	s.Require().NoError(w.Append(s.T().Context(), running))
	s.clock = ago(time.Hour)
	s.Require().NoError(w.Append(s.T().Context(), late))

	s.retainOne(w, retainNow, DefaultRetention)
	s.Require().NoError(w.Close())

	sessions := s.snapshot().sessions
	s.Require().Len(sessions, 1)
	s.Equal(late.ID, sessions[0].ID)
	s.requireRebuildGivesTheSameIndex()
}

func (s *RetainSuite) TestRetainRefusesAPeriodOrCapThatIsNotPositive() {
	cases := []struct {
		name string
		r    Retention
	}{
		{"zero retention", Retention{}},
		{"negative period", Retention{MaxAge: -day, MaxBytes: 1 << 40}},
		{"negative level period", Retention{MaxAge: 14 * day, LevelAge: [event.LevelCritical]time.Duration{event.LevelLow: -day}, MaxBytes: 1 << 40}},
		{"zero size cap", Retention{MaxAge: 14 * day}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeSegments(ago(20*day), retainNow)
			w := s.openWriter()

			recs, err := w.Retain(s.T().Context(), retainNow, c.r)
			s.Require().ErrorIs(err, errInvalidRetention)
			s.Require().NoError(w.Close())

			s.Empty(recs)
			s.Len(s.segmentFiles(), 2)
		})
	}
}

func ago(d time.Duration) time.Time {
	return retainNow.Add(-d)
}

func (s *RetainSuite) openWriter() *Writer {
	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	return w
}

// writeSegments writes one segment for each of ends, the time its hour ends, then the session
// summaries into the last one.
func (s *RetainSuite) writeSegments(ends ...time.Time) {
	w := s.openWriter()
	s.writeHours(w, ends...)
	s.Require().NoError(w.Close())
}

// writeHours writes CRITICAL events, which go to the main chain with the session summaries.
func (s *RetainSuite) writeHours(w *Writer, ends ...time.Time) {
	s.writeLevelHours(w, event.LevelCritical, ends...)
}

// writeLevelHours writes an hour of events at level into each segment that ends at ends, then
// the session summaries.
func (s *RetainSuite) writeLevelHours(w *Writer, level event.Level, ends ...time.Time) {
	// Each level's generator starts a minute later, so the levels' event IDs differ.
	g := synth.New(3, ends[0].Add(-time.Hour+time.Duration(level)*time.Minute))
	for _, end := range ends {
		s.clock = end.Add(-time.Hour)
		recs := make([]chain.Record, 20)
		for i := range recs {
			ev := g.Next()
			ev.Time, ev.Score, ev.Level = s.clock, int(level)*20+5, level
			recs[i] = ev
		}
		s.Require().NoError(w.Append(s.T().Context(), recs...))
	}
	for _, rec := range g.Sessions() {
		s.Require().NoError(w.Append(s.T().Context(), rec))
	}
}

// retainOne runs retention, and requires it to write one retention record.
func (s *RetainSuite) retainOne(w *Writer, now time.Time, r Retention) event.RetentionRecord {
	recs, err := w.Retain(s.T().Context(), now, r)
	s.Require().NoError(err)
	s.Require().Len(recs, 1)
	return recs[0]
}

// verify verifies the store, and returns what it found in the main chain.
func (s *RetainSuite) verify() Verification {
	return s.verifyChain("")
}

// verifyChain verifies the store, and returns what it found in chain c.
func (s *RetainSuite) verifyChain(c string) Verification {
	found, err := Verify(s.T().Context(), s.dir)
	s.Require().NoError(err)
	for _, v := range found {
		if v.Chain == c {
			return v
		}
	}
	s.FailNow("chain was not verified", c)
	return Verification{}
}

func (s *RetainSuite) requireRebuildGivesTheSameIndex() {
	want := s.snapshot()
	skipped, err := Rebuild(s.T().Context(), s.dir)
	s.Require().NoError(err)
	s.Zero(skipped)
	s.Equal(want, s.snapshot(), "a rebuild after retention gives the same index")
}
