package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/service"
)

const argsDoctor = "doctor"

type DoctorSuite struct {
	cliSuite
}

func TestDoctorSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(DoctorSuite))
}

// healthy is the health file of a dashcamd that has nothing to report.
func healthy() *health.File {
	f := withNetwork(health.NetworkRecording)
	f.Version, f.Collector.Missing = testVersion, nil
	return f
}

// changed is healthy after change.
func changed(change func(f *health.File)) *health.File {
	f := healthy()
	change(f)
	return f
}

type doctorGoldenCase struct {
	golden  string
	health  *health.File
	install service.Inspection
	cut     *retention
	args    string
	// noSocket leaves out the dashcamd that answers.
	noSocket bool
	// reply is what dashcamd answers.
	reply   control.Reply
	wantErr error
}

func (s *DoctorSuite) TestDoctorMatchesItsGoldens() {
	for _, c := range doctorGoldenCases() {
		s.Run(c.golden, func() {
			s.install = c.install
			s.writeRetained(c.cut)
			s.writeHealth(c.health)
			socket := s.socketPath()
			if !c.noSocket {
				s.serve(socket, c.reply)
			}
			out, err := s.runAt(socket, argsDoctor+" "+c.args)
			s.Require().ErrorIs(err, c.wantErr)
			s.golden(c.golden, strings.ReplaceAll(strings.ReplaceAll(out, socket, "SOCKET"), s.dir, "DATA"))
		})
	}
}

func doctorGoldenCases() []doctorGoldenCase {
	return []doctorGoldenCase{
		{golden: "doctor/healthy", health: healthy()},
		{golden: "doctor/healthy-json", health: healthy(), args: argJSON},
		{
			golden: "doctor/no-full-disk-access", wantErr: errUnhealthy,
			health: changed(func(f *health.File) { f.Collector.State = string(eslogger.StateNoFullDiskAccess) }),
		},
		{
			golden: "doctor/not-installed", noSocket: true, wantErr: errUnhealthy,
			install: service.Inspection{Files: service.ErrFiles, Service: service.ErrNotLoaded, Right: service.ErrRight},
		},
		{
			golden: "doctor/dashcamd-keeps-ending", noSocket: true, wantErr: errUnhealthy,
			install: service.Inspection{Service: service.ErrNotRunning},
			health:  changed(func(f *health.File) { f.Written = testNow.Add(-time.Minute) }),
		},
		{golden: "doctor/still-opening-its-store", noSocket: true, wantErr: errUnhealthy},
		{
			golden: "doctor/a-status-without-the-store", health: healthy(),
			reply: control.Reply{Status: &control.Status{}, Error: "context deadline exceeded"},
		},
		{golden: "doctor/busy", health: healthy(), reply: control.Reply{Error: control.ReplyBusy}},
		{
			golden: "doctor/another-dashcamd-answers", health: healthy(), wantErr: errUnhealthy,
			reply: control.Reply{Status: &control.Status{DataDir: "/tmp/other"}},
		},
		{golden: "doctor/after-an-upgrade-without-install", health: changed(func(f *health.File) { f.Version = "v0.0.9" })},
		{golden: "doctor/a-dashcamd-from-before-versions", health: changed(func(f *health.File) { f.Version = "" })},
		{golden: "doctor/paused", health: changed(func(f *health.File) { f.Paused = pausedHealth(time.Time{}).Paused })},
		{
			golden: "doctor/eslogger-restarting", wantErr: errUnhealthy,
			health: changed(func(f *health.File) { f.Collector.State = string(eslogger.StateRestarting) }),
		},
		{
			golden: "doctor/eslogger-silent", wantErr: errUnhealthy,
			health: changed(func(f *health.File) { f.Collector.LastLine = f.Written.Add(-quietFor - time.Second) }),
		},
		{golden: "doctor/events-lost", health: changed(func(f *health.File) {
			f.Collector.LastDropped, f.Collector.DecodeErrors, f.Collector.Missing = testNow.Add(-time.Minute), 1200, []string{"kextload"}
		})},
		{golden: "doctor/network-degraded", health: changed(func(f *health.File) {
			f.Network.State, f.Network.Problems = health.NetworkDegraded, []string{"DNS capture is unavailable"}
		})},
		{golden: "doctor/network-off", health: changed(func(f *health.File) { f.Network.State = health.NetworkOff })},
		{
			golden: "doctor/size-cap-shortened-the-history", health: healthy(),
			cut: &retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap, critical: true},
		},
	}
}

