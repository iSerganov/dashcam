package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
)

type StatusSuite struct {
	cliSuite
}

func TestStatusSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(StatusSuite))
}

const argQueryJSON = "query --output json"

// sizeCapNotice is what the CLI says after a size cap removed the segment of fillerEvent, two
// days before testNow; that segment ended at 05:00 on the 25th in testZone.
const sizeCapNotice = "LOW history starts 2026-11-25: the 2.5 GiB size cap removed older LOW events (retention is 14 days)\n"

var (
	tinyCap = store.Retention{MaxAge: store.DefaultRetention.MaxAge, MaxBytes: 1}
	daysAgo = func(n int) time.Time { return testNow.AddDate(0, 0, -n) }
)

// retention is how a status case's store lost its oldest segment, if it did. The segment holds
// fillerEvent, at CRITICAL in the main chain when critical is set, at INFO when info is.
type retention struct {
	segmentAt, retainAt time.Time
	r                   store.Retention
	critical, info      bool
}

type statusGoldenCase struct {
	golden    string
	retention *retention
	health    *health.File
	args      string
}

func (s *StatusSuite) TestStatusMatchesItsGoldens() {
	for _, c := range statusGoldenCases() {
		s.Run(c.golden, func() {
			s.writeRetained(c.retention)
			s.writeHealth(c.health)
			out, errOut, err := s.run(false, strings.Fields("status "+c.args)...)
			s.Require().NoError(err)
			s.Empty(errOut)
			s.golden(c.golden, strings.ReplaceAll(out, s.dir, "DATA"))
		})
	}
}

func statusGoldenCases() []statusGoldenCase {
	return []statusGoldenCase{
		{golden: "status/no-retention-yet"},
		{golden: "status/recording", health: dashcamdHealth(eslogger.StateRunning, testNow.Add(-5*time.Second), time.Time{})},
		{
			golden: "status/recording-json", args: argJSON,
			health: dashcamdHealth(eslogger.StateRunning, testNow.Add(-5*time.Second), time.Time{}),
		},
		{golden: "status/paused-for-an-hour", health: pausedHealth(testNow.Add(50 * time.Minute))},
		{golden: "status/paused-until-resumed", health: pausedHealth(time.Time{})},
		{
			golden: "status/degraded-without-full-disk-access",
			health: dashcamdHealth(eslogger.StateNoFullDiskAccess, testNow.Add(-5*time.Second), time.Time{}),
		},
		{
			golden: "status/degraded-while-eslogger-restarts",
			health: dashcamdHealth(eslogger.StateRestarting, testNow.Add(-5*time.Second), time.Time{}),
		},
		{golden: "status/degraded-after-macos-dropped-events", health: droppedHealth(testNow.Add(-9 * time.Minute))},
		{golden: "status/recording-long-after-a-drop", health: droppedHealth(testNow.Add(-10 * time.Minute))},
		{golden: "status/network-recording", health: withNetwork(health.NetworkRecording)},
		{golden: "status/degraded-without-dns-capture", health: withNetwork(health.NetworkDegraded,
			"DNS capture is unavailable (no permission to open /dev/bpf: dashcamd must run as root), so hosts are named only by address")},
		{golden: "status/network-off", health: withNetwork(health.NetworkOff)},
		{
			golden: "status/stopped-when-the-health-file-is-stale",
			health: dashcamdHealth(eslogger.StateRunning, testNow.Add(-2*time.Minute), time.Time{}),
		},
		{
			golden: "status/stopped-cleanly",
			health: dashcamdHealth(eslogger.StateRunning, testNow.Add(-time.Minute), testNow.Add(-time.Minute)),
		},
		{
			golden:    "status/after-a-retention-by-age",
			retention: &retention{segmentAt: daysAgo(20), retainAt: testNow, r: store.DefaultRetention},
		},
		{
			golden:    "status/after-the-size-cap-shortened-the-history",
			retention: &retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			health:    lowTwoWeeks(),
		},
		{
			golden:    "status/after-a-size-cap-older-than-the-retention-period",
			retention: &retention{segmentAt: daysAgo(20), retainAt: daysAgo(20).Add(2 * time.Hour), r: tinyCap},
		},
		{
			golden:    "status/info-kept-two-weeks-and-cut-by-the-size-cap",
			retention: &retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap, info: true},
			health:    keptTwoWeeks(event.LevelInfo),
		},
		{
			golden:    "status/output-json",
			retention: &retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			health:    lowTwoWeeks(),
			args:      argJSON,
		},
	}
}

