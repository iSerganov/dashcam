//go:build integration && darwin

package itest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

// The generated trees: agent i has the PIDs from firstAgentPID + i*pidStride on, so no two trees
// share a PID, and no fixture line has a PID this high. startBase is the Unix time the start times
// of the generated processes count from.
const (
	startBase     = 1_800_000_000
	firstAgentPID = 90001
	pidStride     = 1000
)

// layout is the PIDs of one agent's tree: the agent, the child it forks, the grandchildren the
// child forks from child+1 on, and a child that outlives the agent.
type layout struct {
	index                  int
	agent, child, detached int
}

func layoutOf(i int) layout {
	base := firstAgentPID + i*pidStride
	return layout{index: i, agent: base, child: base + 1, detached: base + pidStride - 1}
}

// stream is what the fake eslogger prints: the fixture lines rewritten as the process trees of
// several agents, taking turns line by line, then the same lines unchanged, from processes in no
// agent tree, and a process that reuses the PID of one that exited.
type stream struct {
	tree, outside [][]byte
	// later are lines the test sends with sendLater, once dashcamd has acted on the others.
	later [][]byte
	// owner maps each PID of a tree to the index of the agent it belongs to.
	owner map[int]int
}

// newStream builds the stream from every fixture in dir, for one agent per name.
func newStream(dir string, agents []string) (*stream, error) {
	st := &stream{owner: map[int]int{}}
	trees := make([][][]byte, len(agents))
	for i, name := range agents {
		byType, err := readFixtures(dir)
		if err != nil {
			return nil, err
		}
		if len(byType["fork"]) < len(byType["exit"]) {
			return nil, fmt.Errorf("%d forks cannot give each of %d exits its own process", len(byType["fork"]), len(byType["exit"]))
		}
		l := layoutOf(i)
		if trees[i], err = agentStart(byType, name, l); err != nil {
			return nil, err
		}
		trees[i] = append(trees[i], st.childLines(byType, l)...)
		trees[i] = append(trees[i], st.detachedLines(byType, l)...)
	}
	st.tree = interleave(trees)
	raw, err := readFixtures(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		for _, m := range raw[name] {
			st.outside = append(st.outside, marshal(m))
		}
	}
	st.outside = append(st.outside, reusedPID(raw, layoutOf(0).child+1)...)
	return st, nil
}

// interleave takes one line from each tree in turn, so the agents run at once and each tree's own
// lines keep their order.
func interleave(trees [][][]byte) [][]byte {
	var out [][]byte
	for i := 0; ; i++ {
		more := false
		for _, t := range trees {
			if i < len(t) {
				out, more = append(out, t[i]), true
			}
		}
		if !more {
			return out
		}
	}
}

// childLines is every fixture line as the child's, a fork as one of a new grandchild, and each
// exit last, as the exit of one of those grandchildren.
func (st *stream) childLines(byType map[string][]map[string]any, l layout) [][]byte {
	st.owner[l.agent], st.owner[l.child], st.owner[l.detached] = l.index, l.index, l.index
	var lines [][]byte
	var forked []int
	for _, name := range slices.Sorted(maps.Keys(byType)) {
		if name == "exit" {
			continue
		}
		for _, m := range byType[name] {
			setProcess(m["process"], l.child, l.agent)
			switch name {
			case "exec":
				setProcess(payload(m, name)["target"], l.child, l.agent)
			case "fork":
				pid := l.child + 1 + len(forked)
				forked = append(forked, pid)
				st.owner[pid] = l.index
				setProcess(payload(m, name)["child"], pid, l.child)
			}
			lines = append(lines, marshal(m))
		}
	}
	for i, m := range byType["exit"] {
		setProcess(m["process"], forked[i], l.child)
		lines = append(lines, marshal(m))
	}
	return lines
}

// detachedLines is the agent forking one more child, exiting, and the child writing a file
// afterwards: a background job that outlives the agent, re-parented to launchd.
func (st *stream) detachedLines(byType map[string][]map[string]any, l layout) [][]byte {
	fork, exit, write := clone(byType["fork"][0]), clone(byType["exit"][0]), clone(byType["write"][0])
	setProcess(fork["process"], l.agent, 1)
	setProcess(payload(fork, "fork")["child"], l.detached, l.agent)
	setProcess(exit["process"], l.agent, 1)
	setProcess(write["process"], l.detached, 1)
	return [][]byte{marshal(fork), marshal(exit), marshal(write)}
}

