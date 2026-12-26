package session

import (
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

type SessionSuite struct {
	suite.Suite
}

func TestSessionSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(SessionSuite))
}

const (
	sid       = "s1"
	workspace = "/Users/dev/work/app"
	agentPID  = 200
)

var (
	t0    = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	agent = event.Agent{Name: "claude-code", Version: "2.1.337", Vendor: "anthropic", Signer: "TEAMID1234"}
)

func opened(id string, start time.Time) proctree.SessionChange {
	return proctree.SessionChange{ID: id, Agent: agent, AgentPID: agentPID, Opened: true, Start: start}
}

func closedChange(id string) proctree.SessionChange {
	return proctree.SessionChange{ID: id, Agent: agent, AgentPID: agentPID}
}

// at is t0 plus sec seconds.
func at(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }

func exec(sec, pid int, cwd string) *event.Event {
	return &event.Event{Time: at(sec), Kind: event.KindProcExec, Level: event.LevelInfo, Proc: event.Proc{PID: pid, Cwd: cwd}}
}

func fork(sec, pid int) *event.Event {
	return &event.Event{Time: at(sec), Kind: event.KindProcFork, Level: event.LevelInfo, Proc: event.Proc{PID: pid}}
}

func exit(sec, pid int) *event.Event {
	return &event.Event{Time: at(sec), Kind: event.KindProcExit, Level: event.LevelInfo, Proc: event.Proc{PID: pid}}
}

func file(sec int, kind event.Kind, path string) *event.Event {
	return &event.Event{
		Time: at(sec), Kind: kind, Level: event.LevelInfo, Proc: event.Proc{PID: agentPID}, File: &event.File{Path: path},
	}
}

func scored(ev *event.Event, level event.Level, score int) *event.Event {
	ev.Level, ev.Score = level, score
	return ev
}

// run opens session sid at t0, observes every event, and returns the record due at now.
func run(maxPaths int, now time.Time, events ...*event.Event) *event.SessionRecord {
	tr := New(maxPaths)
	tr.Apply(opened(sid, t0), t0)
	for _, ev := range events {
		tr.Observe(sid, ev)
	}
	due := tr.Due(now)
	if len(due) != 1 {
		return nil
	}
	return due[0]
}

