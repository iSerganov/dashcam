package proctree

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

type AttributionSuite struct {
	suite.Suite
}

func TestAttributionSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(AttributionSuite))
}

const (
	claudeCode = "claude-code"
	codexCLI   = "codex-cli"
	// agentEntry and shellEntry are the lineage entries of the agent and its shell child.
	claudeVersion = "2.1.337"
	agentEntry    = "claude 200"
	shellEntry    = "zsh 201"
)

// astep is one record and the session and lineage the tree must give it. An empty session means
// the event is dropped, and a nil lineage is not checked.
type astep struct {
	rec     eslogger.Record
	session string
	lineage []string
}

var attributionCases = []struct {
	name  string
	steps []astep
}{
	{"two agents at once each get their own session", []astep{
		{exec(agent, shell, "/usr/local/bin/claude", ""), "s1", nil},
		{exec(400, shell, "/usr/local/bin/codex", ""), "s2", nil},
		{forkExe(child, agent, "/bin/zsh"), "s1", nil},
		{forkExe(401, 400, "/bin/zsh"), "s2", nil},
		{write(child), "s1", nil},
		{write(401), "s2", nil},
		{write(other), "", nil},
	}},
	{"a grandchild's lineage runs up to the agent", []astep{
		{exec(agent, shell, "/usr/local/bin/claude", ""), "s1", []string{agentEntry}},
		{forkExe(child, agent, "/bin/zsh"), "s1", []string{shellEntry, agentEntry}},
		{forkExe(grandchild, child, "/usr/bin/git"), "s1", nil},
		{write(grandchild), "s1", []string{"git 202", shellEntry, agentEntry}},
	}},
	{"a child that outlives its agent keeps its session and its lineage", []astep{
		{exec(agent, shell, "/usr/local/bin/claude", ""), "s1", nil},
		{forkExe(child, agent, "/bin/zsh"), "s1", nil},
		{exit(agent), "s1", []string{agentEntry}},
		{write(child), "s1", []string{shellEntry, agentEntry}},
	}},
	{"a process that execs another program is named after it", []astep{
		{exec(agent, shell, "/usr/local/bin/claude", ""), "s1", nil},
		{forkExe(child, agent, "/bin/zsh"), "s1", nil},
		{exec(child, agent, "/usr/bin/git", ""), "s1", []string{"git 201", agentEntry}},
	}},
	{"an agent started inside an agent's tree stays in its session", []astep{
		{exec(agent, shell, "/usr/local/bin/claude", ""), "s1", nil},
		{forkExe(child, agent, "/bin/zsh"), "s1", nil},
		{exec(grandchild, child, "/opt/homebrew/bin/codex", ""), "s1", []string{"codex 202", shellEntry, agentEntry}},
	}},
	{"a process an exec re-uses keeps its start time, so it keeps its session", []astep{
		{withStart(exec(agent, shell, "/usr/local/bin/claude", ""), 10), "s1", nil},
		{withStart(exec(agent, shell, "/bin/ls", ""), 10), "s1", []string{"ls 200"}},
	}},
	{"a PID reused by a process with another start time is dropped, and can open a new session", []astep{
		{withStart(exec(agent, shell, "/usr/local/bin/claude", ""), 10), "s1", nil},
		{withStart(forkExe(child, agent, "/bin/zsh"), 11), "s1", nil},
		{withStart(write(child), 5000), "", nil},
		{withStart(exec(child, shell, "/usr/local/bin/claude", ""), 5000), "s2", []string{"claude 201"}},
	}},
}

func (s *AttributionSuite) TestKeepAttributesEventsToTheirSession() {
	for _, c := range attributionCases {
		s.Run(c.name, func() {
			tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
			for i, st := range c.steps {
				got, keep := tree.Keep(&st.rec)
				s.Equal(st.session != "", keep, "step %d: %s of pid %d", i, st.rec.Event.Kind, st.rec.Event.Proc.PID)
				if st.session == "" {
					continue
				}
				s.Equal(st.session, got.SessionID, "step %d", i)
				if st.lineage != nil {
					s.Equal(st.lineage, got.Lineage, "step %d", i)
				}
			}
		})
	}
}

func (s *AttributionSuite) TestAttributionNamesTheAgentAndItsPID() {
	cases := []struct {
		name      string
		rec       eslogger.Record
		wantAgent event.Agent
	}{
		{
			name:      "a versioned binary found by its first argument carries its version",
			rec:       exec(agent, shell, "/Users/dev/.local/share/claude/versions/2.1.337", "", claude, "--resume"),
			wantAgent: event.Agent{Name: claudeCode, Version: claudeVersion},
		},
		{
			name:      "an unsigned binary named like an agent",
			rec:       exec(agent, shell, "/usr/local/bin/codex", ""),
			wantAgent: event.Agent{Name: codexCLI},
		},
		{
			name:      "an extra command name",
			rec:       exec(agent, shell, "/usr/local/bin/my-agent", ""),
			wantAgent: event.Agent{Name: "my-agent"},
		},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			got, keep := New([]string{"my-agent"}).Keep(&c.rec)
			s.Require().True(keep)
			s.Equal(c.wantAgent, got.Agent)
			s.Equal(agent, got.AgentPID)
		})
	}
}

