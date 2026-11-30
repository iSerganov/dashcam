package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/store"
)

type StatusSuite struct {
	cliSuite
}

func TestStatusSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(StatusSuite))
}

// sizeCapNotice is what the CLI says after a size cap removed the segment of fillerEvent, two
// days before testNow; that segment ended at 05:00 on the 25th in testZone.
const sizeCapNotice = "history starts 2026-11-25: the 20 GiB size cap removed older events (retention is 14 days)\n"

var (
	tinyCap = store.Retention{MaxAge: store.DefaultRetention.MaxAge, MaxBytes: 1}
	daysAgo = func(n int) time.Time { return testNow.AddDate(0, 0, -n) }
)

// retention is how a status case's store lost its oldest segment, if it did.
type retention struct {
	segmentAt, retainAt time.Time
	r                   store.Retention
}

func (s *StatusSuite) TestStatusMatchesItsGoldens() {
	cases := []struct {
		golden    string
		retention *retention
		args      string
	}{
		{golden: "status/no-retention-yet"},
		{
			golden:    "status/after-a-retention-by-age",
			retention: &retention{segmentAt: daysAgo(20), retainAt: testNow, r: store.DefaultRetention},
		},
		{
			golden:    "status/after-the-size-cap-shortened-the-history",
			retention: &retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
		},
		{
			golden:    "status/after-a-size-cap-older-than-the-retention-period",
			retention: &retention{segmentAt: daysAgo(20), retainAt: daysAgo(20).Add(2 * time.Hour), r: tinyCap},
		},
		{
			golden:    "status/output-json",
			retention: &retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			args:      argJSON,
		},
	}
	for _, c := range cases {
		s.Run(c.golden, func() {
			s.writeRetained(c.retention)
			out, errOut, err := s.run(false, strings.Fields("status "+c.args)...)
			s.Require().NoError(err)
			s.Empty(errOut)
			s.golden(c.golden, strings.ReplaceAll(out, s.dir, "DATA"))
		})
	}
}

func (s *StatusSuite) TestOtherCommandsSayTheSizeCapNoticeOnStderrAndKeepJSONWhole() {
	cases := []struct {
		name      string
		retention retention
		args      string
		wantErr   string
	}{
		{
			name:      "query",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			args:      "query --output json", wantErr: sizeCapNotice,
		},
		{
			name:      "query grouped",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			args:      "query --group-by agent --output json", wantErr: sizeCapNotice,
		},
		{
			name:      "sessions",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			args:      "sessions --output json", wantErr: sizeCapNotice,
		},
		{
			name:      "query after a retention by age",
			retention: retention{segmentAt: daysAgo(20), retainAt: testNow, r: store.DefaultRetention},
			args:      "query --output json",
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeRetained(&c.retention)
			out, errOut, err := s.run(false, strings.Fields(c.args)...)
			s.Require().NoError(err)
			s.Equal(c.wantErr, errOut)
			s.True(json.Valid([]byte(out)), out)
		})
	}
}

func (s *StatusSuite) TestStatusRefusesAStoreThatDoesNotExistYet() {
	_, _, err := s.run(false, "status")
	s.Require().ErrorIs(err, errNoStore)
}

func (s *StatusSuite) writeRetained(rt *retention) {
	if rt != nil {
		s.appendAt(rt.segmentAt, fillerEvent(rt.segmentAt))
	}
	s.writeStore()
	if rt != nil {
		s.retain(rt.retainAt, rt.r)
	}
}
