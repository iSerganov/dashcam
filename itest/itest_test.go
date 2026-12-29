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
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/store"
)

const (
	fixtureDir = "../testdata/eslogger/26.5"
	fakePath   = "../internal/collect/darwin/eslogger/testdata/fake-eslogger.sh"
)

// agents are no real agent's names, so dashcamd's seed finds no process of the machine running
// the test.
var agents = []string{"itest-agent-a", "itest-agent-b", "itest-agent-c"}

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

// run is one dashcamd run: its data folder, a decoy HOME and the process. later is the FIFO the
// fake eslogger reads the stream's later lines from, and sent how many lines it printed before.
type run struct {
	data, home, log string
	later           string
	sent            int
	cmd             *exec.Cmd
}

// logs returns what dashcamd wrote to stderr so far.
func (r *run) logs() string {
	data, _ := os.ReadFile(r.log)
	return string(data)
}

func (s *EndToEndSuite) TestEveryAgentTreeEventIsStoredWithItsKindAndNothingElse() {
	st, err := newStream(fixtureDir, agents)
	s.Require().NoError(err)
	wantKinds, wantTypes := expected(s, st.tree)
	// Network recording is checked on its own, and needs root for DNS capture, which would leave
	// the status degraded here.
	r := s.start(st, agents, "--no-network")

	var (
		last    recording
		lastErr error
	)
	s.waitFor(func() bool {
		last, lastErr = s.tryStatus(r)
		return lastErr == nil && last.State == "recording" && last.Dashcamd.Filter.Kept == int64(s.keptEvents(st.tree))
	}, func() string {
		return fmt.Sprintf("every tree event kept (%d); last status %+v, err %v; dashcamd: %s", s.keptEvents(st.tree), last, lastErr, r.logs())
	})
	s.Require().NoError(r.cmd.Process.Signal(syscall.SIGTERM))
	s.Require().NoError(r.cmd.Wait(), r.logs())

	events := s.query(r)
	observed := map[event.Kind]int{}
	for _, ev := range events {
		observed[ev.Kind] += max(ev.Count, 1)
		_, inTree := st.owner[ev.Proc.PID]
		s.True(inTree, "event %s comes from pid %d, outside every tree", ev.ID, ev.Proc.PID)
	}
	directories, listings := s.leftOut(r)
	s.Positive(listings, "the fixtures hold listings that no rule scores")
	observed[event.KindFileReaddir] += listings
	s.Equal(count(wantKinds), observed, "every event of the trees is stored, merged repeats and listings counted")
	// Every recorded close is of a file that was not modified, which dashcamd skips by design.
	s.Equal(wantTypes, fixtureTypes(s, st))
	s.False(wantTypes["close"])
	rec := s.status(r)
	s.Equal(int64(s.keptEvents(st.outside)), rec.Dashcamd.Filter.Dropped)
	s.Zero(rec.Dashcamd.Collector.DecodeErrors)
	s.Zero(rec.Dashcamd.Collector.Dropped)
	s.Equal("stopped", rec.State)
	s.Len(s.query(r), len(events))

	s.checkSessions(st, events)
	s.Positive(directories, "the fixtures hold folder opens")
	s.Equal(s.keptEvents(st.tree)-len(wantKinds), directories)
	s.checkCLIShowsThreeSessions(r)
	for _, args := range [][]string{
		{"query"}, {"query", "--group-by", "agent"}, {"explain", events[0].ID}, {"verify"}, {"status"},
	} {
		s.cli(r, args...)
	}
}

// leftOut adds up the folder opens and listings in the store's summary records, which no command
// shows.
func (s *EndToEndSuite) leftOut(r *run) (directories, listings int) {
	files, err := filepath.Glob(filepath.Join(store.EventsDir(r.data), "*.ndjson"))
	s.Require().NoError(err)
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // the test's own temp folder
		s.Require().NoError(err)
		for line := range bytes.Lines(data) {
			var rec event.SummaryRecord
			if bytes.HasPrefix(line, []byte(`{"record_type":"summary"`)) {
				s.Require().NoError(json.Unmarshal(line, &rec))
				directories += rec.Directories
				listings += rec.Listings
			}
		}
	}
	return directories, listings
}

// checkCLIShowsThreeSessions wants dashcam sessions and query --group-by session to show one row
// per agent, and no event outside a session.
func (s *EndToEndSuite) checkCLIShowsThreeSessions(r *run) {
	var sessions []struct {
		Agent event.Agent `json:"agent"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.cli(r, "sessions", "--since", "400d", "--output", "json")), &sessions))
	// dashcamd also seeds a session for any real agent running on the machine that runs the test,
	// so only the generated agents are counted.
	names, total := map[string]bool{}, 0
	for _, sess := range sessions {
		if slices.Contains(agents, sess.Agent.Name) {
			names[sess.Agent.Name] = true
			total++
		}
	}
	s.Equal(len(agents), total)
	s.Len(names, len(agents))

	var groups []struct {
		Session string `json:"session"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.cli(r, "query", "--group-by", "session", "--since", "400d", "--min-level", "INFO", "--output", "json")), &groups))
	s.Len(groups, len(agents))
	for _, g := range groups {
		s.NotEmpty(g.Session, "an event with no session")
	}
}

// keptEvents is how many of lines the tree filter sees: the ones that decode to an event, folder
// opens included.
func (s *EndToEndSuite) keptEvents(lines [][]byte) int {
	n := 0
	for _, line := range lines {
		_, stored, err := eslogger.Decode(line)
		s.Require().NoError(err)
		if stored {
			n++
		}
	}
	return n
}