var countCases = []struct {
	name     string
	maxPaths int
	events   []*event.Event
	check    func(s *SessionSuite, r *event.SessionRecord)
}{
	{"a new session has its agent, one process and no events", 100, nil, func(s *SessionSuite, r *event.SessionRecord) {
		s.Equal(agent, r.Agent)
		s.Equal(1, r.Processes)
		s.Zero(r.Events.Total)
		s.Equal(event.RecordTypeSession, r.RecordType)
		s.True(r.Ended.IsZero())
	}},
	{"processes are counted once, when they start, and an exit frees the PID", 100, []*event.Event{
		fork(1, 201), exec(2, 201, ""), fork(3, 202), exit(4, 202), fork(5, 202),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Equal(4, r.Processes) }},
	{"the workspace is the working folder of the first exec that has one", 100, []*event.Event{
		exec(1, agentPID, workspace), exec(2, 201, "/tmp"),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Equal(workspace, r.Workspace) }},
	{"a path is counted once per category, however often it is touched", 100, []*event.Event{
		file(1, event.KindFileRead, workspace+"/a.go"), file(2, event.KindFileRead, workspace+"/a.go"),
		file(3, event.KindFileOpen, workspace+"/b.go"), file(4, event.KindFileWrite, workspace+"/a.go"),
		file(5, event.KindFileCreate, workspace+"/c.go"), file(6, event.KindFileDelete, workspace+"/c.go"),
	}, func(s *SessionSuite, r *event.SessionRecord) {
		s.Equal(event.FileCounts{Read: 2, Written: 2, Deleted: 1}, r.Files)
	}},
	{"a rename counts the new path as written", 100, []*event.Event{
		file(1, event.KindFileRename, workspace+"/new.go"),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Equal(1, r.Files.Written) }},
	{"a folder listing is not a file read", 100, []*event.Event{
		file(1, event.KindFileReaddir, workspace),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Equal(event.FileCounts{}, r.Files) }},
	{"paths outside the workspace are counted once, whatever was done to them", 100, []*event.Event{
		exec(1, agentPID, workspace),
		file(2, event.KindFileRead, "/etc/hosts"), file(3, event.KindFileWrite, "/etc/hosts"),
		file(4, event.KindFileRead, workspace+"/inside.go"), file(5, event.KindFileRead, workspace+"-other/x.go"),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Equal(2, r.Files.OutsideWorkspace) }},
	{"nothing is outside a workspace that is not known", 100, []*event.Event{
		file(1, event.KindFileRead, "/etc/hosts"),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Zero(r.Files.OutsideWorkspace) }},
	{"a full category stops counting new paths but not the ones it holds", 2, []*event.Event{
		file(1, event.KindFileRead, "/a"), file(2, event.KindFileRead, "/b"), file(3, event.KindFileRead, "/c"),
		file(4, event.KindFileRead, "/a"), file(5, event.KindFileWrite, "/a"),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Equal(event.FileCounts{Read: 2, Written: 1}, r.Files) }},
	{"events are counted by level, and the worst score is kept", 100, []*event.Event{
		scored(exec(1, 201, ""), event.LevelLow, 20), scored(exec(2, 202, ""), event.LevelHigh, 70),
		scored(exec(3, 203, ""), event.LevelInfo, 0),
	}, func(s *SessionSuite, r *event.SessionRecord) {
		s.Equal(event.LevelCounts{Total: 3, High: 1, Low: 1, Info: 1}, r.Events)
		s.Equal(70, r.WorstScore)
	}},
	{"active time adds the gaps shorter than a minute", 100, []*event.Event{
		exec(0, 201, ""), exec(10, 202, ""), exec(40, 203, ""), exec(110, 204, ""), exec(120, 205, ""),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.EqualValues(50, r.ActiveS) }},
	{"the totals an open flow reports do not count as activity", 100, []*event.Event{
		exec(0, 201, ""), send(30, 50000, 0, 1, 1), send(59, 50001, 0, 1, 1), exec(80, 202, ""),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.Zero(r.ActiveS) }},
	{"the duration runs from the start to the time of the record", 100, nil, func(s *SessionSuite, r *event.SessionRecord) {
		s.EqualValues(90, r.DurationS)
	}},
	{"the CPU time of the processes that exited is summed", 100, []*event.Event{
		exitAfter(4, 201, 1200), exitAfter(5, 202, 300), exit(6, 203),
	}, func(s *SessionSuite, r *event.SessionRecord) { s.InDelta(1.5, r.CPUS, 1e-9) }},
}

// exitAfter is the exit of pid that used cpuMS of CPU time.
func exitAfter(sec, pid int, cpuMS int64) *event.Event {
	ev := exit(sec, pid)
	ev.Proc.Exit = &event.Exit{CPUMS: cpuMS}
	return ev
}

func (s *SessionSuite) TestRecordCountsWhatTheSessionDid() {
	for _, c := range countCases {
		s.Run(c.name, func() {
			rec := run(c.maxPaths, at(90), c.events...)
			s.Require().NotNil(rec)
			c.check(s, rec)
		})
	}
}

func (s *SessionSuite) TestWrittenInKnowsThePathsTheSessionWrote() {
	cases := []struct {
		name    string
		session string
		events  []*event.Event
		path    string
		want    bool
	}{
		{"a written path", sid, []*event.Event{file(1, event.KindFileWrite, "/a")}, "/a", true},
		{"a path renamed into place", sid, []*event.Event{file(1, event.KindFileRename, "/b")}, "/b", true},
		{"a path made executable", sid, []*event.Event{file(1, event.KindFileChmod, "/c")}, "/c", true},
		{"a path only read", sid, []*event.Event{file(1, event.KindFileRead, "/a")}, "/a", false},
		{"a path written in another session", "s2", []*event.Event{file(1, event.KindFileWrite, "/a")}, "/a", false},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tr := New(100)
			tr.Apply(opened(sid, t0), t0)
			tr.Apply(opened("s2", t0), t0)
			for _, ev := range c.events {
				tr.Observe(sid, ev)
			}

			s.Equal(c.want, tr.WrittenIn(c.session, c.path))
		})
	}
}

func (s *SessionSuite) TestStartsAtTheAgentsOwnStartTimeWhenKnown() {
	cases := []struct {
		name  string
		start time.Time
		want  time.Time
	}{
		{"a known start time is the session's start", at(-300), at(-300)},
		{"an unknown start time falls back to the time of the change", time.Time{}, at(5)},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			tr := New(100)
			tr.Apply(opened(sid, c.start), at(5))
			due := tr.Due(at(5))
			s.Require().Len(due, 1)
			s.Equal(c.want, due[0].Started)
		})
	}
}

