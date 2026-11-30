// Package proctree follows the process trees of AI coding agents, so that dashcamd stores only the
// events that come from them.
package proctree

import (
	"path/filepath"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

// Proc is one running process, as listed when the tree is seeded.
type Proc struct {
	PID  int
	PPID int
	// Name is the process's command name, which macOS cuts at 16 characters.
	Name string
}

// Counts reports the events the tree kept and dropped, and the processes it tracks now.
type Counts struct {
	Kept    int64
	Dropped int64
	Tracked int
}

// Tree tracks the processes that are agents or descend from one. It is not safe for concurrent
// use.
type Tree struct {
	agents  map[string]bool
	members map[int]bool
	kept    int64
	dropped int64
}

// New returns an empty tree that treats a process as an agent when its executable, script or
// first argument has one of the agents' base names.
func New(agents []string) *Tree {
	t := &Tree{agents: make(map[string]bool, len(agents)), members: map[int]bool{}}
	for _, name := range agents {
		t.agents[name] = true
	}
	return t
}

// Seed tracks the running agents and every running descendant of them or of a process already
// tracked, and forgets the tracked processes that are no longer running.
func (t *Tree) Seed(running []Proc) {
	children := map[int][]int{}
	var queue []int
	for _, p := range running {
		children[p.PPID] = append(children[p.PPID], p.PID)
		if t.members[p.PID] || t.isAgent(p.Name) {
			queue = append(queue, p.PID)
		}
	}
	t.members = make(map[int]bool, len(queue))
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if !t.members[pid] {
			t.members[pid] = true
			queue = append(queue, children[pid]...)
		}
	}
}

// Keep applies the change rec makes to the tree, and reports whether rec comes from a tracked
// process. The exec that starts an agent, the fork of a tracked parent and the exit of a tracked
// process are all kept.
func (t *Tree) Keep(rec *eslogger.Record) bool {
	p := &rec.Event.Proc
	keep := t.members[p.PID]
	switch kind := rec.Event.Kind; {
	case kind == event.KindProcExec && t.startsAgent(rec):
		t.members[p.PID] = true
		keep = true
	case kind == event.KindProcFork:
		keep = t.members[p.PPID]
		if keep {
			t.members[p.PID] = true
		} else {
			delete(t.members, p.PID)
		}
	case kind == event.KindProcExit:
		delete(t.members, p.PID)
	}
	if keep {
		t.kept++
	} else {
		t.dropped++
	}
	return keep
}

// Counts returns the tree's counts so far.
func (t *Tree) Counts() Counts {
	return Counts{Kept: t.kept, Dropped: t.dropped, Tracked: len(t.members)}
}

func (t *Tree) startsAgent(exec *eslogger.Record) bool {
	p := &exec.Event.Proc
	return t.isAgent(p.Exe) || t.isAgent(exec.Script) || len(p.Args) > 0 && t.isAgent(p.Args[0])
}

func (t *Tree) isAgent(path string) bool {
	return path != "" && t.agents[filepath.Base(path)]
}
