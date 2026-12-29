package store

import (
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

var allLevels = []event.Level{event.LevelInfo, event.LevelLow, event.LevelMedium, event.LevelHigh, event.LevelCritical}

func (s *RetainSuite) TestEachLevelKeepsItsOwnPeriod() {
	w := s.openWriter()
	s.writeLevels(w, allLevels, ago(10*day), ago(3*day), ago(2*time.Hour), retainNow)

	recs, err := w.Retain(s.T().Context(), retainNow, DefaultRetention)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	for c, want := range map[string]int{infoChain: 2, lowChain: 2, mediumChain: 3, highChain: 4, mainChain: 4} {
		s.Len(s.chainFiles(c), want, "segments kept in chain %q", c)
	}
	s.Require().Len(recs, 3)
	for i, c := range []string{infoChain, lowChain, mediumChain} {
		s.Equal(c, recs[i].Chain)
		s.False(recs[i].BySize)
		s.Equal(recs[i].Anchor, s.verifyChain(c).Anchor)
	}
	s.requireRebuildGivesTheSameIndex()
}

func (s *RetainSuite) TestPeriodKeepsALevelNoLongerThanTheMainChain() {
	r := Retention{MaxAge: 7 * day, LevelAge: [event.LevelCritical]time.Duration{
		event.LevelInfo: day, event.LevelMedium: 7 * day, event.LevelHigh: 14 * day,
	}}
	cases := []struct {
		chain string
		want  time.Duration
	}{
		{chain: infoChain, want: day},
		{chain: lowChain, want: 7 * day},
		{chain: mediumChain, want: 7 * day},
		{chain: highChain, want: 7 * day},
		{chain: mainChain, want: 7 * day},
	}
	for _, c := range cases {
		s.Equal(c.want, r.Period(c.chain), "chain %q", c.chain)
	}
}

func (s *RetainSuite) TestExpiredSegmentsOfAHigherLevelMakeRoomBeforeTheCapCutsALowerOne() {
	w := s.openWriter()
	s.writeLevels(w, []event.Level{event.LevelMedium}, ago(10*day))
	s.writeLevels(w, []event.Level{event.LevelInfo, event.LevelMedium}, ago(2*time.Hour), ago(time.Hour), retainNow)
	size, segments, err := w.size(s.T().Context())
	s.Require().NoError(err)
	r := DefaultRetention
	r.MaxBytes = size
	for _, seg := range expired(segments[mediumChain], retainNow, r.Period(mediumChain)) {
		r.MaxBytes -= seg.Size
	}

	recs, err := w.Retain(s.T().Context(), retainNow, r)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	s.Len(s.chainFiles(infoChain), 3, "no INFO segment goes")
	s.Require().Len(recs, 1)
	s.Equal(mediumChain, recs[0].Chain)
	s.False(recs[0].BySize)
}

func (s *RetainSuite) TestTheCapCountsTheIndexSpaceThatRemovedSegmentsFree() {
	cases := []struct {
		name string
		// expiring is the level that has a segment past its period, none when nil.
		expiring *event.Level
		want     map[string]int
	}{
		{"one INFO segment makes room, and no higher level is cut", nil, map[string]int{infoChain: 3, mediumChain: 4, mainChain: 4}},
		{"an expired MEDIUM segment makes room, and INFO is not cut", new(event.LevelMedium), map[string]int{infoChain: 4, mediumChain: 4, mainChain: 5}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.openWriter()
			if c.expiring != nil {
				s.writeLevels(w, []event.Level{*c.expiring}, ago(10*day))
			}
			s.writeLevels(w, []event.Level{event.LevelInfo, event.LevelMedium, event.LevelCritical},
				ago(3*time.Hour), ago(2*time.Hour), ago(time.Hour), retainNow)
			size, segments, err := w.size(s.T().Context())
			s.Require().NoError(err)
			r := DefaultRetention
			// Removing the first segment's file alone is one byte short.
			first := segments[infoChain][0]
			if c.expiring != nil {
				first = segments[mediumChain][0]
			}
			r.MaxBytes = size - first.Size - 1

			_, err = w.Retain(s.T().Context(), retainNow, r)
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			for chain, want := range c.want {
				s.Len(s.chainFiles(chain), want, "segments kept in chain %q", chain)
			}
		})
	}
}

func (s *RetainSuite) TestAnIndexOverTheCapDoesNotCostTheHigherLevels() {
	w := s.openWriter()
	s.writeLevels(w, []event.Level{event.LevelInfo, event.LevelCritical}, ago(3*time.Hour), ago(2*time.Hour), ago(time.Hour), retainNow)
	size, segments, err := w.size(s.T().Context())
	s.Require().NoError(err)
	r := DefaultRetention
	// The files of every closed INFO segment together do not free enough.
	r.MaxBytes = size - 1
	for _, seg := range closed(segments[infoChain]) {
		r.MaxBytes -= seg.Size
	}

	_, err = w.Retain(s.T().Context(), retainNow, r)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	s.Len(s.chainFiles(mainChain), 4, "no CRITICAL segment goes")
	s.requireRebuildGivesTheSameIndex()
}

func (s *RetainSuite) TestTheReaderListsEachChainsSizeCutLowestLevelFirst() {
	tinyCap := Retention{MaxAge: 30 * day, MaxBytes: 1}
	w := s.openWriter()
	s.writeLevels(w, []event.Level{event.LevelLow, event.LevelCritical}, ago(3*time.Hour), ago(2*time.Hour))
	s.writeLevels(w, []event.Level{event.LevelInfo, event.LevelLow, event.LevelCritical}, ago(time.Hour))
	_, err := w.Retain(s.T().Context(), ago(30*time.Minute), tinyCap)
	s.Require().NoError(err)
	s.writeLevels(w, []event.Level{event.LevelInfo, event.LevelCritical}, retainNow)
	_, err = w.Retain(s.T().Context(), retainNow, tinyCap)
	s.Require().NoError(err)
	s.Require().NoError(w.Close())

	r, err := OpenReader(s.T().Context(), s.dir)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(r.Close()) }()
	_, cuts, err := r.Retention(s.T().Context())
	s.Require().NoError(err)
	got := make([]string, 0, len(cuts))
	for _, cut := range cuts {
		got = append(got, cut.Chain)
	}
	s.Equal([]string{infoChain, lowChain, mainChain}, got, "the LOW cut came first, and is listed after INFO's")
	s.Equal(ago(30*time.Minute), cuts[1].Time)
}

// writeLevels writes, for each of ends in turn, an hour of events at each of levels.
func (s *RetainSuite) writeLevels(w *Writer, levels []event.Level, ends ...time.Time) {
	for _, end := range ends {
		for _, level := range levels {
			s.writeLevelHours(w, level, end)
		}
	}
}