func (s *SessionSuite) TestRecordsAreWrittenAtStartAndAtMostOncePerMinuteWhileChanging() {
	tr := New(100)
	tr.Apply(opened(sid, t0), t0)
	steps := []struct {
		name    string
		observe *event.Event
		now     time.Time
		want    int
	}{
		{"the new session's first record is due at once", nil, at(0), 1},
		{"an unchanged session has nothing to write", nil, at(70), 0},
		{"a change is not written before a minute has passed", file(10, event.KindFileRead, "/a"), at(30), 0},
		{"it is written once the minute has passed", nil, at(61), 1},
		{"a change soon after a write waits for the minute", file(100, event.KindFileRead, "/b"), at(120), 0},
		{"then is written", nil, at(122), 1},
		{"and not again until something changes", nil, at(300), 0},
		{"a change after a long quiet is written at once", file(900, event.KindFileRead, "/c"), at(900), 1},
	}
	for _, st := range steps {
		if st.observe != nil {
			tr.Observe(sid, st.observe)
		}
		s.Len(tr.Due(st.now), st.want, st.name)
	}
}

func (s *SessionSuite) TestAnEndedSessionIsWrittenAtOnceThenForgotten() {
	tr := New(100)
	tr.Apply(opened(sid, t0), t0)
	tr.Observe(sid, file(1, event.KindFileRead, "/a"))
	s.Require().Len(tr.Due(at(2)), 1)

	tr.Apply(closedChange(sid), at(10))
	due := tr.Due(at(10))
	s.Require().Len(due, 1, "the last record does not wait for the minute")
	s.Equal(at(10), due[0].Ended)
	s.EqualValues(10, due[0].DurationS)

	tr.Observe(sid, file(11, event.KindFileRead, "/late"))
	tr.Apply(closedChange(sid), at(12))
	s.Empty(tr.Due(at(300)), "nothing is left once the last record is out")
}

func (s *SessionSuite) TestApplyAndObserveIgnoreWhatTheyDoNotKnow() {
	tr := New(100)
	tr.Apply(closedChange("nope"), t0)
	tr.Observe("nope", file(1, event.KindFileRead, "/a"))
	s.Empty(tr.Due(at(5)))

	tr.Apply(opened(sid, t0), t0)
	tr.Apply(opened(sid, at(50)), at(50))
	due := tr.Due(at(60))
	s.Require().Len(due, 1)
	s.Equal(t0, due[0].Started, "opening twice keeps the first start")
}

func (s *SessionSuite) TestWorkspaceIsKnownFromTheFirstExecWithAFolder() {
	tr := New(100)
	s.Empty(tr.Workspace(sid), "a session that is not open has none")
	tr.Apply(opened(sid, t0), t0)
	s.Empty(tr.Workspace(sid), "an open session has none before its first exec")
	tr.Observe(sid, exec(1, 201, "/Users/dev/work"))
	tr.Observe(sid, exec(2, 202, "/Users/dev/elsewhere"))
	s.Equal("/Users/dev/work", tr.Workspace(sid))
}

func (s *SessionSuite) TestFollowLearnsTheWorkspaceAndProcessesWithoutCounting() {
	tr := New(10)
	tr.Apply(opened("s_1", t0), t0)
	for _, ev := range []*event.Event{exec(1, 200, "/Users/dev/work"), fork(2, 201), file(3, event.KindFileWrite, "/Users/dev/work/a")} {
		tr.Follow("s_1", ev)
	}
	tr.Follow("s_unknown", fork(4, 300))
	tr.Observe("s_1", exec(5, 201, ""))

	recs := tr.Flush(at(6))

	s.Require().Len(recs, 1)
	s.Equal("/Users/dev/work", recs[0].Workspace)
	s.Equal(1, recs[0].Events.Total)
	s.Equal(1, recs[0].Processes, "a process first seen while paused is not counted later")
	s.Zero(recs[0].Files.Written)
}

func (s *SessionSuite) TestDueOrdersRecordsByStartThenID() {
	tr := New(100)
	tr.Apply(opened("b", at(10)), at(10))
	tr.Apply(opened("c", at(5)), at(5))
	tr.Apply(opened("a", at(10)), at(10))
	due := tr.Due(at(20))
	ids := make([]string, 0, len(due))
	for _, rec := range due {
		ids = append(ids, rec.ID)
	}
	s.Equal([]string{"c", "a", "b"}, ids)
}

