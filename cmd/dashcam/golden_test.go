package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// The clock, zone and home every command test runs with. The zone is not UTC, so the goldens show
// that times are converted.
var (
	testNow  = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	testZone = time.FixedZone("UTC-8", -8*60*60)
)

const testHome = "/Users/dev"

// cliSuite runs dashcam commands against a store it builds from a fixture in testdata.
type cliSuite struct {
	suite.Suite

	dir string
}

func (s *cliSuite) SetupTest()    { s.dir = s.T().TempDir() }
func (s *cliSuite) SetupSubTest() { s.dir = s.T().TempDir() }

// writeSessions writes the session summaries in testdata/sessions.ndjson through the store's
// writer, so the chain and the index are the real ones.
func (s *cliSuite) writeSessions() {
	data, err := os.ReadFile(filepath.Join("testdata", "sessions.ndjson"))
	s.Require().NoError(err)
	w, err := store.OpenWriter(s.T().Context(), s.dir, func() time.Time { return testNow })
	s.Require().NoError(err)
	for line := range bytes.Lines(data) {
		rec := &event.SessionRecord{}
		s.Require().NoError(json.Unmarshal(line, rec))
		s.Require().NoError(w.Append(s.T().Context(), rec))
	}
	s.Require().NoError(w.Close())
}

func (s *cliSuite) run(color bool, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	root := newRootCmd(env{
		stdout: &out, stderr: &errOut,
		now: func() time.Time { return testNow }, loc: testZone, home: testHome, color: color,
	})
	root.SetArgs(append(args, "--data-dir", s.dir))
	err = root.ExecuteContext(s.T().Context())
	return out.String(), errOut.String(), err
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