func (s *DoctorSuite) TestDoctorNeverCallsHealthyWhatStatusDoesNot() {
	for _, c := range statusGoldenCases() {
		if c.health == nil {
			continue
		}
		s.Run(c.golden, func() {
			c.health.Version, c.health.Collector.Missing = testVersion, nil
			s.writeStore()
			s.writeHealth(c.health)
			state, _ := health.Recording(c.health, testNow, testZone)
			socket := s.socketPath()
			s.serve(socket, control.Reply{Status: &control.Status{}})
			out, _ := s.runAt(socket, argsDoctor)
			good := !strings.Contains(out, "warn  ") && !strings.Contains(out, "fail  ")
			s.Equal(state == health.StateRecording, good, out)
		})
	}
}

func (s *DoctorSuite) TestAJustStartedDashcamdMayHaveReadNothingYet() {
	s.writeStore()
	s.writeHealth(changed(func(f *health.File) { f.Started, f.Collector.LastLine = f.Written.Add(-time.Second), time.Time{} }))
	socket := s.socketPath()
	s.serve(socket, control.Reply{Status: &control.Status{}})
	_, err := s.runAt(socket, argsDoctor)
	s.NoError(err)
}

func (s *DoctorSuite) TestAUserWhoMayNotReadTheStoreIsToldToUseSudo() {
	if os.Geteuid() == 0 {
		s.T().Skip("root may read everything")
	}
	s.writeStore()
	s.writeHealth(healthy())
	socket := s.socketPath()
	s.serve(socket, control.Reply{})
	s.Require().NoError(os.Chmod(socket, 0))
	s.Require().NoError(os.Chmod(s.dir, 0))
	defer func() { s.NoError(os.Chmod(s.dir, 0o700)) }() //nolint:gosec // a folder needs its x bit to be removed
	out, err := s.runAt(socket, argsDoctor)
	s.Require().ErrorIs(err, errUnhealthy)
	s.Equal(3, strings.Count(out, asAdmin), out)
	s.NotContains(out, reinstall)
}

func (s *DoctorSuite) TestADashcamdStartedByHandIsNotCheckedAsAService() {
	s.install = service.Inspection{Files: service.ErrFiles}
	s.writeRetained(&retention{segmentAt: daysAgo(2), retainAt: testNow, r: tinyCap, critical: true})
	s.writeHealth(changed(func(f *health.File) {
		f.Version, f.Collector.State = "v0.0.9", string(eslogger.StateNoFullDiskAccess)
	}))
	socket := s.socketPath()
	s.serve(socket, control.Reply{Status: &control.Status{DataDir: "/tmp/other"}})
	byHand := s.dir
	s.dir = s.T().TempDir() // the folder of the installed dashcamd
	out, err := s.runAt(socket, argsDoctor+" --data-dir "+byHand)
	s.Require().ErrorIs(err, errUnhealthy)
	s.golden("doctor/started-by-hand", out)
}

func (s *DoctorSuite) TestTheFolderOfTheAnsweringDashcamdMayBeNamedThroughALink() {
	s.writeStore()
	s.writeHealth(healthy())
	link := filepath.Join(s.T().TempDir(), "link")
	s.Require().NoError(os.Symlink(s.dir, link))
	socket := s.socketPath()
	s.serve(socket, control.Reply{Status: &control.Status{DataDir: link}})
	_, err := s.runAt(socket, argsDoctor)
	s.NoError(err)
}