// reusedPID is a fork that gives pid, whose process exited, to a new process outside every tree,
// and a write by that new process. The new process started later, so it is not the old one.
func reusedPID(byType map[string][]map[string]any, pid int) [][]byte {
	fork, write := clone(byType["fork"][0]), clone(byType["write"][0])
	setProcess(fork["process"], 1, 0)
	setProcessAt(payload(fork, "fork")["child"], pid, 1, startBase+int64(pid)+3600)
	setProcessAt(write["process"], pid, 1, startBase+int64(pid)+3600)
	return [][]byte{marshal(fork), marshal(write)}
}

// agentStart is an exec of the agent, then its fork of the child, made from the first exec and
// fork fixtures.
func agentStart(byType map[string][]map[string]any, agent string, l layout) ([][]byte, error) {
	if len(byType["exec"]) == 0 || len(byType["fork"]) == 0 || len(byType["write"]) == 0 {
		return nil, errors.New("the fixtures need an exec, a fork and a write")
	}
	exec, fork := clone(byType["exec"][0]), clone(byType["fork"][0])
	setProcess(exec["process"], l.agent, 1)
	target := payload(exec, "exec")["target"].(map[string]any) //nolint:forcetypeassert // the fixture decodes, so target is an object
	setProcess(target, l.agent, 1)
	target["executable"].(map[string]any)["path"] = "/Users/dev/bin/" + agent //nolint:forcetypeassert // as above
	payload(exec, "exec")["args"] = []any{agent}
	setProcess(fork["process"], l.agent, 1)
	setProcess(payload(fork, "fork")["child"], l.child, l.agent)
	return [][]byte{marshal(exec), marshal(fork)}, nil
}

// write saves the stream to path, numbering global_seq_num from 1 with no gap, so the fake
// eslogger shows no dropped events.
func (st *stream) write(path string) error {
	data, err := numbered(slices.Concat(st.tree, st.outside), 1)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// numbered joins lines into eslogger's output, numbering global_seq_num from first on.
func numbered(lines [][]byte, first int) ([]byte, error) {
	var buf bytes.Buffer
	for i, line := range lines {
		m, err := parse(line)
		if err != nil {
			return nil, err
		}
		m["global_seq_num"] = first + i
		buf.Write(marshal(m))
		buf.WriteByte('\n')
	}
	return buf.Bytes(), nil
}

func readFixtures(dir string) (map[string][]map[string]any, error) {
	files, err := filepath.Glob(filepath.Join(dir, "*.ndjson"))
	if err != nil {
		return nil, err
	}
	byType := map[string][]map[string]any{}
	for _, file := range files {
		data, err := os.ReadFile(file) //nolint:gosec // the fixture folder is the repository's own
		if err != nil {
			return nil, err
		}
		for line := range bytes.Lines(data) {
			m, err := parse(line)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", filepath.Base(file), err)
			}
			for name := range m["event"].(map[string]any) { //nolint:forcetypeassert // every fixture line has an event object
				byType[name] = append(byType[name], m)
			}
		}
	}
	return byType, nil
}

// parse decodes a line keeping numbers as they are written, so large ones such as mach_time
// survive the rewrite.
func parse(line []byte) (map[string]any, error) {
	d := json.NewDecoder(bytes.NewReader(line))
	d.UseNumber()
	var m map[string]any
	err := d.Decode(&m)
	return m, err
}

func clone(m map[string]any) map[string]any {
	c, err := parse(marshal(m))
	if err != nil {
		panic(err)
	}
	return c
}

func payload(m map[string]any, name string) map[string]any {
	return m["event"].(map[string]any)[name].(map[string]any) //nolint:forcetypeassert // the fixture decodes, so its payload is an object
}

// setProcess makes p the process pid. A PID keeps one start time, so every line of it carries the
// same one: a line with another would be a reused PID.
func setProcess(p any, pid, ppid int) {
	setProcessAt(p, pid, ppid, startBase+int64(pid))
}

// setProcessAt is setProcess with the start time given as Unix seconds.
func setProcessAt(p any, pid, ppid int, start int64) {
	proc := p.(map[string]any)                                                   //nolint:forcetypeassert // a process object, as above
	proc["audit_token"].(map[string]any)["pid"] = json.Number(strconv.Itoa(pid)) //nolint:forcetypeassert // as above
	proc["ppid"] = json.Number(strconv.Itoa(ppid))
	proc["start_time"] = time.Unix(start, 0).UTC().Format(time.RFC3339Nano)
}

func marshal(m map[string]any) []byte {
	data, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return data
}
