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

// The PIDs of the generated tree: the agent, the child it forks, and the grandchildren the child
// forks from treePIDs+1 on. No fixture line has a PID this high. startBase is the Unix time the
// start times of the generated processes count from.
const (
	startBase = 1_800_000_000
	agentPID  = 90001
	childPID  = 90002
	treePIDs  = 90002
)

// stream is what the fake eslogger prints: the fixture lines rewritten as one agent's process
// tree, then the same lines unchanged, from processes in no agent tree.
type stream struct {
	tree, outside [][]byte
	pids          map[int]bool
}

// newStream builds the stream from every fixture in dir, for an agent called agent.
func newStream(dir, agent string) (*stream, error) {
	byType, err := readFixtures(dir)
	if err != nil {
		return nil, err
	}
	if len(byType["fork"]) < len(byType["exit"]) {
		return nil, fmt.Errorf("%d forks cannot give each of %d exits its own process", len(byType["fork"]), len(byType["exit"]))
	}
	st := &stream{pids: map[int]bool{agentPID: true, childPID: true}}
	if st.tree, err = agentStart(byType, agent); err != nil {
		return nil, err
	}
	st.addChildLines(byType)
	raw, err := readFixtures(dir)
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(raw)) {
		for _, m := range raw[name] {
			st.outside = append(st.outside, marshal(m))
		}
	}
	return st, nil
}

// addChildLines adds every fixture line as the child's, a fork as one of a new grandchild, and
// each exit last, as the exit of one of those grandchildren.
func (st *stream) addChildLines(byType map[string][]map[string]any) {
	var forked []int
	for _, name := range slices.Sorted(maps.Keys(byType)) {
		if name == "exit" {
			continue
		}
		for _, m := range byType[name] {
			setProcess(m["process"], childPID, agentPID)
			switch name {
			case "exec":
				setProcess(payload(m, name)["target"], childPID, agentPID)
			case "fork":
				pid := treePIDs + 1 + len(forked)
				forked = append(forked, pid)
				st.pids[pid] = true
				setProcess(payload(m, name)["child"], pid, childPID)
			}
			st.tree = append(st.tree, marshal(m))
		}
	}
	for i, m := range byType["exit"] {
		setProcess(m["process"], forked[i], childPID)
		st.tree = append(st.tree, marshal(m))
	}
}

// agentStart is an exec of the agent, then its fork of the child, made from the first exec and
// fork fixtures.
func agentStart(byType map[string][]map[string]any, agent string) ([][]byte, error) {
	if len(byType["exec"]) == 0 || len(byType["fork"]) == 0 {
		return nil, errors.New("the fixtures need an exec and a fork")
	}
	exec, fork := clone(byType["exec"][0]), clone(byType["fork"][0])
	setProcess(exec["process"], agentPID, 1)
	target := payload(exec, "exec")["target"].(map[string]any) //nolint:forcetypeassert // the fixture decodes, so target is an object
	setProcess(target, agentPID, 1)
	target["executable"].(map[string]any)["path"] = "/Users/dev/bin/" + agent //nolint:forcetypeassert // as above
	payload(exec, "exec")["args"] = []any{agent}
	setProcess(fork["process"], agentPID, 1)
	setProcess(payload(fork, "fork")["child"], childPID, agentPID)
	return [][]byte{marshal(exec), marshal(fork)}, nil
}

// write saves the stream to path, numbering global_seq_num from 1 with no gap, so the fake
// eslogger shows no dropped events.
func (st *stream) write(path string) error {
	var buf bytes.Buffer
	for i, line := range slices.Concat(st.tree, st.outside) {
		m, err := parse(line)
		if err != nil {
			return err
		}
		m["global_seq_num"] = i + 1
		buf.Write(marshal(m))
		buf.WriteByte('\n')
	}
	return os.WriteFile(path, buf.Bytes(), 0o600)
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
	proc := p.(map[string]any)                                                   //nolint:forcetypeassert // a process object, as above
	proc["audit_token"].(map[string]any)["pid"] = json.Number(strconv.Itoa(pid)) //nolint:forcetypeassert // as above
	proc["ppid"] = json.Number(strconv.Itoa(ppid))
	proc["start_time"] = time.Unix(startBase+int64(pid), 0).UTC().Format(time.RFC3339Nano)
}

func marshal(m map[string]any) []byte {
	data, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return data
}