func (s *AttributionSuite) TestALineageLongerThanTheCapEndsInAnEllipsis() {
	tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
	_, keep := tree.Keep(new(exec(1000, shell, "/usr/local/bin/claude", "")))
	s.Require().True(keep)
	var got Attribution
	for pid := 1001; pid < 1030; pid++ {
		rec := forkExe(pid, pid-1, "/bin/zsh")
		got, keep = tree.Keep(&rec)
		s.Require().True(keep)
	}
	s.Len(got.Lineage, maxLineage)
	s.Equal("zsh 1029", got.Lineage[0])
	s.Equal("zsh 1028", got.Lineage[1])
	s.Equal("…", got.Lineage[maxLineage-1])
	s.Len(slices.DeleteFunc(slices.Clone(got.Lineage), func(e string) bool { return e == "…" }), maxLineage-1)
}

func (s *AttributionSuite) TestSessionChangesAreReportedOnceAndInOrder() {
	open := func(id string, pid int, name string) SessionChange {
		return SessionChange{ID: id, AgentPID: pid, Agent: event.Agent{Name: name}, Opened: true}
	}
	closed := func(id string, pid int, name string) SessionChange {
		return SessionChange{ID: id, AgentPID: pid, Agent: event.Agent{Name: name}}
	}
	cases := []struct {
		name  string
		steps []eslogger.Record
		want  []SessionChange
	}{
		{"a session opens at the agent's exec and closes at its exit", []eslogger.Record{
			exec(agent, shell, "/usr/local/bin/claude", ""), exit(agent),
		}, []SessionChange{open("s1", agent, claudeCode), closed("s1", agent, claudeCode)}},
		{"a session stays open while a child outlives the agent", []eslogger.Record{
			exec(agent, shell, "/usr/local/bin/claude", ""), forkExe(child, agent, "/bin/zsh"), exit(agent),
		}, []SessionChange{open("s1", agent, claudeCode)}},
		{"the child's exit then closes it", []eslogger.Record{
			exec(agent, shell, "/usr/local/bin/claude", ""), forkExe(child, agent, "/bin/zsh"), exit(agent), exit(child),
		}, []SessionChange{open("s1", agent, claudeCode), closed("s1", agent, claudeCode)}},
		{"a reused PID closes the session it held the last process of, and the session starts when the agent did", []eslogger.Record{
			withStart(exec(agent, shell, "/usr/local/bin/claude", ""), 10), withStart(write(agent), 5000),
		}, []SessionChange{startedAt(open("s1", agent, claudeCode), 10), closed("s1", agent, claudeCode)}},
		{"two agents are two sessions", []eslogger.Record{
			exec(agent, shell, "/usr/local/bin/claude", ""), exec(400, shell, "/usr/local/bin/claude", ""), exit(400),
		}, []SessionChange{open("s1", agent, claudeCode), open("s2", 400, claudeCode), closed("s2", 400, claudeCode)}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
			for _, rec := range c.steps {
				tree.Keep(&rec)
			}
			s.Equal(c.want, tree.Changes())
			s.Empty(tree.Changes(), "a second call has nothing left to report")
		})
	}
}

func (s *AttributionSuite) TestSeedOpensAndClosesSessions() {
	running := []Proc{
		{PID: shell, PPID: 1, Name: zsh},
		{PID: agent, PPID: shell, Name: claude},
		{PID: child, PPID: agent, Name: bash},
		{PID: grandchild, PPID: child, Name: git},
	}
	opened := SessionChange{ID: "s1", AgentPID: agent, Agent: event.Agent{Name: claudeCode}, Opened: true}
	closed := SessionChange{ID: "s1", AgentPID: agent, Agent: event.Agent{Name: claudeCode}}
	cases := []struct {
		name  string
		seeds [][]Proc
		want  []SessionChange
	}{
		{"a seeded agent opens a session", [][]Proc{running}, []SessionChange{opened}},
		{"seeding again with it still running opens nothing new", [][]Proc{running, running}, []SessionChange{opened}},
		{"seeding again without it closes the session once", [][]Proc{running, {{PID: shell, PPID: 1, Name: zsh}}},
			[]SessionChange{opened, closed}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
			for _, seed := range c.seeds {
				tree.Seed(seed)
			}
			s.Equal(c.want, tree.Changes())
		})
	}
}

