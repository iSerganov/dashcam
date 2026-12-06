//go:build integration && darwin

// Package itest runs the built dashcamd and dashcam end to end, with a fake eslogger, so it
// needs no root. Run it with make test.integration.
package itest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
)

const (
	fixtureDir = "../testdata/eslogger/26.5"
	fakePath   = "../internal/collect/darwin/eslogger/testdata/fake-eslogger.sh"
	// agent is no real agent's name, so dashcamd's seed finds no process of the machine running
	// the test.
	agent = "itest-agent"
)

type EndToEndSuite struct {
	suite.Suite

	bin string
}

func TestEndToEndSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(EndToEndSuite))
}

func (s *EndToEndSuite) SetupSuite() {
	s.bin = s.T().TempDir()
	build := exec.CommandContext(s.T().Context(), "go", "build", "-o", s.bin+"/", "../cmd/dashcam", "../cmd/dashcamd") //nolint:gosec // builds this repository
	out, err := build.CombinedOutput()
	s.Require().NoError(err, string(out))
}

// run is one dashcamd run: its data folder, a decoy HOME and the process.
type run struct {
	data, home, log string
	cmd             *exec.Cmd
}

// logs returns what dashcamd wrote to stderr so far.
func (r *run) logs() string {
	data, _ := os.ReadFile(r.log)
	return string(data)
}

func (s *EndToEndSuite) TestEveryAgentTreeEventIsStoredWithItsKindAndNothingElse() {
	st, err := newStream(fixtureDir, agent)
	s.Require().NoError(err)
	wantKinds, wantTypes := expected(s, st.tree)
	outsideKinds, _ := expected(s, st.outside)
	r := s.start(st)

	var (
		last    recording
		lastErr error
	)
	s.waitFor(func() bool {
		last, lastErr = s.tryStatus(r)
		return lastErr == nil && last.State == "recording" && last.Dashcamd.Filter.Kept == int64(len(wantKinds))
	}, func() string {
		return fmt.Sprintf("every tree event kept (%d); last status %+v, err %v; dashcamd: %s", len(wantKinds), last, lastErr, r.logs())
	})
	events := s.query(r)
	gotKinds := map[event.Kind]int{}
	for _, ev := range events {
		gotKinds[ev.Kind]++
		s.True(st.pids[ev.Proc.PID], "event %s comes from pid %d, outside the tree", ev.ID, ev.Proc.PID)
	}
	s.Equal(count(wantKinds), gotKinds)
	// Every recorded close is of a file that was not modified, which dashcamd skips by design.
	s.Equal(wantTypes, fixtureTypes(s, st))
	s.False(wantTypes["close"])
	rec := s.status(r)
	s.Equal(int64(len(outsideKinds)), rec.Dashcamd.Filter.Dropped)
	s.Zero(rec.Dashcamd.Collector.DecodeErrors)
	s.Zero(rec.Dashcamd.Collector.Dropped)

	s.Require().NoError(r.cmd.Process.Signal(syscall.SIGTERM))
	s.Require().NoError(r.cmd.Wait(), r.logs())
	s.Equal("stopped", s.status(r).State)
	s.Len(s.query(r), len(events))
	for _, args := range [][]string{
		{"sessions"}, {"query"}, {"query", "--group-by", "agent"}, {"explain", events[0].ID}, {"verify"}, {"status"},
	} {
		s.cli(r, args...)
	}
}

// start writes the stream and a wrapper that runs the fake eslogger over it, then starts
// dashcamd with that wrapper as its eslogger.
func (s *EndToEndSuite) start(st *stream) *run {
	dir := s.T().TempDir()
	r := &run{data: filepath.Join(dir, "data"), home: filepath.Join(dir, "home"), log: filepath.Join(dir, "dashcamd.log")}
	s.Require().NoError(os.MkdirAll(r.home, 0o750))
	lines, list, fake := filepath.Join(dir, "stream.ndjson"), abs(s, fixtureDir+"/list-events.txt"), abs(s, fakePath)
	s.Require().NoError(st.write(lines))
	wrapper := filepath.Join(dir, "eslogger")
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_LIST=%q FAKE_LINES=%q\nexec /bin/sh %q \"$@\"\n", list, lines, fake)
	s.Require().NoError(os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // the wrapper must be executable

	args := []string{"--data-dir", r.data, "--eslogger", wrapper, "--agents", agent}
	r.cmd = exec.CommandContext(s.T().Context(), filepath.Join(s.bin, "dashcamd"), args...) //nolint:gosec // the test's own build
	r.cmd.Env = append(os.Environ(), "HOME="+r.home)
	log, err := os.Create(r.log)
	s.Require().NoError(err)
	defer func() { s.Require().NoError(log.Close()) }()
	r.cmd.Stderr = log
	s.Require().NoError(r.cmd.Start())
	s.T().Cleanup(func() {
		if r.cmd.ProcessState == nil {
			_ = r.cmd.Process.Kill()
			_ = r.cmd.Wait()
		}
	})
	return r
}

