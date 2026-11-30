package store

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/index"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

var retainNow = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

const day = 24 * time.Hour

func (s *RebuildSuite) TestRetainRemovesTheOldestSegmentsByAgeThenBySize() {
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
			s.writeHours(5, 20*day, 16*day, 10*day, 3*day)

			w, err := OpenWriter(s.T().Context(), s.dir, s.now)
			s.Require().NoError(err)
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
			s.verifyFrom(rec.Anchor)
			want := s.snapshot()
			skipped, err := Rebuild(s.T().Context(), s.dir)
			s.Require().NoError(err)
			s.Zero(skipped)
			s.Equal(want, s.snapshot(), "a rebuild after retention gives the same index")
		})
	}
}

func (s *RebuildSuite) TestSizeCapNoticeOutlivesLaterRetentionsByAge() {
	s.writeHours(5, 20*day, 16*day, 10*day, 3*day)
	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	capped, ok, err := w.Retain(s.T().Context(), retainNow, Retention{MaxAge: 30 * day, MaxBytes: 1})
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().True(capped.BySize)
	s.writeMore(w, 2)
	aged, ok, err := w.Retain(s.T().Context(), retainNow.Add(40*day), Retention{MaxAge: 30 * day, MaxBytes: 1 << 40})
	s.Require().NoError(err)
	s.Require().True(ok)
	s.Require().NoError(w.Close())

	r, err := OpenReader(s.T().Context(), s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(r.Close()) }()
	latest, bySize, err := r.Retention(s.T().Context())
	s.Require().NoError(err)
	s.Equal(aged.Through, latest.Through)
	s.False(latest.BySize)
	s.Equal(capped.Through, bySize.Through)
}

func (s *RebuildSuite) writeHours(hours int, closedAgo ...time.Duration) {
	w, err := OpenWriter(context.Background(), s.dir, s.now)
	s.Require().NoError(err)
	s.clock = retainNow.Add(-time.Duration(hours) * time.Hour)
	s.writeMore(w, hours)
	s.Require().NoError(w.Close())

	for i, name := range s.segmentFiles()[:len(closedAgo)] {
		at := retainNow.Add(-closedAgo[i])
		s.Require().NoError(os.Chtimes(filepath.Join(EventsDir(s.dir), name), at, at))
	}
}

func (s *RebuildSuite) writeMore(w *Writer, hours int) {
	g := synth.New(3, s.clock)
	for range hours {
		s.clock = s.clock.Add(time.Hour)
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

func (s *RebuildSuite) segmentFiles() []string {
	entries, err := os.ReadDir(EventsDir(s.dir))
	s.Require().NoError(err)
	var names []string
	for _, e := range entries {
		if e.Name() != "writer.lock" {
			names = append(names, e.Name())
		}
	}
	return names
}

func (s *RebuildSuite) verifyFrom(anchor string) {
	ix, err := index.OpenReadOnly(context.Background(), IndexPath(s.dir))
	s.Require().NoError(err)
	head, err := ix.Head(context.Background())
	s.Require().NoError(err)
	s.Require().NoError(ix.Close())

	v := chain.NewVerifier(anchor, head)
	s.Require().NoError(segment.Scan(EventsDir(s.dir), func(_ segment.Location, line []byte) error {
		return v.Check(line)
	}))
	_, err = v.End()
	s.Require().NoError(err)
}