func (s *AttributionSuite) TestSeedPutsANestedAgentInItsParentsSession() {
	const codexPID = 203
	cases := []struct {
		name    string
		running []Proc
		want    map[int]string
	}{
		{"a seeded agent under a seeded agent joins its session", []Proc{
			{PID: agent, PPID: shell, Name: claude},
			{PID: child, PPID: agent, Name: zsh},
			{PID: codexPID, PPID: child, Name: codex},
		}, map[int]string{agent: "s1", child: "s1", codexPID: "s1"}},
		{"the child listed before its parent still joins the parent's session", []Proc{
			{PID: codexPID, PPID: child, Name: codex},
			{PID: child, PPID: agent, Name: zsh},
			{PID: agent, PPID: shell, Name: claude},
		}, map[int]string{agent: "s1", child: "s1", codexPID: "s1"}},
		{"two agents with no common ancestor are two sessions", []Proc{
			{PID: agent, PPID: shell, Name: claude},
			{PID: codexPID, PPID: shell, Name: codex},
		}, map[int]string{agent: "s1", codexPID: "s2"}},
		{"a loop in the process table ends the seed with nothing tracked", []Proc{
			{PID: agent, PPID: codexPID, Name: claude},
			{PID: codexPID, PPID: agent, Name: codex},
		}, map[int]string{}},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
			tree.Seed(c.running)
			for pid, session := range c.want {
				got, keep := tree.Keep(new(write(pid)))
				s.Require().True(keep, "pid %d", pid)
				s.Equal(session, got.SessionID, "pid %d", pid)
			}
		})
	}
}

func (s *AttributionSuite) TestASeededAgentIsNamedAndVersionedFromItsExecutablePath() {
	tree := New(nil, WithSessionIDs(sequentialIDs()))
	tree.Seed([]Proc{{PID: agent, PPID: shell, Name: claudeVersion, Exe: "/Users/dev/.local/share/claude/versions/2.1.337", Args: []string{claude}}})

	got, keep := tree.Keep(new(write(agent)))

	s.Require().True(keep)
	s.Equal(event.Agent{Name: claudeCode, Version: claudeVersion}, got.Agent)
	s.Equal([]string{"2.1.337 200"}, got.Lineage)
}

func (s *AttributionSuite) TestASeededProcessKeepsItsSessionWhenTheKernelStartIsTruncated() {
	started := time.Unix(1_800_000_000, 323_326_000)
	tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
	tree.Seed([]Proc{{PID: agent, PPID: shell, Name: claude, Start: started.Truncate(time.Second)}})
	rec := withStart(write(agent), 0)
	rec.Start = started

	got, keep := tree.Keep(&rec)

	s.True(keep)
	s.Equal("s1", got.SessionID)
}

func (s *AttributionSuite) TestASeededProcessKeepsItsLineageToTheSeededAgent() {
	tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
	tree.Seed([]Proc{
		{PID: agent, PPID: shell, Name: claude},
		{PID: child, PPID: agent, Name: bash},
		{PID: grandchild, PPID: child, Name: git},
	})
	rec := write(grandchild)
	got, keep := tree.Keep(&rec)
	s.Require().True(keep)
	s.Equal("s1", got.SessionID)
	s.Equal([]string{"git 202", "bash 201", agentEntry}, got.Lineage)
}

// sequentialIDs makes the session IDs s1, s2, and so on.
func sequentialIDs() func(time.Time) string {
	n := 0
	return func(time.Time) string {
		n++
		return fmt.Sprintf("s%d", n)
	}
}

// startedAt sets the start time of the agent a change opened, in seconds after withStart's instant.
func startedAt(c SessionChange, sec int) SessionChange {
	c.Start = time.Unix(1_800_000_000+int64(sec), 0)
	return c
}

// withStart sets the acting process's start time, in seconds after a fixed instant.
func withStart(rec eslogger.Record, sec int) eslogger.Record {
	rec.Start = time.Unix(1_800_000_000+int64(sec), 0)
	return rec
}

func forkExe(child, parent int, exe string) eslogger.Record {
	return record(event.KindProcFork, event.Proc{PID: child, PPID: parent, Exe: exe})
}

func (s *AttributionSuite) TestLookupAnswersForTrackedProcessesWithoutChangingTheTree() {
	tree := New([]string{claude}, WithSessionIDs(sequentialIDs()))
	for _, rec := range []eslogger.Record{
		withStart(exec(agent, shell, "/usr/local/bin/claude", ""), 10),
		withStart(forkExe(child, agent, "/bin/zsh"), 20),
	} {
		_, keep := tree.Keep(&rec)
		s.Require().True(keep)
	}
	tree.Changes()
	cases := []struct {
		name    string
		pid     int
		start   time.Time
		found   bool
		lineage []string
	}{
		{"a tracked child at its start time", child, time.Unix(1_800_000_020, 0), true, []string{shellEntry, agentEntry}},
		{"a tracked process with an unknown start time", agent, time.Time{}, true, []string{agentEntry}},
		{"a PID now held by a process started later", child, time.Unix(1_800_000_090, 0), false, nil},
		{"a PID the tree does not track", other, time.Time{}, false, nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			att, found := tree.Lookup(c.pid, c.start)
			s.Equal(c.found, found)
			if c.found {
				s.Equal("s1", att.SessionID)
				s.Equal(agent, att.AgentPID)
				s.Equal(c.lineage, att.Lineage)
			}
		})
	}
	s.Equal([]int{agent, child}, tree.PIDs())
	s.Empty(tree.Changes(), "a lookup opens and closes nothing")
	s.Equal(Counts{Kept: 2, Tracked: 2}, tree.Counts(), "a lookup is not counted as a kept event")
}