func (s *SessionSuite) TestFlushWritesEveryChangedSessionWithoutWaitingForTheMinute() {
	tr := New(100)
	tr.Apply(opened(sid, t0), t0)
	s.Require().Len(tr.Due(at(0)), 1)
	tr.Observe(sid, file(5, event.KindFileRead, "/a"))
	s.Empty(tr.Due(at(10)), "the minute has not passed")

	flushed := tr.Flush(at(10))

	s.Require().Len(flushed, 1)
	s.Equal(1, flushed[0].Files.Read)
	s.True(flushed[0].Ended.IsZero(), "the session is still running")
	s.Empty(tr.Flush(at(11)), "nothing changed since")
}

func connect(sec, localPort int, dns, ip string) *event.Event {
	return &event.Event{
		Time: at(sec), Kind: event.KindNetConnect, Proc: event.Proc{PID: agentPID},
		Net: &event.Net{Proto: "tcp", RemoteIP: ip, RemotePort: 443, LocalPort: localPort, DNSName: dns, Started: at(sec)},
	}
}

func send(sec, localPort, startedSec int, in, out int64) *event.Event {
	return &event.Event{
		Time: at(sec), Kind: event.KindNetSend, Proc: event.Proc{PID: agentPID},
		Net: &event.Net{
			Proto: "tcp", RemoteIP: "198.51.100.7", RemotePort: 443, LocalPort: localPort,
			Started: at(startedSec), BytesIn: in, BytesOut: out, BytesPartial: true,
		},
	}
}

func withSNI(ev *event.Event, name string) *event.Event {
	ev.Net.TLSSNI = name
	return ev
}

func withPID(ev *event.Event, pid int) *event.Event {
	ev.Proc.PID = pid
	return ev
}

func (s *SessionSuite) TestNetTotals() {
	tests := []struct {
		name     string
		maxPaths int
		events   []*event.Event
		want     event.NetTotals
	}{
		{"hosts are counted once each, by name or else address", 100, []*event.Event{
			connect(1, 50000, "api.example.com", "198.51.100.7"), connect(2, 50001, "api.example.com", "198.51.100.8"),
			connect(3, 50002, "", "198.51.100.9"), connect(4, 50003, "", "198.51.100.9"),
		}, event.NetTotals{Hosts: 2}},
		{"a server name does not name a host", 100, []*event.Event{
			withSNI(connect(1, 50000, "", "198.51.100.7"), "api.example.com"),
			withSNI(connect(2, 50001, "", "198.51.100.8"), "api.example.com"),
		}, event.NetTotals{Hosts: 2}},
		{"a flow's repeated totals are added once", 100, []*event.Event{
			send(60, 50000, 0, 100, 1000), send(120, 50000, 0, 300, 1500), send(130, 50000, 0, 300, 1600),
		}, event.NetTotals{BytesIn: 300, BytesOut: 1600}},
		{"a flow that moved to another process is added once", 100, []*event.Event{
			send(60, 50000, 0, 100, 1000), withPID(send(120, 50000, 0, 300, 1500), agentPID+1),
		}, event.NetTotals{BytesIn: 300, BytesOut: 1500}},
		{"two flows to one host add up", 100, []*event.Event{
			send(10, 50000, 0, 100, 200), send(10, 50001, 0, 10, 20),
		}, event.NetTotals{BytesIn: 110, BytesOut: 220}},
		{"totals that went down add nothing", 100, []*event.Event{
			send(60, 50000, 0, 100, 1000), send(120, 50000, 0, 50, 500),
		}, event.NetTotals{BytesIn: 100, BytesOut: 1000}},
		{"a full flow table forgets the flows that stopped reporting", 1, []*event.Event{
			send(10, 50000, 0, 100, 100), send(200, 50001, 190, 5, 5), send(260, 50001, 190, 15, 15),
		}, event.NetTotals{BytesIn: 115, BytesOut: 115}},
		{"a full host set stops counting new hosts", 1, []*event.Event{
			connect(1, 50000, "a.example.com", "198.51.100.7"), connect(2, 50001, "b.example.com", "198.51.100.8"),
		}, event.NetTotals{Hosts: 1}},
	}
	for _, tc := range tests {
		s.Run(tc.name, func() {
			rec := run(tc.maxPaths, at(300), tc.events...)
			s.Require().NotNil(rec)
			s.Equal(tc.want, rec.Net)
			s.Equal(len(tc.events), rec.Events.Total, "network events count as events")
		})
	}
}
