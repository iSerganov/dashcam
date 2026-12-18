package main

import (
	"context"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/sessionfile"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/merge"
	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
	"github.com/iSerganov/dashcam/internal/pipeline/pathclass"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/pipeline/session"
	"github.com/iSerganov/dashcam/internal/pipeline/summary"
)

const (
	sessionPath = "/Users/dev/.claude/projects/-Users-dev-work/6f1e2d3c.jsonl"
	opus        = "claude-opus-5-5"
	uid         = 501
	anthropic   = "anthropic"
	modelFlag   = "--model"
	opusAlias   = "opus"
	openaiAPI   = "api.openai.com"
)

// fakeModelReader queues jobs and records forgotten sessions; full refuses both. With results
// set, each job delivers a Result naming opus.
type fakeModelReader struct {
	jobs    []sessionfile.Job
	forgot  []string
	full    bool
	results chan sessionfile.Result
}

func (f *fakeModelReader) Submit(j sessionfile.Job) bool {
	if f.full {
		return false
	}
	f.jobs = append(f.jobs, j)
	if f.results != nil {
		f.results <- sessionfile.Result{Session: j.Session, Agent: j.Agent, Models: []string{opus}}
	}
	return true
}

func (f *fakeModelReader) Forget(session string) bool {
	if f.full {
		return false
	}
	f.forgot = append(f.forgot, session)
	return true
}

func (f *fakeModelReader) Results() <-chan sessionfile.Result { return f.results }

func (*fakeModelReader) Run(context.Context) {}

func (s *RecordSuite) TestTheAgentsOwnFlagAndApiHostSetTheModelAndAChildsDoNot() {
	flag := event.Model{Provider: anthropic, Name: opusAlias, Source: event.SourceCLIFlag}
	openai := event.Model{Provider: "openai", Source: event.SourceAPIHost}
	cases := []struct {
		name string
		ev   *event.Event
		want *event.Model
	}{
		{"the agent's exec with a model flag", &event.Event{Kind: event.KindProcExec, Proc: event.Proc{
			PID: agent, Args: []string{claude, modelFlag, opusAlias},
		}}, &flag},
		{"a child's exec with a model flag", &event.Event{Kind: event.KindProcExec, Proc: event.Proc{
			PID: child, Args: []string{claude, modelFlag, opusAlias},
		}}, nil},
		{"the agent's connect to a model api", &event.Event{Kind: event.KindNetConnect, Proc: event.Proc{PID: agent},
			Net: &event.Net{DNSName: openaiAPI}}, &openai},
		{"the agent's connect named only by its tls server name", &event.Event{Kind: event.KindNetSend, Proc: event.Proc{PID: agent},
			Net: &event.Net{TLSSNI: openaiAPI}}, &openai},
		{"a child's connect to a model api", &event.Event{Kind: event.KindNetConnect, Proc: event.Proc{PID: child},
			Net: &event.Net{DNSName: openaiAPI}}, nil},
		{"the agent's connect to another host", &event.Event{Kind: event.KindNetConnect, Proc: event.Proc{PID: agent},
			Net: &event.Net{DNSName: "github.com"}}, nil},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			r, att := s.modelRecorder(nil)

			r.stampSession(c.ev, att)

			s.Equal(c.want, c.ev.Session.Model)
			s.Equal(att.SessionID, c.ev.Session.ID)
		})
	}
}

func (s *RecordSuite) TestAWriteToASessionFileQueuesAReadAtMostOnceASecond() {
	cases := []struct {
		name      string
		path      string
		truncated bool
		full      bool
		writes    []time.Duration
		flushAt   time.Duration
		wantJobs  int
		wantBusy  int64
	}{
		{"a write to a session file queues a read", sessionPath, false, false, []time.Duration{0}, 0, 1, 0},
		{"a write to another file queues nothing", "/Users/dev/work/main.go", false, false, []time.Duration{0}, 0, 0, 0},
		{"a write whose path the os cut short queues nothing", sessionPath, true, false, []time.Duration{0}, 0, 0, 0},
		{"a second write within the second waits", sessionPath, false, false, []time.Duration{0, 500 * time.Millisecond}, 0, 1, 0},
		{"a write that waited is read at the flush after the second", sessionPath, false, false,
			[]time.Duration{0, 500 * time.Millisecond}, time.Second, 2, 0},
		{"a full queue counts busy and tries again at the flush", sessionPath, false, true, []time.Duration{0}, time.Second, 0, 2},
	}
	for _, c := range cases {
		s.Run(c.name, func() {
			reader := &fakeModelReader{full: c.full}
			r, att := s.modelRecorder(reader)
			now := t0
			r.now = func() time.Time { return now }
			for _, at := range c.writes {
				now = t0.Add(at)
				ev := &event.Event{Kind: event.KindFileWrite, Proc: event.Proc{PID: child, UID: uid},
					File: &event.File{Path: c.path, PathTruncated: c.truncated}}
				r.stampSession(ev, att)
				r.followSessionFile(ev)
			}
			now = t0.Add(c.flushAt)
			r.updateModels(nil)

			s.Len(reader.jobs, c.wantJobs)
			s.Equal(c.wantBusy, r.models.skipped["busy"])
			if c.wantJobs > 0 {
				want := sessionfile.Job{Session: att.SessionID, Agent: att.Agent.Name, Path: sessionPath, UID: uid, Kind: modelid.KindClaude}
				s.Equal(want, reader.jobs[0])
			}
		})
	}
}

