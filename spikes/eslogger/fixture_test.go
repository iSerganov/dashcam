package main

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/suite"
)

type FixtureSuite struct {
	suite.Suite
}

func TestFixtureSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(FixtureSuite))
}

const spikePID = 100

func (s *FixtureSuite) TestKeepsOnlyEventsFromTheTriggerTree() {
	cases := []struct {
		name  string
		lines [][]byte
		want  map[string]int
	}{
		{"events of an unrelated process are dropped",
			[][]byte{openLine(1, 900)}, map[string]int{}},
		{"the spike's own events are dropped but its child is followed",
			[][]byte{forkLine(1, spikePID, 101), openLine(2, spikePID), openLine(3, 101)},
			map[string]int{eventOpen: 1}},
		{"grandchildren of the spike are kept",
			[][]byte{forkLine(1, spikePID, 101), forkLine(2, 101, 102), openLine(3, 102)},
			map[string]int{eventFork: 1, eventOpen: 1}},
		{"a child of the spike is followed by its parent PID without a fork event",
			[][]byte{spawnedLine(1, 101, "/usr/bin/sudo"), openLine(2, 101), forkLine(3, 101, 102), openLine(4, 102)},
			map[string]int{eventExec: 1, eventOpen: 2, eventFork: 1}},
		{"eslogger, also a child of the spike, is not followed",
			[][]byte{spawnedLine(1, 103, esloggerPath)},
			map[string]int{}},
		{"eslogger's own events are dropped even inside the tree",
			[][]byte{forkLine(1, spikePID, 101), line(2, 101, esloggerPath, eventOpen, `{}`)},
			map[string]int{}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			f := testFixtures(5)
			for _, l := range c.lines {
				f.add(l)
			}
			s.Require().NoError(f.err)
			got := map[string]int{}
			for eventType, kept := range f.byType {
				got[eventType] = len(kept)
			}
			s.Equal(c.want, got)
		})
	}
}

func (s *FixtureSuite) TestKeepsAtMostPerTypeEvents() {
	f := testFixtures(2)
	f.add(forkLine(1, spikePID, 101))
	for seq := 2; seq < 10; seq++ {
		f.add(openLine(seq, 101))
	}
	s.Len(f.byType[eventOpen], 2)
}

func (s *FixtureSuite) TestKeepsEachDestinationTypeOfCreateAndRename() {
	cases := []struct {
		name      string
		eventType string
	}{
		{"create onto a new name is kept after creates onto existing files", "create"},
		{"rename onto a new name is kept after renames onto existing files", "rename"},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			f := testFixtures(2)
			f.add(forkLine(1, spikePID, 101))
			for seq := 2; seq < 6; seq++ {
				f.add(line(seq, 101, "/bin/mv", c.eventType, `{"destination_type":0}`))
			}
			f.add(line(6, 101, "/bin/mv", c.eventType, `{"destination_type":1}`))
			s.Require().Len(f.byType[c.eventType], 3)
			s.Contains(string(f.byType[c.eventType][2]), `"destination_type":1`)
		})
	}
}

func (s *FixtureSuite) TestKeptEventsAreSanitized() {
	f := testFixtures(1)
	f.add(forkLine(1, spikePID, 101))
	f.add(line(2, 101, "/Users/jdoe/bin/tool", eventOpen, `{}`))
	s.Require().Len(f.byType[eventOpen], 1)
	s.Contains(string(f.byType[eventOpen][0]), `"/Users/dev/bin/tool"`)
	s.NotContains(string(f.byType[eventOpen][0]), "jdoe")
}

func (s *FixtureSuite) TestWriteSavesOneFilePerEventType() {
	f := testFixtures(2)
	f.add(forkLine(1, spikePID, 101))
	f.add(openLine(2, 101))
	f.add(openLine(3, 101))
	dir := filepath.Join(s.T().TempDir(), "26.5")

	s.Require().NoError(f.write(dir, []byte("exec\nopen\n"), os.Getuid(), os.Getgid()))

	entries, err := os.ReadDir(dir)
	s.Require().NoError(err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	s.ElementsMatch([]string{"open.ndjson", "list-events.txt"}, names, "the spike's own fork is not kept")

	open, err := fs.ReadFile(os.DirFS(dir), "open.ndjson")
	s.Require().NoError(err)
	s.Equal(2, bytes.Count(open, []byte("\n")))
}

func (s *FixtureSuite) TestVMModeKeepsTheVMEventsOfAnyProcessAndNothingElse() {
	f := testFixtures(2)
	f.vm = true
	f.add(line(1, 900, "/usr/libexec/tccd", "tcc_modify", `{}`))
	f.add(line(2, 901, "/usr/bin/su", "su", `{}`))
	f.add(openLine(3, 900))
	f.add(forkLine(4, spikePID, 101))
	s.Require().NoError(f.err)
	s.Len(f.byType["tcc_modify"], 1)
	s.Len(f.byType["su"], 1)
	s.Len(f.byType, 2)
}

func (s *FixtureSuite) TestVMModeRunsOnlyInAVirtualMachine() {
	cases := []struct {
		name         string
		hvVMMPresent string
		wantErr      bool
	}{
		{"a virtual machine", "1\n", false},
		{"a real Mac", "0\n", true},
		{"a macOS with no such sysctl", "", true},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			s.Equal(c.wantErr, inVM(c.hvVMMPresent) != nil)
		})
	}
}

// spawnedLine is an exec by a process whose parent is the spike.
func spawnedLine(seq, pid int, exe string) []byte {
	return fmt.Appendf(nil,
		`{"global_seq_num":%d,"process":{"audit_token":{"pid":%d},"ppid":%d,"executable":{"path":%q}},`+
			`"event":{"exec":{"target":{"executable":{"path":"/usr/bin/env"}}}}}`,
		seq, pid, spikePID, exe)
}

func testFixtures(perType int) *fixtures {
	return newFixtures(spikePID, perType, newSanitizer("jdoe", nil, "", 502, 21))
}
