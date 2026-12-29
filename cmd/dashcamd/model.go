package main

import (
	"cmp"
	"context"
	"maps"
	"time"

	"github.com/iSerganov/dashcam/internal/collect/sessionfile"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
)

const (
	// modelReadEvery is the least time between two reads of one session file. A write in between
	// is read at the next flush after it, so the last lines are never left unread.
	modelReadEvery = time.Second
	// maxFollowed caps the session files followed at once, so a tree that writes many files that
	// look like session files cannot grow dashcamd's memory without bound.
	maxFollowed = 1024
)

// modelReader reads session files on its own goroutine; sessionfile.Reader is one.
type modelReader interface {
	Submit(j sessionfile.Job) bool
	Forget(session string) bool
	Results() <-chan sessionfile.Result
	Run(ctx context.Context)
}

// followedFile is a session file of an open session, and whether it was written since its last
// read was queued.
type followedFile struct {
	job   sessionfile.Job
	last  time.Time
	dirty bool
}

// modelState follows the session files of open sessions and counts what their reads found. It
// lives on the recorder's goroutine.
type modelState struct {
	reader   modelReader
	files    map[string]*followedFile
	detected int64
	skipped  map[string]int64
	long     int64
}

// modelQueue is how many session-file reads and forgotten sessions wait for the reader.
const modelQueue = 256

func newModelReader() modelReader {
	return sessionfile.New(modelQueue)
}

func newModelState(reader modelReader) *modelState {
	return &modelState{reader: reader, files: map[string]*followedFile{}, skipped: map[string]int64{}}
}

// startModels starts the session-file reader, and returns where its results arrive: nil, which
// the loop never selects, when there is none.
func (r *recorder) startModels(ctx context.Context) <-chan sessionfile.Result {
	if r.models.reader == nil {
		return nil
	}
	go r.models.reader.Run(ctx)
	return r.models.reader.Results()
}

// stampSession gives ev the session, lineage and model of att. The agent's own exec and its own
// connections are read for a model first, so the event that reveals a model carries it.
func (r *recorder) stampSession(ev *event.Event, att proctree.Attribution) {
	ev.Session = &event.Session{ID: att.SessionID, Agent: att.Agent, AgentPID: att.AgentPID}
	ev.Proc.Lineage = att.Lineage
	r.modelFromAgent(ev)
	ev.Session.Model = r.sessions.Model(att.SessionID)
}

// modelFromAgent sets the session's model from the agent process's --model flag, or the provider
// from the model API it connects to. A child's flags and connections are its own: a script the
// agent runs that calls a model API is a tool, not the agent's model.
func (r *recorder) modelFromAgent(ev *event.Event) {
	if ev.Proc.PID != ev.Session.AgentPID {
		return
	}
	id, agent := ev.Session.ID, ev.Session.Agent.Name
	switch {
	case ev.Kind == event.KindProcExec:
		if name := modelid.FlagModel(agent, ev.Proc.Args); name != "" {
			m := event.Model{Provider: modelid.Provider(name, agent), Name: name, Source: event.SourceCLIFlag}
			r.sessions.SetModel(id, m, false)
		}
	case ev.Net != nil:
		if provider := modelid.HostProvider(cmp.Or(ev.Net.DNSName, ev.Net.TLSSNI)); provider != "" {
			r.sessions.SetModel(id, event.Model{Provider: provider, Source: event.SourceAPIHost}, false)
		}
	}
}

// followSessionFile queues a read of the file ev wrote when its path is a session file's. ev is
// attributed to the session whose process wrote it, so a file is only read for that session.
func (r *recorder) followSessionFile(ev *event.Event) {
	ms := r.models
	if ms.reader == nil || ev.Kind != event.KindFileWrite || ev.File.PathTruncated {
		return
	}
	kind := modelid.SessionFile(ev.File.Path)
	if kind == modelid.KindNone {
		return
	}
	f := ms.files[ev.File.Path]
	if f == nil {
		if len(ms.files) >= maxFollowed {
			ms.skipped["too_many"]++
			return
		}
		f = &followedFile{}
		ms.files[ev.File.Path] = f
	}
	f.job = sessionfile.Job{
		Session: ev.Session.ID, Agent: ev.Session.Agent.Name, Path: ev.File.Path, UID: ev.Proc.UID, Kind: kind,
	}
	f.dirty = true
	ms.submit(f, r.now())
}

// updateModels takes the results already delivered, then queues a read of each session file
// written since its last read, once modelReadEvery has passed and unless recording is paused. It
// runs at each flush, so a model reaches the session within a flush of its read.
func (r *recorder) updateModels(results <-chan sessionfile.Result) {
	r.takeModels(results)
	if r.paused.Load() != nil {
		return
	}
	now := r.now()
	for _, f := range r.models.files {
		r.models.submit(f, now)
	}
}

// forgetModels stops following the files of the session id, which closed.
func (r *recorder) forgetModels(id string) {
	ms := r.models
	if ms.reader == nil {
		return
	}
	for path, f := range ms.files {
		if f.job.Session == id {
			delete(ms.files, path)
		}
	}
	if !ms.reader.Forget(id) {
		ms.skipped["busy"]++
	}
}

// takeModels passes the results already delivered to the session tracker, without waiting for
// more.
func (r *recorder) takeModels(results <-chan sessionfile.Result) {
	for {
		select {
		case res := <-results:
			r.onModels(res)
		default:
			return
		}
	}
}

// onModels passes the models a read found to the session tracker.
func (r *recorder) onModels(res sessionfile.Result) {
	ms := r.models
	if res.Skipped != "" {
		ms.skipped[res.Skipped]++
	}
	ms.long += int64(res.LongLines)
	for _, name := range res.Models {
		ms.detected++
		m := event.Model{Provider: modelid.Provider(name, res.Agent), Name: name, Source: event.SourceSessionFile}
		r.sessions.SetModel(res.Session, m, res.Subagent)
	}
}

// health returns the counts for the health file, or nil when no session file is read.
func (ms *modelState) health() *health.Models {
	if ms.reader == nil {
		return nil
	}
	out := &health.Models{Files: len(ms.files), Detected: ms.detected, LongLines: ms.long}
	if len(ms.skipped) > 0 {
		out.Skipped = maps.Clone(ms.skipped)
	}
	return out
}

// submit queues f's read when it was written since the last one and modelReadEvery has passed.
// A full queue leaves f written, so the next flush tries again.
func (ms *modelState) submit(f *followedFile, now time.Time) {
	if !f.dirty || now.Sub(f.last) < modelReadEvery {
		return
	}
	if !ms.reader.Submit(f.job) {
		ms.skipped["busy"]++
		return
	}
	f.dirty, f.last = false, now
}
