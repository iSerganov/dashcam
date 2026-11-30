// Package proctree follows the process trees of AI coding agents, so that dashcamd stores only the
// events that come from them.
package proctree

import (
	"path/filepath"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

// Proc is one running process, as listed when the tree is seeded.
type Proc struct {
	PID  int
	PPID int
	// Name is the process's command name, which macOS cuts at 16 characters.
	Name string
	// Args holds at most the first two arguments, empty when the kernel would not show them.
	Args  []string
	Start time.Time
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
	members map[int]time.Time
	kept    int64
	dropped int64
}

// New returns an empty tree that treats a process as an agent when its executable, script or
// first argument has one of the agents' base names.
func New(agents []string) *Tree {
	t := &Tree{agents: make(map[string]bool, len(agents)), members: map[int]time.Time{}}
	for _, name := range agents {
		t.agents[name] = true
	}
	return t
}

// Seed tracks the running agents and every running descendant of them or of a process already
// tracked, and forgets the tracked processes that are no longer running. A running process is an
// agent when its name, its first argument or an absolute second argument has an agent's base name;
// the second argument is the script of an interpreter, as in "node /opt/homebrew/bin/codex".
// A tracked PID now held by
// a process that started after it was tracked is a reused PID, and is forgotten too.
//
// Seed forgets any process that Keep tracks after running was listed, so list running on the
// goroutine that calls Keep, right before Seed.
func (t *Tree) Seed(running []Proc) {
	children := map[int][]int{}
	start := make(map[int]time.Time, len(running))
	var queue []int
	for i := range running {
		p := &running[i]
		children[p.PPID] = append(children[p.PPID], p.PID)
		start[p.PID] = p.Start
		if t.stillTracked(p) || t.seedsAgent(p) {
			queue = append(queue, p.PID)
		}
	}
	t.members = make(map[int]time.Time, len(queue))
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if !t.tracks(pid) {
			t.members[pid] = start[pid]
			queue = append(queue, children[pid]...)
		}
	}
}

// Keep applies the change rec makes to the tree, and reports whether rec comes from a tracked
// process. The exec that starts an agent, the fork of a tracked parent and the exit of a tracked
// process are all kept. So is an exec whose parent is tracked, since posix_spawn reports an exec
// with no fork before it.
func (t *Tree) Keep(rec *eslogger.Record) bool {
	p := &rec.Event.Proc
	keep := t.tracks(p.PID)
	switch kind := rec.Event.Kind; {
	case kind == event.KindProcExec && (t.tracks(p.PPID) || t.startsAgent(rec)):
		if !keep {
			t.members[p.PID] = rec.Event.Time
		}
		keep = true
	case kind == event.KindProcFork:
		keep = t.tracks(p.PPID)
		if keep {
			t.members[p.PID] = rec.Event.Time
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

func (t *Tree) tracks(pid int) bool {
	_, ok := t.members[pid]
	return ok
}

func (t *Tree) stillTracked(p *Proc) bool {
	since, ok := t.members[p.PID]
	return ok && !p.Start.After(since)
}

func (t *Tree) startsAgent(exec *eslogger.Record) bool {
	p := &exec.Event.Proc
	return t.isAgent(p.Exe, exec.Script, arg(p.Args, 0))
}

func (t *Tree) seedsAgent(p *Proc) bool {
	script := arg(p.Args, 1)
	if !filepath.IsAbs(script) {
		script = ""
	}
	return t.isAgent(p.Name, arg(p.Args, 0), script)
}

func (t *Tree) isAgent(paths ...string) bool {
	for _, path := range paths {
		if path != "" && t.agents[filepath.Base(path)] {
			return true
		}
	}
	return false
}

func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}
