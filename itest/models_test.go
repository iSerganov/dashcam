//go:build integration && darwin

package itest

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/iSerganov/dashcam/internal/event"
)

const (
	opus   = "claude-opus-5-5"
	sonnet = "claude-sonnet-5-5"
	haiku  = "claude-haiku-5-5"
	gpt    = "gpt-5.2"
	grok   = "grok-4.7"
)

// modelAgent is one agent of the model check: its command name and line, the session files it
// writes, the model its later events carry and the models its session lists. The agent at index i
// of the check has the PIDs of layoutOf(i).
type modelAgent struct {
	name        string
	args        []string
	files       map[string]string
	wantCurrent *event.Model
	wantList    []event.Model
}

// TestEachAgentsSessionGetsItsModel runs the roadmap's check of M9: Claude Code and Codex CLI
// sessions get their models from the session files they write, Cursor and Grok CLI sessions from
// --model on their command lines. The agents carry their real command names, which agentid needs
// to know them, so dashcamd also seeds a session for any real agent running on the machine that
// runs the test; only the generated ones are checked. Hosts need root to be named, so the API
// host is left to the unit tests.
func (s *EndToEndSuite) TestEachAgentsSessionGetsItsModel() {
	agents := modelAgents(s.realTempDir())
	names := make([]string, len(agents))
	for i, a := range agents {
		names[i] = a.name
	}
	st := s.modelStream(agents)
	r := s.start(st, names, "--no-network")

	// Every model the files name: opus and sonnet, haiku, and Codex's gpt.
	s.waitFor(func() bool {
		rec, err := s.tryStatus(r)
		return err == nil && rec.Dashcamd != nil && rec.Dashcamd.Models != nil && rec.Dashcamd.Models.Detected == 4
	}, func() string { return "dashcamd reading the four models of the session files; dashcamd: " + r.logs() })
	s.sendLater(r, st)
	s.waitFor(func() bool { return s.childExecs(r, len(agents)) == len(agents) },
		func() string { return "the later events stored; dashcamd: " + r.logs() })
	s.Require().NoError(r.cmd.Process.Signal(syscall.SIGTERM))
	s.Require().NoError(r.cmd.Wait(), r.logs())

	events := s.query(r)
	s.checkModels(r, events, agents)
	claude := s.execOf(events, childOf(agents, "claude"))
	s.Contains(s.cli(r, "explain", claude.ID), sonnet+" (anthropic, session file)")
	cursor := s.execOf(events, childOf(agents, "cursor-agent"))
	s.Contains(s.cli(r, "explain", cursor.ID), gpt+" (openai, command line)")
	byModel := s.query(r, "--model", "claude-*")
	s.NotEmpty(byModel)
	for _, ev := range byModel {
		s.Equal(claude.Session.ID, ev.Session.ID, "query --model finds only the Claude Code session's events")
	}
	rec := s.status(r)
	s.Require().NotNil(rec.Dashcamd.Models)
	s.Equal(3, rec.Dashcamd.Models.Files)
	s.Empty(rec.Dashcamd.Models.Skipped)
	s.cli(r, "verify")
}

// checkModels wants each agent's exec to carry the model known then, its child's later exec the
// model its session ends with, and its session to list every model it used.
func (s *EndToEndSuite) checkModels(r *run, events []event.Event, agents []modelAgent) {
	models := s.sessionModels(r)
	for i, a := range agents {
		l := layoutOf(i)
		s.Run(a.name, func() {
			start := s.execOf(events, l.agent)
			later := s.execOf(events, l.child)
			s.Require().NotNil(start.Session)
			s.Require().NotNil(later.Session)
			s.Equal(a.wantCurrent, later.Session.Model, "the event after the model is known carries it")
			if a.files != nil {
				s.Nil(start.Session.Model, "the event before the session file is read carries none")
			} else {
				s.Equal(a.wantCurrent, start.Session.Model, "the agent's exec carries the model of its flag")
			}
			s.Equal(a.wantList, models[later.Session.ID])
		})
	}
}

// modelAgents are the agents of the model check, writing their session files under home.
func modelAgents(home string) []modelAgent {
	claudeFile := filepath.Join(home, ".claude/projects/-Users-dev-work/6f1e2d3c.jsonl")
	fromFile := func(provider, name string) event.Model {
		return event.Model{Provider: provider, Name: name, Source: event.SourceSessionFile}
	}
	fromFlag := func(provider, name string) event.Model {
		return event.Model{Provider: provider, Name: name, Source: event.SourceCLIFlag}
	}
	return []modelAgent{
		{
			name: "claude",
			args: []string{"claude"},
			files: map[string]string{
				claudeFile: assistant(opus) + assistant(sonnet),
				strings.TrimSuffix(claudeFile, ".jsonl") + "/subagents/agent-a1.jsonl": assistant(haiku),
			},
			wantCurrent: new(fromFile("anthropic", sonnet)),
			wantList:    []event.Model{fromFile("anthropic", opus), fromFile("anthropic", sonnet), fromFile("anthropic", haiku)},
		},
		{
			name:        "codex",
			args:        []string{"codex"},
			files:       map[string]string{filepath.Join(home, ".codex/sessions/2026/12/17/rollout-9a8b7c.jsonl"): turnContext(gpt)},
			wantCurrent: new(fromFile("openai", gpt)),
			wantList:    []event.Model{fromFile("openai", gpt)},
		},
		{
			name:        "cursor-agent",
			args:        []string{"cursor-agent", "--model", gpt},
			wantCurrent: new(fromFlag("openai", gpt)),
			wantList:    []event.Model{fromFlag("openai", gpt)},
		},
		{
			name:        "grok",
			args:        []string{"grok", "-m", grok},
			wantCurrent: new(fromFlag("xai", grok)),
			wantList:    []event.Model{fromFlag("xai", grok)},
		},
	}
}