func (s *StatusSuite) TestOtherCommandsSayTheSizeCapNoticeOnStderrAndKeepJSONWhole() {
	cases := []struct {
		name      string
		retention retention
		health    *health.File
		args      string
		wantErr   string
	}{
		{
			name:      "query",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			health:    lowTwoWeeks(), args: argQueryJSON, wantErr: sizeCapNotice,
		},
		{
			name:      "query grouped",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			health:    lowTwoWeeks(), args: "query --group-by agent --output json", wantErr: sizeCapNotice,
		},
		{
			name:      "sessions",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			health:    lowTwoWeeks(), args: "sessions --output json", wantErr: sizeCapNotice,
		},
		{
			name:      "query after a size cap cut LOW history older than the day LOW is kept",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			args:      argQueryJSON,
		},
		{
			name:      "query after the size cap cut the main chain",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap, critical: true},
			args:      argQueryJSON,
			wantErr:   "history starts 2026-11-25: the 2.5 GiB size cap removed older events (retention is 14 days)\n",
		},
		{
			name:      "query after a retention by age",
			retention: retention{segmentAt: daysAgo(20), retainAt: testNow, r: store.DefaultRetention},
			args:      argQueryJSON,
		},
		{
			name:      "query after a size cap older than the one day dashcamd keeps",
			retention: retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap},
			health:    oneDayRetention(),
			args:      argQueryJSON,
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.writeRetained(&c.retention)
			s.writeHealth(c.health)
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

// dashcamdHealth is a health file dashcamd wrote at written, with eslogger in state, and
// stopped cleanly at stopped unless it is zero.
// pausedHealth is a dashcamd paused from the app until until, whose eslogger is also restarting.
func pausedHealth(until time.Time) *health.File {
	f := dashcamdHealth(eslogger.StateRestarting, testNow.Add(-5*time.Second), time.Time{})
	f.Paused = &health.Paused{By: event.ByApp, UID: 501, Since: testNow.Add(-10 * time.Minute), Until: until}
	return f
}

func dashcamdHealth(state eslogger.State, written, stopped time.Time) *health.File {
	return &health.File{
		PID: 4242, Started: testNow.Add(-time.Hour), Written: written, Stopped: stopped, LastBatch: written,
		Collector: health.Collector{
			State: string(state), EventsPerSec: 812.4, Lines: 260000, Events: 200000, Skipped: 60000,
			Dropped: 12, Restarts: 1, LastLine: written, Missing: []string{"kextload"},
		},
		Filter:    health.Filter{Kept: 70000, Dropped: 130000, Tracked: 9},
		Retention: health.RetentionOf(store.DefaultRetention),
	}
}

// droppedHealth is a running dashcamd's health file, whose eslogger last missed events at at.
func droppedHealth(at time.Time) *health.File {
	f := dashcamdHealth(eslogger.StateRunning, testNow.Add(-5*time.Second), time.Time{})
	f.Collector.LastDropped = at
	return f
}

// withNetwork is a running dashcamd's health file with network recording in state.
func withNetwork(state string, problems ...string) *health.File {
	f := dashcamdHealth(eslogger.StateRunning, testNow.Add(-5*time.Second), time.Time{})
	f.Network = &health.Network{
		State: state, Problems: problems, Flows: 3, Connects: 1250, Dropped: 40, NettopRestarts: 1,
		DNSInterfaces: 2, Names: 310,
	}
	return f
}

// lowTwoWeeks is a running dashcamd's health file, from one that keeps LOW events as long as the
// main chain, 14 days.
func lowTwoWeeks() *health.File {
	return keptTwoWeeks(event.LevelLow)
}

// keptTwoWeeks is a running dashcamd's health file, from one that keeps the events of level as
// long as the main chain, 14 days.
func keptTwoWeeks(level event.Level) *health.File {
	f := dashcamdHealth(eslogger.StateRunning, testNow, time.Time{})
	r := store.DefaultRetention
	r.LevelAge[level] = r.MaxAge
	f.Retention = health.RetentionOf(r)
	return f
}

func oneDayRetention() *health.File {
	f := dashcamdHealth(eslogger.StateRunning, testNow, time.Time{})
	f.Retention = health.RetentionOf(store.Retention{MaxAge: 24 * time.Hour, MaxBytes: 1 << 30})
	return f
}

func (s *StatusSuite) writeHealth(f *health.File) {
	if f != nil {
		s.Require().NoError(health.Write(s.dir, f))
	}
}

func (s *StatusSuite) writeRetained(rt *retention) {
	if rt != nil {
		filler := fillerEvent(rt.segmentAt)
		switch {
		case rt.critical:
			filler.Score, filler.Level = 95, event.LevelCritical
		case rt.info:
			filler.Score, filler.Level = 5, event.LevelInfo
		}
		s.appendAt(rt.segmentAt, filler)
	}
	s.writeStore()
	if rt != nil {
		s.retain(rt.retainAt, rt.r)
	}
}