func (s *RecordSuite) TestTheFlushPassesDeliveredModelsToTheSessionAndCountsThem() {
	reader := &fakeModelReader{}
	r, att := s.modelRecorder(reader)
	r.models.files[sessionPath] = &followedFile{}

	results := make(chan sessionfile.Result, 3)
	results <- sessionfile.Result{Session: att.SessionID, Agent: att.Agent.Name, Models: []string{"claude-sonnet-5-5", opus}}
	results <- sessionfile.Result{Session: att.SessionID, Models: []string{"claude-haiku-5-5"}, Subagent: true, LongLines: 1}
	results <- sessionfile.Result{Session: att.SessionID, Skipped: sessionfile.SkipNotOwned}

	r.updateModels(results)

	s.Equal(&event.Model{Provider: anthropic, Name: opus, Source: event.SourceSessionFile}, r.sessions.Model(att.SessionID))
	s.Equal(&health.Models{Files: 1, Detected: 3, LongLines: 1, Skipped: map[string]int64{"not_owned": 1}}, r.models.health())
	s.Len(r.sessions.Flush(t0)[0].Models, 3)
}

func (s *RecordSuite) TestAClosingSessionForgetsItsFilesOnly() {
	reader := &fakeModelReader{}
	r, att := s.modelRecorder(reader)
	r.models.files[sessionPath] = &followedFile{job: sessionfile.Job{Session: att.SessionID}}
	r.models.files["/other.jsonl"] = &followedFile{job: sessionfile.Job{Session: "another"}}

	r.forgetModels(att.SessionID)

	s.Equal([]string{att.SessionID}, reader.forgot)
	s.NotContains(r.models.files, sessionPath)
	s.Contains(r.models.files, "/other.jsonl")
}

func (s *RecordSuite) TestNoReaderMeansNoModelCountsAndNoPanics() {
	r, att := s.modelRecorder(nil)
	ev := &event.Event{Kind: event.KindFileWrite, Proc: event.Proc{PID: agent}, File: &event.File{Path: sessionPath}}
	r.stampSession(ev, att)

	r.followSessionFile(ev)
	r.forgetModels(att.SessionID)

	s.Nil(r.models.health())
}

func (s *RecordSuite) TestEventsAfterTheAgentsExecCarryItsFlagModel() {
	exec := rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe, Args: []string{claude, modelFlag, opusAlias}})
	r := s.recorder(&fakeSource{recs: []eslogger.Record{exec, rec(event.KindFileRead, event.Proc{PID: agent})}})

	s.Require().NoError(r.run(context.Background()))

	want := &event.Model{Provider: anthropic, Name: opusAlias, Source: event.SourceCLIFlag}
	events := s.stored(r.cfg.dataDir)
	s.Require().Len(events, 2)
	for _, ev := range events {
		s.Equal(want, ev.Session.Model, ev.Kind)
	}
	for _, rec := range s.sessions(r.cfg.dataDir) {
		if rec.ID == events[0].Session.ID {
			s.Equal([]event.Model{*want}, rec.Models)
		} else {
			s.Empty(rec.Models, "the seeded session has no model")
		}
	}
}

func (s *RecordSuite) TestAModelReadBeforeTheStopIsListedInTheLastSessionRecord() {
	exec := rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe})
	write := rec(event.KindFileWrite, event.Proc{PID: agent, UID: uid})
	write.Event.File.Path = sessionPath
	r := s.recorder(&fakeSource{recs: []eslogger.Record{exec, write}})
	r.cfg.timing.flushEvery = time.Hour
	r.files = &fakeModelReader{results: make(chan sessionfile.Result, 1)}

	s.Require().NoError(r.run(context.Background()))

	events := s.stored(r.cfg.dataDir)
	s.Require().NotEmpty(events)
	want := []event.Model{{Provider: anthropic, Name: opus, Source: event.SourceSessionFile}}
	for _, rec := range s.sessions(r.cfg.dataDir) {
		if rec.ID == events[0].Session.ID {
			s.Equal(want, rec.Models)
			return
		}
	}
	s.Fail("no record of the agent's session")
}

// modelRecorder returns a recorder with everything attribute needs and reader, and the
// attribution of the agent's open session.
func (s *RecordSuite) modelRecorder(reader modelReader) (*recorder, proctree.Attribution) {
	r := s.recorder(&fakeSource{})
	r.tree = proctree.New(r.cfg.agents)
	r.sessions = session.New(maxSessionPaths)
	r.merger = merge.New(merge.DefaultWindow)
	r.writes = merge.NewWrites(merge.WriteWindow, maxSessionPaths)
	r.summaries = summary.New()
	r.classes = pathclass.New()
	r.pending = newPendingHashes(nil)
	r.models = newModelState(reader)
	exec := rec(event.KindProcExec, event.Proc{PID: agent, PPID: shell, Exe: claudeExe})
	r.attribute(&exec)
	s.Require().NotNil(exec.Event.Session)
	return r, proctree.Attribution{SessionID: exec.Event.Session.ID, Agent: exec.Event.Session.Agent, AgentPID: agent}
}
