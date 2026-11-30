package proctree

import (
	"testing"

	"github.com/stretchr/testify/suite"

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

const claude = "claude"

// step is one record fed to the tree and whether the tree must keep it.
type step struct {
	rec  eslogger.Record
	keep bool
}

func (s *TreeSuite) TestKeepsOnlyEventsFromAgentTrees() {
	const shell, agent, child, grandchild, other = 100, 200, 201, 202, 300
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
		s.Run(c.name, func() {
			s.feed(New([]string{claude, "codex", "gemini"}), c.steps)
		})
	}
}

func (s *TreeSuite) TestSeededAgentAndItsSeededDescendantsAreKept() {
	const shell, agent, child, grandchild, other = 100, 200, 201, 202, 300
	tree := New([]string{claude})
	tree.Seed([]Proc{
		{PID: shell, PPID: 1, Name: "zsh"},
		{PID: agent, PPID: shell, Name: claude},
		{PID: child, PPID: agent, Name: "bash"},
		{PID: grandchild, PPID: child, Name: "git"},
		{PID: other, PPID: shell, Name: "vim"},
	})
	s.feed(tree, []step{
		{write(agent), true},
		{write(child), true},
		{write(grandchild), true},
		{write(shell), false},
		{write(other), false},
	})
}

func (s *TreeSuite) TestSeedAgainForgetsWhatStoppedAndKeepsOrphans() {
	const agent, child, orphan = 200, 201, 202
	tree := New([]string{claude})
	tree.Seed([]Proc{{PID: agent, PPID: 1, Name: claude}, {PID: child, PPID: agent, Name: "zsh"}})
	s.True(tree.Keep(new(fork(orphan, agent))))

	tree.Seed([]Proc{{PID: orphan, PPID: 1, Name: "node"}, {PID: orphan + 1, PPID: orphan, Name: "npm"}})

	s.False(tree.Keep(new(write(agent))))
	s.False(tree.Keep(new(write(child))))
	s.True(tree.Keep(new(write(orphan))))
	s.True(tree.Keep(new(write(orphan + 1))))
}

func (s *TreeSuite) TestCountsKeptDroppedAndTracked() {
	tree := New([]string{claude})
	for _, rec := range []eslogger.Record{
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

// feed gives the tree each step's record in turn and checks whether it is kept.
func (s *TreeSuite) feed(tree *Tree, steps []step) {
	for i, st := range steps {
		s.Equal(st.keep, tree.Keep(&st.rec), "step %d: %s of pid %d", i, st.rec.Event.Kind, st.rec.Event.Proc.PID)
	}
}

func exec(pid, ppid int, exe, script string, args ...string) eslogger.Record {
	rec := record(event.KindProcExec, event.Proc{PID: pid, PPID: ppid, Exe: exe, Args: args})
	rec.Script = script
	return rec
}

func fork(child, parent int) eslogger.Record {
	return record(event.KindProcFork, event.Proc{PID: child, PPID: parent})
}

func exit(pid int) eslogger.Record {
	return record(event.KindProcExit, event.Proc{PID: pid})
}

func write(pid int) eslogger.Record {
	rec := record(event.KindFileWrite, event.Proc{PID: pid})
	rec.Event.File = &event.File{Path: "/Users/dev/work/main.go"}
	return rec
}

func record(kind event.Kind, p event.Proc) eslogger.Record {
	return eslogger.Record{Event: event.Event{Kind: kind, Source: eslogger.Source, Proc: p}}
}
