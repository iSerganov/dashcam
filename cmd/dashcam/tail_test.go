package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

type TailSuite struct {
	cliSuite
}

func TestTailSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(TailSuite))
}

// The events a writer appends while tail runs: two that the latest session's tail shows, one
// of them with a time older than every event already shown, and two its filters leave out.
const (
	lateID  = "01M8EF0000K3M5N7P9LATE0001"
	freshID = "01M8EF0000K3M5N7P9FRESH002"
)

func appendedWhileTailing() []chain.Record {
	ev := func(id string, at time.Time, session string, score int) *event.Event {
		e := fillerEvent(at)
		e.ID, e.Score, e.Level = id, score, event.LevelOf(score)
		e.Session = &event.Session{ID: session, Agent: event.Agent{Name: "claude-code"}}
		return e
	}
	return []chain.Record{
		ev(lateID, testNow.Add(-3*time.Hour), latestSession, 30),
		ev("01M8EF0000K3M5N7P9QUIET003", testNow, latestSession, 5),
		ev("01M8EF0000K3M5N7P9OTHER004", testNow, "s_01JDX6C3K8", 30),
		ev(freshID, testNow, latestSession, 33),
	}
}

func (s *TailSuite) TestFollowShowsTheLatestPageThenNewEventsAsTheyAreRecorded() {
	cases := []struct {
		name string
		args string
		// keepWriter keeps the writer open while tail reads, so the reader must stop reopening
		// once the -wal file exists; otherwise the writer is gone before the next poll.
		keepWriter bool
		lines      int
		golden     string
	}{
		{name: "query --follow while the writer runs", args: "query --follow --output ndjson", keepWriter: true, lines: 4},
		{name: "tail after the writer has gone", args: "tail --output ndjson", lines: 4},
		{name: "tail as a table", args: "tail", lines: 5, golden: "tail/table-one-session"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			out := &lockedBuffer{}
			root := s.root(out, io.Discard, false, strings.Fields(c.args+" --session latest --limit 2")...)
			ctx, cancel := context.WithCancel(s.T().Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- root.ExecuteContext(ctx) }()
			s.Eventually(func() bool { return out.lines() == c.lines-2 }, 5*time.Second, time.Millisecond)

			w, err := store.OpenWriter(s.T().Context(), s.dir, func() time.Time { return testNow })
			s.Require().NoError(err)
			s.Require().NoError(w.Append(s.T().Context(), appendedWhileTailing()...))
			if !c.keepWriter {
				s.Require().NoError(w.Close())
			}
			s.Eventually(func() bool { return strings.Contains(out.String(), freshID[18:]) }, 5*time.Second, time.Millisecond)
			cancel()
			s.Require().NoError(<-done)
			if c.keepWriter {
				s.Require().NoError(w.Close())
			}

			s.Equal(c.lines, out.lines())
			if c.golden != "" {
				s.golden(c.golden, out.String())
				return
			}
			s.Equal(append(s.fixtureIDs([]int{18, 20}), lateID, freshID), s.ndjsonIDs(out.String()))
		})
	}
}

func (s *TailSuite) TestFollowRefusesOptionsThatOrderCountOrEndEvents() {
	for _, args := range []string{
		"query --follow " + argSortLevel, "query --follow " + argOrderAsc, "query --follow " + argAll,
		"query --follow --group-by agent", "query --follow --until 1h",
	} {
		s.Run(args, func() {
			s.writeStore()
			_, _, err := s.run(false, strings.Fields(args)...)
			s.Require().ErrorIs(err, errBadValue)
		})
	}
}

func (s *TailSuite) TestTailHasNoFlagThatOrdersCountsOrEndsEventsAndCannotStopFollowing() {
	for _, flag := range []string{argSortLevel, argOrderAsc, argAll, "--group-by agent", "--until 1h", "--follow=false"} {
		s.Run(flag, func() {
			s.writeStore()
			_, _, err := s.run(false, strings.Fields("tail "+flag)...)
			s.Require().ErrorContains(err, "unknown flag")
		})
	}
}

// lockedBuffer is a bytes.Buffer that tail can write to while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *lockedBuffer) lines() int {
	return strings.Count(b.String(), "\n")
}
