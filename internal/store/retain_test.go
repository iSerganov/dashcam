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
			rec, ok, err := w.Retain(s.T().Context(), retainNow, c.r)
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			s.Equal(c.wantRemoved > 0, ok)
			s.Len(s.segmentFiles(), 5-c.wantRemoved)
			if !ok {
				return
			}
			s.Equal(c.wantRemoved, rec.Segments)
			s.Equal(c.wantBySize, rec.BySize)
			s.Equal(rec.Anchor, s.verify().Anchor)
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
	capped, ok, err := w.Retain(s.T().Context(), retainNow, Retention{MaxAge: 30 * day, MaxBytes: 1})
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().True(capped.BySize)
	s.writeHours(w, retainNow.Add(2*time.Hour))
	aged, ok, err := w.Retain(s.T().Context(), retainNow.Add(30*day+30*time.Minute), Retention{MaxAge: 30 * day, MaxBytes: 1 << 40})
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().NoError(w.Close())

	r, err := OpenReader(s.T().Context(), s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(r.Close()) }()
	latest, bySize, err := r.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Equal(&aged, latest)
	s.Equal(&capped, bySize)
	s.requireRebuildGivesTheSameIndex()
}

func (s *RetainSuite) TestRetainFinishesARetentionThatACrashStopped() {
	cases := []struct {
		name  string
		crash func(w *Writer, through string)
	}{
		{name: "crash after the record was written", crash: func(*Writer, string) {}},
		{name: "crash after the index forgot the rows", crash: func(w *Writer, through string) {
			s.Require().NoError(w.ix.Forget(s.T().Context(), through))
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeSegments(ago(20*day), ago(16*day), ago(3*day), retainNow)
			w := s.openWriter()
			rec, ok, err := w.record(s.T().Context(), retainNow, DefaultRetention)
			s.Require().NoError(err)
			s.Require().True(ok)
			c.crash(w, rec.Through)
			s.Require().NoError(w.Close())
			s.Positive(s.verify().Pending)

			w = s.openWriter()
			_, ok, err = w.Retain(s.T().Context(), retainNow, Retention{MaxAge: 365 * day, MaxBytes: 1 << 40})
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			s.False(ok, "nothing past the longer period")
			s.Len(s.segmentFiles(), 2)
			got := s.verify()
			s.Zero(got.Pending)
			s.Equal(rec.Anchor, got.Anchor)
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

	rec, ok, err := w.Retain(s.T().Context(), retainNow, DefaultRetention)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	s.Require().True(ok)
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

	_, ok, err := w.Retain(s.T().Context(), retainNow, DefaultRetention)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	s.Require().True(ok)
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
		{"zero size cap", Retention{MaxAge: 14 * day}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeSegments(ago(20*day), retainNow)
			w := s.openWriter()

			_, ok, err := w.Retain(s.T().Context(), retainNow, c.r)
			s.Require().ErrorIs(err, errInvalidRetention)
			s.Require().NoError(w.Close())

			s.False(ok)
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

func (s *RetainSuite) writeHours(w *Writer, ends ...time.Time) {
	g := synth.New(3, ends[0].Add(-time.Hour))
	for _, end := range ends {
		s.clock = end.Add(-time.Hour)
		recs := make([]chain.Record, 20)
		for i := range recs {
			ev := g.Next()
			ev.Time = s.clock
			recs[i] = ev
		}
		s.Require().NoError(w.Append(s.T().Context(), recs...))
	}
	for _, rec := range g.Sessions() {
		s.Require().NoError(w.Append(s.T().Context(), rec))
	}
}

func (s *RetainSuite) verify() Verification {
	v, err := Verify(s.T().Context(), s.dir)
	s.Require().NoError(err)
	return v
}

func (s *RetainSuite) requireRebuildGivesTheSameIndex() {
	want := s.snapshot()
	skipped, err := Rebuild(s.T().Context(), s.dir)
	s.Require().NoError(err)
	s.Zero(skipped)
	s.Equal(want, s.snapshot(), "a rebuild after retention gives the same index")
}