type recording struct {
	State    string       `json:"state"`
	Dashcamd *health.File `json:"dashcamd"`
}

// tryStatus returns an error rather than failing the test, so a waitFor condition can poll it
// before dashcamd has created the store.
func (s *EndToEndSuite) tryStatus(r *run) (recording, error) {
	out, err := s.tryCLI(r, "status", "--output", "json")
	if err != nil {
		return recording{}, err
	}
	var v struct {
		Recording recording `json:"recording"`
	}
	err = json.Unmarshal([]byte(out), &v)
	return v.Recording, err
}

func (s *EndToEndSuite) status(r *run) recording {
	rec, err := s.tryStatus(r)
	s.Require().NoError(err, "dashcamd: %s", r.logs())
	return rec
}

func (s *EndToEndSuite) query(r *run) []event.Event {
	// Every M5 event is INFO, since nothing scores events yet.
	out := s.cli(r, "query", "--all", "--output", "ndjson", "--since", "400d", "--min-level", "INFO")
	var events []event.Event
	for line := range strings.Lines(out) {
		var ev event.Event
		s.Require().NoError(json.Unmarshal([]byte(line), &ev))
		events = append(events, ev)
	}
	return events
}

// tryCLI runs dashcam on r's store and returns its stdout, or an error that holds its stderr.
func (s *EndToEndSuite) tryCLI(r *run, args ...string) (string, error) {
	cmd := exec.CommandContext(s.T().Context(), filepath.Join(s.bin, "dashcam"), append(args, "--data-dir", r.data)...) //nolint:gosec // the test's own build
	cmd.Env = append(os.Environ(), "HOME="+r.home)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("dashcam %v: %w: %s", args, err, stderr.String())
	}
	return stdout.String(), nil
}

// cli runs dashcam on r's store and requires it to exit 0.
func (s *EndToEndSuite) cli(r *run, args ...string) string {
	out, err := s.tryCLI(r, args...)
	s.Require().NoError(err, "dashcamd: %s", r.logs())
	return out
}

// waitFor waits up to 30 s, since dashcamd rewrites its health file every 10 s, and says what it
// waited for if cond never holds.
func (s *EndToEndSuite) waitFor(cond func() bool, what func() string) {
	if !s.Eventually(cond, 30*time.Second, 200*time.Millisecond) {
		s.FailNow("waiting for " + what())
	}
}

// expected decodes lines as dashcamd does, and returns the kind of each line it stores and the
// eslogger event types those lines have.
func expected(s *EndToEndSuite, lines [][]byte) ([]event.Kind, map[string]bool) {
	var kinds []event.Kind
	types := map[string]bool{}
	for _, line := range lines {
		rec, stored, err := eslogger.Decode(line)
		s.Require().NoError(err)
		if stored {
			kinds = append(kinds, rec.Event.Kind)
			m, err := parse(line)
			s.Require().NoError(err)
			for name := range m["event"].(map[string]any) { //nolint:forcetypeassert // Decode accepted the line
				types[name] = true
			}
		}
	}
	return kinds, types
}

// fixtureTypes returns the eslogger event types of the fixtures, but close.
func fixtureTypes(s *EndToEndSuite, st *stream) map[string]bool {
	types := map[string]bool{}
	for _, line := range st.outside {
		m, err := parse(line)
		s.Require().NoError(err)
		for name := range m["event"].(map[string]any) { //nolint:forcetypeassert // a fixture line
			if name != "close" {
				types[name] = true
			}
		}
	}
	return types
}

func count(kinds []event.Kind) map[event.Kind]int {
	n := map[event.Kind]int{}
	for _, k := range kinds {
		n[k]++
	}
	return n
}

func abs(s *EndToEndSuite, path string) string {
	p, err := filepath.Abs(path)
	s.Require().NoError(err)
	return p
}
