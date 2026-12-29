package eslogger

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect"
)

type ReadSuite struct {
	suite.Suite
}

func TestReadSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(ReadSuite))
}

func (s *ReadSuite) TestEveryFixtureLineIsSentOrCounted() {
	var lines [][]byte
	var stored int64
	for name := range fixtureKinds {
		for _, line := range fixtureLines(s.T(), name) {
			lines = append(lines, line)
			if _, ok, _ := Decode(line); ok {
				stored++
			}
		}
	}
	rd, recs := s.read(append(bytes.Join(lines, []byte("\n")), '\n'), 4<<20)

	st := rd.Stats()
	s.Len(recs, int(stored))
	s.Equal(counts{int64(len(lines)), stored, int64(len(lines)) - stored, 0}, counts{st.Lines, st.Events, st.Skipped, st.DecodeErrors})
	s.Equal(collect.StateRunning, st.State)
	s.False(st.LastLine.IsZero())
}

func (s *ReadSuite) TestLinesAreCounted() {
	skippedClose := line("close", `{"modified":false,"target":{"path":"/Users/dev/work/main.go"}}`)
	cases := []struct {
		name        string
		lines       [][]byte
		wantEvents  int64
		wantErrors  int64
		wantSkipped int64
		wantDropped int64
	}{
		{"a gap in global_seq_num counts the events that never arrived", [][]byte{seq(1), seq(2), seq(5), seq(6)}, 4, 0, 0, 2},
		{"an over-long line is an error, and reading goes on", [][]byte{seq(1), bytes.Repeat([]byte("x"), 5000), seq(3)}, 2, 1, 0, 0},
		{"a line that fails to decode leaves no gap after it", [][]byte{seq(1), []byte("not json"), seq(9)}, 2, 1, 0, 0},
		{"a skipped line is counted and its number is no gap", [][]byte{seq(1218), skippedClose, seq(1220)}, 2, 0, 1, 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			rd, recs := s.read(append(bytes.Join(c.lines, []byte("\n")), '\n'), 2000)
			st := rd.Stats()
			s.Len(recs, int(c.wantEvents))
			s.Equal(int64(len(c.lines)), st.Lines)
			s.Equal(
				counts{c.wantEvents, c.wantErrors, c.wantSkipped, c.wantDropped},
				counts{st.Events, st.DecodeErrors, st.Skipped, st.Dropped},
			)
			s.Equal(c.wantDropped == 0, st.LastDropped.IsZero(), "a drop has a time")
		})
	}
}

func (s *ReadSuite) TestALastLineWithNoNewlineIsRead() {
	rd, _ := s.read(bytes.Join([][]byte{seq(1), seq(2)}, []byte("\n")), 2000)
	s.Equal(int64(2), rd.Stats().Events)
}

func (s *ReadSuite) TestReadingGoesOnWhenNobodyTakesRecordsAfterTheContextEnds() {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rd := &reader{maxLine: 2000}
	s.Require().NoError(rd.read(ctx, bytes.NewReader(bytes.Join([][]byte{seq(1), seq(2)}, []byte("\n"))), make(chan collect.Record)))
	s.Equal(int64(2), rd.Stats().Lines)
}

// counts groups four counters so one assertion shows them all.
type counts [4]int64

// read runs a reader with the given line limit over data, and returns it with the records sent.
func (s *ReadSuite) read(data []byte, maxLine int) (*reader, []collect.Record) {
	rd := &reader{maxLine: maxLine}
	out := make(chan collect.Record, 1000)
	s.Require().NoError(rd.read(context.Background(), bytes.NewReader(data), out))
	close(out)
	var recs []collect.Record
	for rec := range out {
		recs = append(recs, rec)
	}
	return rd, recs
}

// seq is an exit line with the given global_seq_num.
func seq(n int) []byte {
	return bytes.Replace(line("exit", `{"stat":0}`), []byte(`"global_seq_num":1219`), fmt.Appendf(nil, `"global_seq_num":%d`, n), 1)
}
