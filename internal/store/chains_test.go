package store

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/event/synth"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/store/segment"
)

func (s *RebuildSuite) TestEachLevelIsWrittenToItsOwnChain() {
	s.writeStore()

	chainOfLevel := map[event.Level]string{
		event.LevelInfo: infoChain, event.LevelLow: lowChain, event.LevelMedium: mediumChain, event.LevelHigh: highChain,
		event.LevelCritical: mainChain,
	}
	heads := s.snapshot().heads
	for _, c := range chains {
		types, levels := s.chainContent(c)
		s.NotEmpty(levels, "chain %q holds events", c)
		for _, level := range levels {
			s.Equal(chainOfLevel[level], c, "an event of level %s is in chain %q", level, c)
		}
		if c != "" {
			s.Equal([]string{event.RecordTypeEvent}, types, "chain %q holds only events", c)
		}
		s.NotEmpty(heads[c].Hash, "the index records the head of chain %q", c)
	}
	types, _ := s.chainContent("")
	s.Contains(types, event.RecordTypeSession, "the session records are in the main chain")
	s.Contains(types, event.RecordTypePause, "the pause records are in the main chain")

	found, err := Verify(s.T().Context(), s.dir)
	s.Require().NoError(err)
	s.Require().Len(found, len(chains))
	for i, v := range found {
		s.Equal(chains[i], v.Chain)
		s.Equal(heads[v.Chain].Hash, v.Head)
	}
}

func (s *RebuildSuite) TestVerifyFindsABreakInALevelsChain() {
	cases := []struct {
		name    string
		damage  func()
		wantErr error
	}{
		{name: "edited event", damage: s.editNewestSegment("low", func(data []byte) []byte {
			return bytes.Replace(data, []byte(`"kind":"`), []byte(`"kind":"x`), 1)
		}), wantErr: chain.ErrBadHash},
		{name: "last event deleted", damage: s.editNewestSegment("low", func(data []byte) []byte {
			return data[:bytes.LastIndexByte(data[:len(data)-1], '\n')+1]
		}), wantErr: chain.ErrHeadMismatch},
		{name: "chain folder deleted", damage: func() {
			s.Require().NoError(os.RemoveAll(chainDir(s.dir, "low")))
		}, wantErr: chain.ErrHeadMismatch},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeStore()
			c.damage()

			_, err := Verify(s.T().Context(), s.dir)

			s.Require().ErrorIs(err, c.wantErr)
			s.ErrorContains(err, `chain "low"`)
		})
	}
}

func (s *RebuildSuite) TestAStoreWrittenBeforeEachLevelHadItsChainIsKept() {
	old, err := segment.Open(EventsDir(s.dir), s.now)
	s.Require().NoError(err)
	g := synth.New(9, time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC))
	before := s.batch(g, 300)
	_, err = old.Append(append(before, g.Sessions()[0])...)
	s.Require().NoError(err)
	s.Require().NoError(old.Close())

	w, err := OpenWriter(s.T().Context(), s.dir, s.now)
	s.Require().NoError(err)
	s.Require().NoError(w.Append(s.T().Context(), s.batch(g, 300)...))
	s.Require().NoError(w.Close())

	found, err := Verify(s.T().Context(), s.dir)
	s.Require().NoError(err)
	s.Len(found, len(chains))
	_, levels := s.chainContent("")
	s.Contains(levels, event.LevelInfo, "the events written before stay in the main chain")
	got := s.snapshot()
	s.Len(got.rows, 600)
	_, err = Rebuild(s.T().Context(), s.dir)
	s.Require().NoError(err)
	s.Equal(got, s.snapshot())
}

func (s *RetainSuite) TestTheSizeCapRemovesTheLowestLevelFirst() {
	cases := []struct {
		name string
		// overCap is how far the store is over the cap.
		overCap         int64
		wantInfoRemoved int
		wantMainRemoved int
	}{
		{name: "one byte over the cap removes the oldest INFO segment", overCap: 1, wantInfoRemoved: 1},
		{name: "a cap that only an empty store meets removes every closed segment", overCap: 1 << 40, wantInfoRemoved: 3, wantMainRemoved: 3},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			w := s.openWriter()
			for _, end := range []time.Time{ago(3 * time.Hour), ago(2 * time.Hour), ago(time.Hour), retainNow} {
				s.writeLevelHours(w, event.LevelInfo, end)
				s.writeHours(w, end)
			}
			size, _, err := w.size(s.T().Context())
			s.Require().NoError(err)
			maxBytes := max(size-c.overCap, 1)

			recs, err := w.Retain(s.T().Context(), retainNow, Retention{MaxAge: 30 * day, MaxBytes: maxBytes})
			s.Require().NoError(err)
			s.Require().NoError(w.Close())

			s.Len(s.chainFiles("info"), 4-c.wantInfoRemoved)
			s.Len(s.segmentFiles(), 4-c.wantMainRemoved)
			s.Require().NotEmpty(recs)
			s.Equal(c.wantInfoRemoved, recs[0].Segments, "the INFO chain's record comes first")
			s.True(recs[0].BySize)
			s.Equal(recs[0].Anchor, s.verifyChain("info").Anchor)
			s.requireRebuildGivesTheSameIndex()
		})
	}
}

// chainContent returns the record types in chain c, each once in the order first seen, and the
// level of each event.
func (s *storeSuite) chainContent(c string) ([]string, []event.Level) {
	var types []string
	var levels []event.Level
	s.Require().NoError(scanChain(s.dir, c, segment.Location{}, func(_ segment.Location, line []byte) error {
		var rec struct {
			RecordType string      `json:"record_type"`
			Level      event.Level `json:"level"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return err
		}
		if rec.RecordType == event.RecordTypeEvent {
			levels = append(levels, rec.Level)
		}
		if !slices.Contains(types, rec.RecordType) {
			types = append(types, rec.RecordType)
		}
		return nil
	}))
	return types, levels
}

// editNewestSegment returns a damage that rewrites the newest segment of chain c with edit.
func (s *storeSuite) editNewestSegment(c string, edit func([]byte) []byte) func() {
	return func() {
		segments := s.chainFiles(c)
		s.Require().NotEmpty(segments)
		root, err := os.OpenRoot(chainDir(s.dir, c))
		s.Require().NoError(err)
		defer func() { s.Require().NoError(root.Close()) }()
		newest := segments[len(segments)-1]
		data, err := root.ReadFile(newest)
		s.Require().NoError(err)
		s.Require().NoError(root.WriteFile(newest, edit(data), 0o600))
	}
}
