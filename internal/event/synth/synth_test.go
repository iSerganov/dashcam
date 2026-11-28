package synth

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
)

type SynthSuite struct {
	suite.Suite
}

func TestSynthSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SynthSuite))
}

const sampleSize = 20000

var start = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func (s *SynthSuite) TestSameSeedGivesTheSameStream() {
	a, b := generate(7, sampleSize), generate(7, sampleSize)
	s.Equal(a, b)
}

func (s *SynthSuite) TestDifferentSeedsGiveDifferentStreams() {
	s.NotEqual(generate(7, 100), generate(8, 100))
}

func (s *SynthSuite) TestStreamIsOrderedAndHashChained() {
	events := generate(1, sampleSize)
	for i := 1; i < len(events); i++ {
		prev, ev := events[i-1], events[i]
		s.Require().Greater(ev.ID, prev.ID, "IDs must increase at event %d", i)
		s.Require().False(ev.Time.Before(prev.Time), "time went backwards at event %d", i)
		s.Require().Equal(prev.Hash, ev.PrevHash, "hash chain broken at event %d", i)
	}
}

func (s *SynthSuite) TestEveryEventIsConsistent() {
	g := New(1, start)
	known := map[string]bool{}
	for range sampleSize {
		ev := g.Next()
		for _, rec := range g.Sessions() {
			known[rec.ID] = true
		}
		s.Require().Equal(event.LevelOf(ev.Score), ev.Level)
		s.Require().Equal(strings.HasPrefix(string(ev.Kind), "file."), ev.File != nil, "file detail for %s", ev.Kind)
		s.Require().Equal(strings.HasPrefix(string(ev.Kind), "net."), ev.Net != nil, "net detail for %s", ev.Kind)
		if ev.Session != nil {
			s.Require().True(known[ev.Session.ID], "event attributed to an unknown session")
		}
	}
}

func (s *SynthSuite) TestMixCoversWhatTheBenchmarkFiltersOn() {
	g := New(1, start)
	levels := map[event.Level]int{}
	var unattributed, unexplained, secrets int
	for range sampleSize {
		ev := g.Next()
		levels[ev.Level]++
		if ev.Session == nil {
			unattributed++
		}
		if ev.Intent == nil {
			unexplained++
		}
		if ev.File != nil && ev.File.Class == event.PathSecret {
			secrets++
		}
	}
	for l := event.LevelInfo; l <= event.LevelCritical; l++ {
		s.Positive(levels[l], "no %s events", l)
	}
	s.Greater(levels[event.LevelInfo], sampleSize*9/10, "INFO should dominate")
	s.Positive(unattributed)
	s.Positive(unexplained)
	s.Positive(secrets)
	s.Greater(len(g.Sessions()), 1, "sessions should rotate")
}

func (s *SynthSuite) TestEndedSessionsCarryTheirSummary() {
	g := New(1, start)
	for range sampleSize {
		g.Next()
	}
	sessions := g.Sessions()
	s.Require().Greater(len(sessions), 1)
	for _, rec := range sessions[:len(sessions)-1] {
		s.False(rec.Ended.IsZero(), "session %s has no end", rec.ID)
		s.Equal(rec.Events.Total,
			rec.Events.Info+rec.Events.Low+rec.Events.Medium+rec.Events.High+rec.Events.Critical)
	}
	s.True(sessions[len(sessions)-1].Ended.IsZero(), "the newest session is still running")
}

func generate(seed uint64, n int) []*event.Event {
	g := New(seed, start)
	events := make([]*event.Event, n)
	for i := range events {
		events[i] = g.Next()
	}
	return events
}
