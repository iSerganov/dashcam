package main

import (
	"bufio"
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
)

// wantedEvents are the eslogger events the roadmap subscribes to (doc/phase-0.md, D7).
var wantedEvents = []string{
	"exec", "fork", "exit",
	"open", "close", "create", "write", "unlink", "rename", "setmode", "setowner", "readdir",
	"sudo", "su", "setuid", "authorization_judgement", "tcc_modify",
	"btm_launch_item_add", "kextload", "get_task", "trace", "remote_thread_create", "screensharing_attach",
}

type process struct {
	AuditToken struct {
		PID int `json:"pid"`
	} `json:"audit_token"`
	PPID       int `json:"ppid"`
	Executable struct {
		Path string `json:"path"`
	} `json:"executable"`
}

type message struct {
	GlobalSeqNum uint64                     `json:"global_seq_num"`
	Process      process                    `json:"process"`
	Event        map[string]json.RawMessage `json:"event"`
}

// tree tracks which PIDs belong to an agent's process tree.
type tree struct {
	agents  map[string]bool
	members map[int]bool
}

func newTree(agentNames []string) *tree {
	t := &tree{agents: map[string]bool{}, members: map[int]bool{}}
	for _, name := range agentNames {
		t.agents[name] = true
	}
	return t
}

// seed adds running agents and their descendants from `ps -axo pid=,ppid=,comm=` output.
func (t *tree) seed(ps io.Reader) {
	children := map[int][]int{}
	var queue []int
	scanner := bufio.NewScanner(ps)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 {
			continue
		}
		pid, errPID := strconv.Atoi(fields[0])
		ppid, errPPID := strconv.Atoi(fields[1])
		if errPID != nil || errPPID != nil {
			continue
		}
		children[ppid] = append(children[ppid], pid)
		if t.isAgent(strings.Join(fields[2:], " ")) {
			queue = append(queue, pid)
		}
	}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if !t.members[pid] {
			t.members[pid] = true
			queue = append(queue, children[pid]...)
		}
	}
}

func (t *tree) isAgent(path string) bool {
	return t.agents[filepath.Base(path)]
}

func (t *tree) observe(eventType string, m *message) {
	pid := m.Process.AuditToken.PID
	switch eventType {
	case "fork":
		var fork struct {
			Child process `json:"child"`
		}
		if json.Unmarshal(m.Event["fork"], &fork) == nil && t.members[pid] {
			t.members[fork.Child.AuditToken.PID] = true
		}
	case "exec":
		var exec struct {
			Target process `json:"target"`
		}
		if json.Unmarshal(m.Event["exec"], &exec) == nil && t.isAgent(exec.Target.Executable.Path) {
			t.members[pid] = true
		}
	case "exit":
		delete(t.members, pid)
	}
}

type typeCount struct {
	total, agent int
}

// stats counts eslogger messages per event type, the share from agent trees, and gaps in
// global_seq_num, which mean eslogger dropped events.
type stats struct {
	tree         *tree
	byType       map[string]*typeCount
	total, agent int
	decodeErrors int
	dropped      uint64
	lastSeq      uint64
}

func newStats(t *tree) *stats {
	return &stats{tree: t, byType: map[string]*typeCount{}}
}

func (s *stats) add(line []byte) {
	var m message
	if err := json.Unmarshal(line, &m); err != nil || len(m.Event) != 1 {
		s.decodeErrors++
		return
	}
	var eventType string
	for name := range m.Event {
		eventType = name
	}
	if s.lastSeq != 0 && m.GlobalSeqNum > s.lastSeq+1 {
		s.dropped += m.GlobalSeqNum - s.lastSeq - 1
	}
	s.lastSeq = max(s.lastSeq, m.GlobalSeqNum)

	pid := m.Process.AuditToken.PID
	wasAgent := s.tree.members[pid]
	s.tree.observe(eventType, &m)
	c := s.byType[eventType]
	if c == nil {
		c = &typeCount{}
		s.byType[eventType] = c
	}
	c.total++
	s.total++
	if wasAgent || s.tree.members[pid] {
		c.agent++
		s.agent++
	}
}

// subscribable splits wanted events into those eslogger supports and those it does not.
func subscribable(wanted []string, listEventsOutput string) (supported, missing []string) {
	known := map[string]bool{}
	for name := range strings.FieldsSeq(listEventsOutput) {
		known[name] = true
	}
	for _, name := range wanted {
		if known[name] {
			supported = append(supported, name)
		} else {
			missing = append(missing, name)
		}
	}
	return supported, missing
}
