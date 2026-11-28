package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/suite"
)

const (
	eventOpen  = "open"
	eventExec  = "exec"
	eventFork  = "fork"
	eventWrite = "write"
)

type StatsSuite struct {
	suite.Suite
}

func TestStatsSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(StatsSuite))
}

func line(seq, pid int, exe, eventType, body string) []byte {
	return fmt.Appendf(nil,
		`{"global_seq_num":%d,"process":{"audit_token":{"pid":%d},"ppid":1,"executable":{"path":%q}},"event":{%q:%s}}`,
		seq, pid, exe, eventType, body)
}

func forkLine(seq, parent, child int) []byte {
	return line(seq, parent, "/bin/zsh", "fork", fmt.Sprintf(`{"child":{"audit_token":{"pid":%d}}}`, child))
}

func execLine(pid int, target string) []byte {
	return line(1, pid, "/bin/zsh", eventExec, fmt.Sprintf(`{"target":{"executable":{"path":%q}}}`, target))
}

func openLine(seq, pid int) []byte {
	return line(seq, pid, "/bin/cat", eventOpen, `{"file":{"path":"/etc/hosts"}}`)
}

func (s *StatsSuite) TestAgentAttribution() {
	cases := []struct {
		name      string
		lines     [][]byte
		wantAgent int
	}{
		{"open by an unrelated process is not attributed",
			[][]byte{openLine(1, 500)}, 0},
		{"exec of an agent binary makes that process an agent",
			[][]byte{execLine(600, "/Users/dev/.local/bin/claude"), openLine(2, 600)}, 2},
		{"a child forked by an agent is attributed",
			[][]byte{execLine(600, "/opt/homebrew/bin/codex"), forkLine(2, 600, 601), openLine(3, 601)}, 3},
		{"a grandchild is attributed through the whole tree",
			[][]byte{execLine(600, "/x/claude"), forkLine(2, 600, 601), forkLine(3, 601, 602), openLine(4, 602)}, 4},
		{"a PID that exited and was reused is no longer attributed",
			[][]byte{execLine(600, "/x/claude"), line(2, 600, "/x/claude", "exit", `{"stat":0}`), openLine(3, 600)}, 2},
		{"a binary only named like an agent's folder is not an agent",
			[][]byte{execLine(700, "/Users/dev/claude/bin/node"), openLine(2, 700)}, 0},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			st := newStats(newTree([]string{"claude", "codex"}))
			for _, l := range c.lines {
				st.add(l)
			}
			s.Equal(c.wantAgent, st.agent)
			s.Equal(len(c.lines), st.total)
		})
	}
}

func (s *StatsSuite) TestDropsAndBadLines() {
	cases := []struct {
		name        string
		lines       [][]byte
		wantDropped uint64
		wantErrors  int
	}{
		{"consecutive sequence numbers mean nothing was dropped",
			[][]byte{openLine(1, 5), openLine(2, 5), openLine(3, 5)}, 0, 0},
		{"a gap in sequence numbers counts the missing events",
			[][]byte{openLine(10, 5), openLine(14, 5)}, 3, 0},
		{"a line that is not JSON is counted as undecodable",
			[][]byte{[]byte("not json"), openLine(1, 5)}, 0, 1},
		{"a message without exactly one event is counted as undecodable",
			[][]byte{[]byte(`{"global_seq_num":1,"event":{}}`)}, 0, 1},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			st := newStats(newTree(nil))
			for _, l := range c.lines {
				st.add(l)
			}
			s.Equal(c.wantDropped, st.dropped)
			s.Equal(c.wantErrors, st.decodeErrors)
		})
	}
}

func (s *StatsSuite) TestSeedFromPs() {
	ps := strings.Join([]string{
		"    1     0 /sbin/launchd",
		"  600     1 /Users/dev/.local/bin/claude",
		"  601   600 /bin/zsh",
		"  602   601 /opt/homebrew/bin/node",
		"  700     1 /Applications/Visual Studio Code.app/Contents/MacOS/Code Helper",
		"  garbage line",
	}, "\n")
	t := newTree([]string{"claude"})
	t.seed(strings.NewReader(ps))
	s.Equal(map[int]bool{600: true, 601: true, 602: true}, t.members)
}

func (s *StatsSuite) TestSubscribable() {
	supported, missing := subscribable([]string{eventExec, eventWrite, eventOpen}, "access close exec\nopen readdir\n")
	s.Equal([]string{eventExec, eventOpen}, supported)
	s.Equal([]string{eventWrite}, missing)
}
