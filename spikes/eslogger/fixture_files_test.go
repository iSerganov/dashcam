package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

// committedFixtures is the fixture folder recorded on macOS 26.5 (doc/phase-0-results.md, G6).
var committedFixtures = os.DirFS(filepath.Join("..", "..", "testdata", "eslogger", "26.5"))

// capturedEvents are the events the trigger script causes on macOS 26.5. The other roadmap
// events need actions no safe script can take; the results doc lists each one and why.
var capturedEvents = []string{
	"close", "create", eventExec, "exit", eventFork, eventOpen, "readdir",
	"rename", "setmode", "setowner", "setuid", "sudo", "unlink", eventWrite,
}

type FixtureFilesSuite struct {
	suite.Suite
}

func TestFixtureFilesSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FixtureFilesSuite))
}

func (s *FixtureFilesSuite) TestEveryCapturedEventHasAFixture() {
	files, err := fs.Glob(committedFixtures, "*.ndjson")
	s.Require().NoError(err)
	events := make([]string, 0, len(files))
	for _, f := range files {
		events = append(events, strings.TrimSuffix(f, ".ndjson"))
	}
	s.ElementsMatch(capturedEvents, events)
}

func (s *FixtureFilesSuite) TestEveryLineDecodesAsItsFilesEvent() {
	for _, want := range capturedEvents {
		s.Run(want, func() {
			raw, err := fs.ReadFile(committedFixtures, want+".ndjson")
			s.Require().NoError(err)
			lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
			s.Require().NotEmpty(lines)
			for i, line := range lines {
				_, got, ok := decode(line)
				s.Require().True(ok, "line %d does not decode", i+1)
				s.Equal(want, got, "line %d", i+1)
			}
		})
	}
}

func (s *FixtureFilesSuite) TestEsloggerOffersEveryRoadmapEvent() {
	list, err := fs.ReadFile(committedFixtures, "list-events.txt")
	s.Require().NoError(err)
	_, missing := subscribable(wantedEvents, string(list))
	s.Empty(missing)
}

// TestFixturesHoldNothingFromThisMachine checks the fixtures against the machine running the
// test, so a fixture recorded later on another Mac is checked by whoever records it.
func (s *FixtureFilesSuite) TestFixturesHoldNothingFromThisMachine() {
	for _, id := range machineIdentifiers(s.T()) {
		s.Require().NoError(fs.WalkDir(committedFixtures, ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := fs.ReadFile(committedFixtures, path)
			if err != nil {
				return err
			}
			s.NotContains(string(raw), id, "%s holds an identifier of this machine", path)
			return nil
		}))
	}
}

// machineIdentifiers returns this machine's username, home folder and hostnames, leaving out
// any that equal a sanitizer placeholder.
func machineIdentifiers(t *testing.T) []string {
	t.Helper()
	var ids []string
	if u, err := user.Current(); err == nil {
		ids = append(ids, u.Username, u.HomeDir)
	}
	if host, err := os.Hostname(); err == nil {
		short, _, _ := strings.Cut(host, ".")
		ids = append(ids, host, short)
	}
	placeholders := map[string]bool{"": true, fakeUser: true, fakeHost: true, "/Users/" + fakeUser: true}
	kept := ids[:0]
	for _, id := range ids {
		if !placeholders[id] {
			kept = append(kept, id)
		}
	}
	return kept
}