// checkSessions holds the stored events to the roadmap's attribution check, and the CLI to three
// sessions. It logs numbers only.
func (s *EndToEndSuite) checkSessions(st *stream, events []event.Event) {
	sessionOf := map[string]string{} // agent name to its one session ID
	right := 0
	for _, ev := range events {
		want := agents[st.owner[ev.Proc.PID]]
		if ev.Session == nil || ev.Session.Agent.Name != want {
			continue
		}
		if id := sessionOf[want]; id == "" || id == ev.Session.ID {
			sessionOf[want] = ev.Session.ID
			right++
		}
	}
	share := float64(right) / float64(len(events))
	s.T().Logf("%d of %d events are in the session of their own agent (%.1f%%), in %d sessions", right, len(events), 100*share, len(sessionOf))
	s.Equal(len(events), right, "every event of the trees is stored under the session of its own agent")
	s.Len(sessionOf, len(agents))
}

// start writes the stream and a wrapper that runs the fake eslogger over it, then starts
// dashcamd with that wrapper as its eslogger, following agentNames, with the extra flags. A nil
// stream sends no event.
func (s *EndToEndSuite) start(st *stream, agentNames []string, extra ...string) *run {
	dir := s.T().TempDir()
	r := &run{data: filepath.Join(dir, "data"), home: filepath.Join(dir, "home"), log: filepath.Join(dir, "dashcamd.log")}
	s.Require().NoError(os.MkdirAll(r.home, 0o750))
	lines, list, fake := filepath.Join(dir, "stream.ndjson"), abs(s, fixtureDir+"/list-events.txt"), abs(s, fakePath)
	if st == nil {
		st = &stream{}
	}
	s.Require().NoError(st.write(lines))
	r.sent = len(st.tree) + len(st.outside)
	if st.later != nil {
		// The fake eslogger prints each file it is given in turn, so it waits at the FIFO.
		r.later = filepath.Join(dir, "later.fifo")
		s.Require().NoError(syscall.Mkfifo(r.later, 0o600))
		lines += " " + r.later
	}
	wrapper := filepath.Join(dir, "eslogger")
	script := fmt.Sprintf("#!/bin/sh\nexport FAKE_LIST=%q FAKE_LINES=%q\nexec /bin/sh %q \"$@\"\n", list, lines, fake)
	s.Require().NoError(os.WriteFile(wrapper, []byte(script), 0o700)) //nolint:gosec // the wrapper must be executable

	args := append([]string{"--data-dir", r.data, "--socket=", "--eslogger", wrapper, "--agents", strings.Join(agentNames, ",")}, extra...)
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

// sendLater has the fake eslogger print st's later lines, numbered on from the others.
func (s *EndToEndSuite) sendLater(r *run, st *stream) {
	data, err := numbered(st.later, r.sent+1)
	s.Require().NoError(err)
	// Opened without waiting, so a fake eslogger that is not reading fails the test rather than
	// hanging it.
	f, err := os.OpenFile(r.later, os.O_WRONLY|syscall.O_NONBLOCK, 0)
	s.Require().NoError(err, "the fake eslogger is not reading; dashcamd: %s", r.logs())
	defer func() { s.Require().NoError(f.Close()) }()
	// macOS cannot poll a FIFO, so Go gives it no deadline: the write blocks, in a goroutine the
	// test stops waiting for after 30 s.
	s.Require().NoError(syscall.SetNonblock(int(f.Fd()), false))
	done := make(chan error, 1)
	go func() {
		_, err := f.Write(data)
		done <- err
	}()
	select {
	case err := <-done:
		s.Require().NoError(err, "dashcamd: %s", r.logs())
	case <-time.After(30 * time.Second):
		s.FailNow("the fake eslogger stopped reading; dashcamd: " + r.logs())
	}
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

// query returns every stored event that matches filters, such as --model and a glob.
func (s *EndToEndSuite) query(r *run, filters ...string) []event.Event {
	events, err := s.tryQuery(r, filters...)
	s.Require().NoError(err, "dashcamd: %s", r.logs())
	return events
}

// tryQuery is query returning an error rather than failing the test, so a waitFor condition can
// call it.
func (s *EndToEndSuite) tryQuery(r *run, filters ...string) ([]event.Event, error) {
	// INFO is the lowest level, so every stored event is returned.
	out, err := s.tryCLI(r, append(strings.Fields("query --all --output ndjson --since 400d --min-level INFO"), filters...)...)
	if err != nil {
		return nil, err
	}
	var events []event.Event
	for line := range strings.Lines(out) {
		var ev event.Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("decoding event %d of dashcam query %v: %w", len(events)+1, filters, err)
		}
		events = append(events, ev)
	}
	return events, nil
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

// expected decodes lines as dashcamd does, and returns the kind of each line it stores, and the
// eslogger event types of the lines it decodes. An open of a folder is decoded but not stored, so
// it has a type and no kind.
func expected(s *EndToEndSuite, lines [][]byte) ([]event.Kind, map[string]bool) {
	var kinds []event.Kind
	types := map[string]bool{}
	for _, line := range lines {
		rec, decoded, err := eslogger.Decode(line)
		s.Require().NoError(err)
		if !decoded {
			continue
		}
		if !folderOpen(&rec) {
			kinds = append(kinds, rec.Event.Kind)
		}
		m, err := parse(line)
		s.Require().NoError(err)
		for name := range m["event"].(map[string]any) { //nolint:forcetypeassert // Decode accepted the line
			types[name] = true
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

// folderOpen is true for the open of a folder, which dashcamd decodes but does not store.
func folderOpen(rec *collect.Record) bool {
	return rec.Directory && rec.Event.Kind == event.KindFileRead
}
