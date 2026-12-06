package main

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

type TrimSuite struct {
	suite.Suite
}

func TestTrimSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(TrimSuite))
}

const trimAgent = "claude"

var trimT0 = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func readOf(path string, folder bool) *eslogger.Record {
	return &eslogger.Record{
		Event: event.Event{
			Time: trimT0, Kind: event.KindFileRead, Proc: event.Proc{PID: 10, Exe: "/usr/bin/git"},
			File: &event.File{Path: path},
		},
		Directory: folder,
	}
}

func (s *TrimSuite) TestEachStepLeavesFewerEventsAndSummariesCountWhatWasLeftOut() {
	tr := newTrim([]string{trimAgent})
	tr.seed(strings.NewReader("10 1 /usr/local/bin/claude\n"))
	for range 5 {
		tr.addRecord(readOf("/work/a.go", false))
	}
	tr.addRecord(readOf("/work/b.go", false))
	tr.addRecord(readOf("/work", true))
	tr.addRecord(readOf("/work", true))
	other := readOf("/work/c.go", false)
	other.Event.Proc.PID = 99
	tr.addRecord(other)

	tr.finish()

	s.Equal([]int64{8, 6, 2}, []int64{tr.trees.events, tr.folders.events, tr.merged.events})
	s.Equal(1, tr.summaryRecords)
	s.Less(tr.merged.bytes, tr.folders.bytes)
	s.Less(tr.folders.bytes, tr.trees.bytes)
}

func (s *TrimSuite) TestTheReportHoldsCountsOnly() {
	tr := newTrim([]string{trimAgent})
	tr.seed(strings.NewReader("10 1 /usr/local/bin/claude\n"))
	tr.addRecord(readOf("/work/secret-name.go", false))
	tr.finish()
	var out strings.Builder

	tr.report(&out, time.Minute)

	s.NotContains(out.String(), "secret-name")
	s.NotContains(out.String(), "git")
	s.Contains(out.String(), "MB PER HOUR")
}