// childOf returns the PID of the child of the agent named name.
func childOf(agents []modelAgent, name string) int {
	return layoutOf(slices.IndexFunc(agents, func(a modelAgent) bool { return a.name == name })).child
}

// modelStream is each agent's exec with its command line and its fork of a child, then its
// writes of its session files. The later lines are each child's exec, sent once the files are
// read.
func (s *EndToEndSuite) modelStream(agents []modelAgent) *stream {
	byType, err := readFixtures(fixtureDir)
	s.Require().NoError(err)
	st := &stream{owner: map[int]int{}}
	for i, a := range agents {
		l := layoutOf(i)
		s.requireUnused(l.agent, l.child)
		lines, err := agentStart(byType, a.name, l)
		s.Require().NoError(err)
		start, err := parse(lines[0])
		s.Require().NoError(err)
		payload(start, "exec")["args"] = a.args
		lines[0] = marshal(start)
		for _, path := range slices.Sorted(maps.Keys(a.files)) {
			s.Require().NoError(os.MkdirAll(filepath.Dir(path), 0o750))
			s.Require().NoError(os.WriteFile(path, []byte(a.files[path]), 0o600))
			lines = append(lines, s.sessionFileLine(byType["close"][0], path, l.agent))
		}
		st.tree = append(st.tree, lines...)
		st.later = append(st.later, s.procLine(byType["exec"][0], "exec", l.child, l.agent, "/usr/bin/true"))
	}
	return st
}

// requireUnused fails the test when a process of this machine holds one of pids. dashcamd seeds
// the real agents running here, and one with a PID of a generated tree would mix the two.
func (s *EndToEndSuite) requireUnused(pids ...int) {
	for _, pid := range pids {
		s.Require().ErrorIs(syscall.Kill(pid, 0), syscall.ESRCH, "pid %d is in use on this machine", pid)
	}
}

// sessionFileLine is the close of path by pid after it wrote the file, as the user running the
// test, so dashcamd finds the file owned by the process that wrote it.
func (s *EndToEndSuite) sessionFileLine(base map[string]any, path string, pid int) []byte {
	m := s.modifiedClose(base, path, pid)
	token := m["process"].(map[string]any)["audit_token"].(map[string]any) //nolint:forcetypeassert // the fixture decodes, so the process is an object
	token["euid"] = json.Number(strconv.Itoa(os.Getuid()))
	return marshal(m)
}

// execOf returns the stored exec of pid.
func (s *EndToEndSuite) execOf(events []event.Event, pid int) event.Event {
	i := slices.IndexFunc(events, func(ev event.Event) bool { return ev.Kind == event.KindProcExec && ev.Proc.PID == pid })
	s.Require().GreaterOrEqual(i, 0, "no exec of pid %d in %d events", pid, len(events))
	return events[i]
}

// childExecs counts the stored execs of the children of the first n agents, or 0 before the store
// is readable.
func (s *EndToEndSuite) childExecs(r *run, n int) int {
	events, err := s.tryQuery(r, "--kind", "proc.exec")
	if err != nil {
		return 0
	}
	found := 0
	for _, ev := range events {
		for i := range n {
			if layoutOf(i).child == ev.Proc.PID {
				found++
			}
		}
	}
	return found
}

// sessionModels returns the models dashcam sessions lists for each session.
func (s *EndToEndSuite) sessionModels(r *run) map[string][]event.Model {
	var sessions []struct {
		ID     string        `json:"id"`
		Models []event.Model `json:"models"`
	}
	s.Require().NoError(json.Unmarshal([]byte(s.cli(r, "sessions", "--since", "400d", "--limit", "0", "--output", "json")), &sessions))
	out := map[string][]event.Model{}
	for _, sess := range sessions {
		out[sess.ID] = sess.Models
	}
	return out
}

// realTempDir is a temp folder by its real path: the default one is under /var, a symlink to
// /private/var, which the session-file reader refuses to follow.
func (s *EndToEndSuite) realTempDir() string {
	dir, err := filepath.EvalSymlinks(s.T().TempDir())
	s.Require().NoError(err)
	return dir
}

func assistant(model string) string {
	return `{"type":"assistant","message":{"model":"` + model + `","content":[]}}` + "\n"
}

func turnContext(model string) string {
	return `{"type":"turn_context","payload":{"model":"` + model + `"}}` + "\n"
}
