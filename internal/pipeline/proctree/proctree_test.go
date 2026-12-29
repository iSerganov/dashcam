package proctree

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

type TreeSuite struct {
	suite.Suite
}

func TestTreeSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(TreeSuite))
}

const (
	claude = "claude"
	vim    = "vim"
	node   = "node"
	zsh    = "zsh"
	bash   = "bash"
	git    = "git"
	codex  = "codex"

	shell, agent, child, grandchild, other = 100, 200, 201, 202, 300
)

type step struct {
	rec  collect.Record
	keep bool
}

func (s *TreeSuite) TestKeepsOnlyEventsFromAgentTrees() {
	cases := []struct {
		name  string
		steps []step
	}{
		{"an agent's exec, its fork, the child's events and its exit are kept", []step{
			{exec(agent, shell, "/Users/dev/.local/bin/claude", ""), true},
			{fork(child, agent), true},
			{exec(child, agent, "/bin/zsh", ""), true},
			{write(child), true},
			{exit(child), true},
			{write(child), false},
		}},
		{"an unrelated process's events are dropped", []step{
			{exec(other, shell, "/usr/bin/make", ""), false},
			{fork(other+1, other), false},
			{write(other + 1), false},
			{exit(other), false},
		}},
		{"an agent run as a script is found by its script", []step{
			{exec(agent, shell, "/opt/homebrew/bin/node", "/opt/homebrew/lib/node_modules/codex/bin/codex"), true},
			{write(agent), true},
		}},
		{"an agent run by a versioned binary is found by its first argument", []step{
			{exec(agent, shell, "/Users/dev/.local/share/claude/versions/2.1.0", "", claude, "--resume"), true},
			{write(agent), true},
		}},
		{"a child posix_spawn started with no fork is kept", []step{
			{exec(agent, shell, "/usr/local/bin/claude", ""), true},
			{exec(child, agent, "/bin/zsh", ""), true},
			{write(child), true},
		}},
		{"a grandchild is kept", []step{
			{exec(agent, shell, "/usr/local/bin/gemini", ""), true},
			{fork(child, agent), true},
			{fork(grandchild, child), true},
			{write(grandchild), true},
		}},
		{"a child that outlives its agent is still kept", []step{
			{exec(agent, shell, "/usr/local/bin/claude", ""), true},
			{fork(child, agent), true},
			{exit(agent), true},
			{write(child), true},
		}},
		{"a PID reused after exit is dropped", []step{
			{exec(agent, shell, "/usr/local/bin/claude", ""), true},
			{fork(child, agent), true},
			{exit(child), true},
			{fork(child, other), false},
			{write(child), false},
		}},
		{"a reused PID is dropped even when its exit was lost", []step{
			{exec(agent, shell, "/usr/local/bin/claude", ""), true},
			{fork(child, agent), true},
			{fork(child, other), false},
			{write(child), false},
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() { s.feed(New([]string{claude, codex, "gemini"}), c.steps) })
	}
}

func (s *TreeSuite) TestSeedTracksRunningAgentTrees() {
	startedLater := time.Unix(1_800_000_000, 0)
	cases := []struct {
		name    string
		before  []step
		running []Proc
		after   []step
	}{
		{"a running agent and its running descendants are kept", nil, []Proc{
			{PID: shell, PPID: 1, Name: zsh},
			{PID: agent, PPID: shell, Name: claude},
			{PID: child, PPID: agent, Name: bash},
			{PID: grandchild, PPID: child, Name: git},
			{PID: other, PPID: shell, Name: vim},
		}, []step{
			{write(agent), true},
			{write(child), true},
			{write(grandchild), true},
			{write(shell), false},
			{write(other), false},
		}},
		{"an agent run by a versioned binary is found by its first argument", nil, []Proc{
			{PID: agent, PPID: shell, Name: "2.1.0", Args: []string{claude, "--resume"}},
		}, []step{{write(agent), true}}},
		{"an agent run as a script is found by its absolute second argument", nil, []Proc{
			{PID: agent, PPID: shell, Name: node, Args: []string{node, "/opt/homebrew/bin/codex"}},
		}, []step{{write(agent), true}}},
		{"a relative second argument named like an agent is not an agent", nil, []Proc{
			{PID: other, PPID: shell, Name: vim, Args: []string{vim, claude}},
		}, []step{{write(other), false}}},
		{"seeding again forgets what stopped and keeps orphans", []step{
			{exec(agent, shell, "/usr/local/bin/claude", ""), true},
			{fork(child, agent), true},
		}, []Proc{
			{PID: child, PPID: 1, Name: node},
			{PID: grandchild, PPID: child, Name: "npm"},
		}, []step{
			{write(agent), false},
			{write(child), true},
			{write(grandchild), true},
		}},
		{"seeding again forgets a PID reused after a lost exit", []step{
			{exec(agent, shell, "/usr/local/bin/claude", ""), true},
			{fork(child, agent), true},
		}, []Proc{
			{PID: child, PPID: other, Name: vim, Start: startedLater},
			{PID: grandchild, PPID: child, Name: git, Start: startedLater},
		}, []step{
			{write(child), false},
			{write(grandchild), false},
		}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tree := New([]string{claude, "codex"})
			s.feed(tree, c.before)
			tree.Seed(c.running)
			s.feed(tree, c.after)
		})
	}
}

func (s *TreeSuite) TestCountsKeptDroppedAndTracked() {
	tree := New([]string{claude})
	for _, rec := range []collect.Record{
		exec(200, 1, "/usr/local/bin/claude", ""),
		fork(201, 200),
		fork(301, 300),
		write(301),
		exit(201),
	} {
		tree.Keep(&rec)
	}
	s.Equal(Counts{Kept: 3, Dropped: 2, Tracked: 1}, tree.Counts())
}

func (s *TreeSuite) feed(tree *Tree, steps []step) {
	for i, st := range steps {
		_, keep := tree.Keep(&st.rec)
		s.Equal(st.keep, keep, "step %d: %s of pid %d", i, st.rec.Event.Kind, st.rec.Event.Proc.PID)
	}
}

func exec(pid, ppid int, exe, script string, args ...string) collect.Record {
	rec := record(event.KindProcExec, event.Proc{PID: pid, PPID: ppid, Exe: exe, Args: args})
	rec.Script = script
	return rec
}

func fork(child, parent int) collect.Record {
	return record(event.KindProcFork, event.Proc{PID: child, PPID: parent})
}

func exit(pid int) collect.Record {
	return record(event.KindProcExit, event.Proc{PID: pid})
}

func write(pid int) collect.Record {
	rec := record(event.KindFileWrite, event.Proc{PID: pid})
	rec.Event.File = &event.File{Path: "/Users/dev/work/main.go"}
	return rec
}

func record(kind event.Kind, p event.Proc) collect.Record {
	return collect.Record{Event: event.Event{Kind: kind, Source: eslogger.Source, Proc: p}}
}
