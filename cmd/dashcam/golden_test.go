package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/service"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// The clock, zone and home every command test runs with. The zone is not UTC, so the goldens show
// that times are converted.
var (
	testNow  = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	testZone = time.FixedZone("UTC-8", -8*60*60)
)

const (
	testHome    = "/Users/dev"
	testVersion = "v0.1.0"
)

// Arguments and case names that several command tests share.
const (
	argJSON      = "--output json"
	argAll       = "--all"
	argSortLevel = "--sort level"
	argOrderAsc  = "--order asc"
	caseNoStore  = "a store that does not exist yet"
)

// cliSuite runs dashcam commands against a store it builds from a fixture in testdata.
type cliSuite struct {
	suite.Suite

	dir string
	// install is what doctor finds when it looks at the install.
	install service.Inspection
}

func (s *cliSuite) SetupTest()    { s.dir, s.install = s.T().TempDir(), service.Inspection{} }
func (s *cliSuite) SetupSubTest() { s.SetupTest() }

// writeStore writes the session summaries in testdata/sessions.ndjson, then the events in
// testdata/events.ndjson, through the store's writer, so the chain and the index are the real ones.
func (s *cliSuite) writeStore() {
	w, err := store.OpenWriter(s.T().Context(), s.dir, func() time.Time { return testNow })
	s.Require().NoError(err)
	appendLines[event.SessionRecord](s, w, "sessions.ndjson")
	appendLines[event.Event](s, w, "events.ndjson")
	s.Require().NoError(w.Close())
}

// appendAt appends recs with the store's clock at at. Records appended at an earlier hour than
// the fixture's sit in an older segment, which retention can remove.
func (s *cliSuite) appendAt(at time.Time, recs ...chain.Record) {
	w, err := store.OpenWriter(s.T().Context(), s.dir, func() time.Time { return at })
	s.Require().NoError(err)
	s.Require().NoError(w.Append(s.T().Context(), recs...))
	s.Require().NoError(w.Close())
}

// retain runs retention as of now, and requires it to remove something.
func (s *cliSuite) retain(now time.Time, r store.Retention) {
	w, err := store.OpenWriter(s.T().Context(), s.dir, func() time.Time { return now })
	s.Require().NoError(err)
	removed, err := w.Retain(s.T().Context(), now, r)
	s.Require().NoError(err)
	s.Require().NotEmpty(removed)
	s.Require().NoError(w.Close())
}

// fillerID is the ID of fillerEvent, which tests put in an old segment for retention to remove.
const fillerID = "01M80000000000000000F1LLER"

func fillerEvent(at time.Time) *event.Event {
	return &event.Event{
		RecordType: event.RecordTypeEvent, ID: fillerID, Time: at, Host: "dev-mbp", Source: "darwin.eslogger",
		Kind: event.KindProcExec, Proc: event.Proc{PID: 1, Exe: "/usr/bin/true"}, Score: 25, Level: event.LevelLow,
	}
}

func appendLines[T any, P interface {
	*T
	chain.Record
}](s *cliSuite, w *store.Writer, file string) {
	data, err := fs.ReadFile(os.DirFS("testdata"), file)
	s.Require().NoError(err)
	for line := range bytes.Lines(data) {
		var rec P = new(T)
		s.Require().NoError(json.Unmarshal(line, rec))
		s.Require().NoError(w.Append(s.T().Context(), rec))
	}
}

func (s *cliSuite) run(color bool, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	err = s.root(&out, &errOut, color, args...).ExecuteContext(s.T().Context())
	return out.String(), errOut.String(), err
}

// root returns the dashcam command, with args, on the suite's store and the test env.
func (s *cliSuite) root(out, errOut io.Writer, color bool, args ...string) *cobra.Command {
	root := newRootCmd(env{
		stdout: out, stderr: errOut, now: func() time.Time { return testNow }, loc: testZone, home: testHome,
		color: color, batch: 3, retention: store.DefaultRetention, poll: 5 * time.Millisecond,
		version: testVersion, serviceDir: s.dir, inspect: func(context.Context) service.Inspection { return s.install },
	})
	root.SetArgs(append([]string{"--data-dir", s.dir}, args...))
	return root
}

// fixtureIDs returns the IDs of the events on the given lines of testdata/events.ndjson,
// counted from 1.
func (s *cliSuite) fixtureIDs(lines []int) []string {
	data, err := os.ReadFile(filepath.Join("testdata", "events.ndjson"))
	s.Require().NoError(err)
	var all []string
	for line := range bytes.Lines(data) {
		var ev event.Event
		s.Require().NoError(json.Unmarshal(line, &ev))
		all = append(all, ev.ID)
	}
	ids := make([]string, 0, len(lines))
	for _, n := range lines {
		ids = append(ids, all[n-1])
	}
	return ids
}

// ndjsonIDs returns the ID of each event in out, one NDJSON line each.
func (s *cliSuite) ndjsonIDs(out string) []string {
	ids := []string{}
	for line := range strings.Lines(out) {
		var ev event.Event
		s.Require().NoError(json.Unmarshal([]byte(line), &ev))
		ids = append(ids, ev.ID)
	}
	return ids
}

// golden compares got with testdata/golden/<name>.txt, or rewrites that file with -update.
func (s *cliSuite) golden(name, got string) {
	const dir = "testdata/golden"
	file := name + ".txt"
	if *update {
		path := filepath.Join(dir, file)
		s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o750))
		s.Require().NoError(os.WriteFile(path, []byte(got), 0o600))
		return
	}
	want, err := fs.ReadFile(os.DirFS(dir), file)
	s.Require().NoError(err)
	s.Equal(string(want), got)
}
