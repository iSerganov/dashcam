package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"net"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/collect/darwin/filehash"
	"github.com/iSerganov/dashcam/internal/collect/darwin/sessionfile"
	"github.com/iSerganov/dashcam/internal/control"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/merge"
	"github.com/iSerganov/dashcam/internal/pipeline/pathclass"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/pipeline/session"
	"github.com/iSerganov/dashcam/internal/pipeline/summary"
	"github.com/iSerganov/dashcam/internal/score"
	"github.com/iSerganov/dashcam/internal/service"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
	"github.com/iSerganov/dashcam/internal/version"
)

// source sends decoded eslogger records until its context ends; eslogger.Supervisor is one.
type source interface {
	Run(ctx context.Context, out chan<- eslogger.Record)
	Stats() eslogger.Stats
}

// timing sets how often the recorder writes, retains and retries. Tests shorten it.
type timing struct {
	batch       int
	pollEvery   time.Duration
	flushEvery  time.Duration
	retainEvery time.Duration
	healthEvery time.Duration
	retryWait   time.Duration
	tries       int
}

var defaultTiming = timing{
	batch: 1000, pollEvery: 250 * time.Millisecond, flushEvery: 250 * time.Millisecond, retainEvery: 10 * time.Minute, healthEvery: 10 * time.Second,
	retryWait: time.Second, tries: 3,
}

// maxSessionPaths is the most distinct paths a session record counts per category, so an agent
// that reads a huge tree cannot grow dashcamd's memory without bound.
const maxSessionPaths = 10_000

// recorder moves the events of agent process trees from a source into the store. Everything but
// the source runs on one goroutine, which owns the writer and the tree.
type recorder struct {
	cfg     config
	src     source
	net     network
	running func() ([]proctree.Proc, error)
	// lineage reads a process and its parents; nil where it cannot.
	lineage func(pid int) []proctree.Proc
	logger  *slog.Logger
	// log is the file launchd sends the logger's lines to, nil when dashcamd was started otherwise.
	log *os.File
	now func() time.Time
	// loc is the zone of the status reply's day and of the times its reasons write.
	loc *time.Location

	host     string
	tree     *proctree.Tree
	sessions *session.Tracker
	merger   *merge.Merger
	writes   *merge.Writes
	hasher   hasher
	pending  *pendingHashes
	// files reads session files for their model; nil where none can be read.
	files     modelReader
	models    *modelState
	summaries *summary.Tracker
	classes   *pathclass.Classifier
	scorer    *score.Engine
	entropy   *ulid.MonotonicEntropy
	restarts  int64
	netState  netState

	// readPeer reads who sent a request to pause or resume, and approved checks the user's
	// approval it brought. The control socket's goroutines call both.
	readPeer func(conn *net.UnixConn) (control.Peer, error)
	approved func(form control.Form) error
	// requests carries the requests to pause or resume to the recorder's goroutine.
	requests chan *pauseRequest
	// paused is the record that paused recording, nil while recording. Only the recorder's
	// goroutine sets it, and nothing changes a record once it is here.
	paused atomic.Pointer[event.PauseRecord]
	// lastPause is the last pause that ended.
	lastPause pauseSpan
	// refused counts the refused requests by their verdict.
	refused map[string]int64

	started, lastBatch, lastHealth time.Time
	lastEvents                     int64

	// readUsage reads a process's usage; nil where it cannot be read.
	readUsage func(pid int) (procUsage, bool)
	usage     map[int]usageSample
	lastUsage time.Time
}

func (r *recorder) run(ctx context.Context) (err error) {
	r.scorer, err = score.New(score.Config{
		DataDir: r.cfg.dataDir, Socket: r.cfg.socket, Install: service.Paths(), PID: os.Getpid(),
		Workspace: func(id string) string { return r.sessions.Workspace(id) },
	})
	if err != nil {
		return err
	}
	w, err := store.OpenWriter(ctx, r.cfg.dataDir, r.now)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	r.startPipeline()
	if err := r.endOpenPause(ctx, w); err != nil {
		return err
	}
	if err := r.endOpenSessions(ctx, w); err != nil {
		return err
	}
	r.started = r.now()
	r.health(ctx, false)
	defer r.startControl(ctx)()
	r.seed(ctx)
	r.retain(ctx, w)
	net, stopNet := r.startNetwork(ctx, w)
	defer stopNet()
	hashCtx, stopHashing := context.WithCancel(context.WithoutCancel(ctx))
	defer stopHashing()
	workers := results{hashes: r.startHashing(hashCtx)}
	modelCtx, stopModels := context.WithCancel(context.WithoutCancel(ctx))
	defer stopModels()
	workers.models = r.startModels(modelCtx)

	recs := make(chan eslogger.Record, r.cfg.timing.batch)
	srcCtx, stopSrc := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		r.src.Run(srcCtx, recs)
		close(recs)
	}()
	stopOnDone := context.AfterFunc(ctx, stopSrc)
	defer func() {
		stopOnDone()
		stopSrc()
		// Take what the source still sends, so it can stop.
		for range recs {
		}
	}()
	err = r.loop(context.WithoutCancel(ctx), w, recs, net, workers)
	r.health(ctx, err == nil)
	return err
}

// startPipeline makes the stages each event passes through, empty.
func (r *recorder) startPipeline() {
	r.tree = proctree.New(r.cfg.agents)
	r.sessions = session.New(maxSessionPaths)
	r.merger = merge.New(merge.DefaultWindow)
	r.writes = merge.NewWrites(merge.WriteWindow, maxSessionPaths)
	r.pending = newPendingHashes(r.hasher)
	r.models = newModelState(r.files)
	r.usage = map[int]usageSample{}
	r.summaries = summary.New()
	r.classes = pathclass.New()
	r.entropy = ulid.Monotonic(rand.Reader, 0)
	r.requests = make(chan *pauseRequest)
	r.refused = map[string]int64{}
}

// results are where the recorder's workers deliver, nil for a worker that does not run. The loop
// takes hashes as they come, and models at each flush.
type results struct {
	hashes <-chan filehash.Result
	models <-chan sessionfile.Result
}

// loop writes until recs is closed, which happens only after the source stopped, so every
// record it sent is written.
func (r *recorder) loop(
	ctx context.Context, w *store.Writer, recs <-chan eslogger.Record, net netChans, workers results,
) error {
	flush := time.NewTicker(r.cfg.timing.flushEvery)
	defer flush.Stop()
	retain := time.NewTicker(r.cfg.timing.retainEvery)
	defer retain.Stop()
	healthTick := time.NewTicker(r.cfg.timing.healthEvery)
	defer healthTick.Stop()
	var batch []chain.Record
	var err error
	for err == nil {
		select {
		case rec, open := <-recs:
			if !open {
				return r.finish(ctx, w, batch, workers)
			}
			batch, err = r.add(ctx, w, batch, r.attribute(&rec))
		case req := <-r.requests:
			batch, err = r.onRequest(ctx, w, batch, req)
		case res := <-workers.hashes:
			batch = appendEvents(batch, r.pending.done(res))
		case sample := <-net.bytes:
			r.onBytes(sample)
		case obs := <-net.names:
			r.onNames(obs)
		case <-net.poll:
			batch = appendEvents(batch, r.pollNet())
		case <-flush.C:
			err, batch = r.flush(ctx, w, batch, workers), nil
		case <-retain.C:
			r.retain(ctx, w)
		case <-healthTick.C:
			r.health(ctx, false)
		}
	}
	return err
}

// flush writes batch with what is due, and does what else is due at each flush.
func (r *recorder) flush(ctx context.Context, w *store.Writer, batch []chain.Record, workers results) error {
	err := r.write(ctx, w, r.withDue(r.endDuePause(batch), false))
	r.seedAfterRestart(ctx)
	r.sampleUsage()
	r.updateModels(workers.models)
	return err
}

// add appends events to batch, and writes the batch once it is full.
func (r *recorder) add(
	ctx context.Context, w *store.Writer, batch []chain.Record, events []*event.Event,
) ([]chain.Record, error) {
	batch = appendEvents(batch, events)
	if len(batch) < r.cfg.timing.batch {
		return batch, nil
	}
	return nil, r.write(ctx, w, batch)
}

// finish writes batch with everything still held, as dashcamd stops: the flows open now, the
// writes whose hashes have arrived, and the rest, which are released at once. The models already
// read reach their sessions first, so the last session records list them.
func (r *recorder) finish(ctx context.Context, w *store.Writer, batch []chain.Record, workers results) error {
	r.takeModels(workers.models)
	batch = appendEvents(appendEvents(batch, r.closeNet()), r.readyHashes(workers.hashes))
	return r.write(ctx, w, r.withDue(batch, true))
}

// attribute returns the events of rec that are ready to store: none when rec comes from no agent
// tree, is the open of a folder, or is held for repeats to join. When rec closes a session, the
// reads held for it come first, so they are written before the session's last record. It also keeps the session
// tracker and the summary counts in step with the tree. A session the event opens is applied
// before the event is counted, and one it closes after, so the last event of a session is
// counted in it.
func (r *recorder) attribute(rec *eslogger.Record) []*event.Event {
	att, keep := r.tree.Keep(rec)
	changes := r.tree.Changes()
	r.applyChanges(changes, &rec.Event, true)
	var ready []*event.Event
	if keep {
		ev := &rec.Event
		r.stampSession(ev, att)
		if ev.File != nil {
			ev.File.Class = r.classes.Classify(ev.File.Path, r.sessions.Workspace(att.SessionID))
		}
		ready = r.store(rec, ev)
	}
	var closing, flowEvents []*event.Event
	for _, c := range changes {
		if !c.Opened {
			closing = append(closing, r.merger.ReleaseSession(c.ID)...)
			closing = append(closing, r.writes.ReleaseSession(c.ID)...)
			r.forgetModels(c.ID)
		}
	}
	if closes(changes) {
		// The flows of a session's last process close now, so they count in its last record.
		flowEvents = r.pollNet()
	}
	r.applyChanges(changes, &rec.Event, false)
	return append(append(closing, ready...), flowEvents...)
}

func closes(changes []proctree.SessionChange) bool {
	for _, c := range changes {
		if !c.Opened {
			return true
		}
	}
	return false
}

func appendEvents(batch []chain.Record, events []*event.Event) []chain.Record {
	for _, ev := range events {
		batch = append(batch, ev)
	}
	return batch
}

// store scores ev, counts it and passes it to the merger, and returns the events ready to write.
// An open of a folder is only counted in the summary: it is not an event of the session. A
// scored event is above INFO, so the noise list, the cap and the merger all leave it be. An event
// a pause leaves out is still scored, since the rules follow what a session did.
func (r *recorder) store(rec *eslogger.Record, ev *event.Event) []*event.Event {
	isRead := ev.Kind == event.KindFileRead
	if isRead && rec.Directory {
		r.countFolder(ev)
		return nil
	}
	r.addDetail(rec, ev)
	r.scorer.Score(ev)
	if r.leftOut(ev) {
		return r.follow(rec, ev)
	}
	r.sessions.Observe(ev.Session.ID, ev)
	r.followSessionFile(ev)
	if isRead {
		r.summaries.Read(ev)
	}
	if count := r.countOnly(ev); count != nil {
		r.countEvent(rec, ev, count)
		return nil
	}
	r.writes.Observe(ev, rec.Start, rec.Truncates)
	if ev.Kind == event.KindFileWrite {
		return r.joinWrite(rec, ev)
	}
	var ready []*event.Event
	if ev.Kind == event.KindProcExit {
		ready = r.writes.ReleaseProcess(ev.Proc.PID)
	}
	if !r.storable(ev) {
		return ready
	}
	held, merged := r.merger.Add(ev)
	if merged {
		r.summaries.Merged(ev)
	}
	return append(ready, held...)
}

// countFolder counts the open of a folder in the summary, unless a pause leaves it out.
func (r *recorder) countFolder(ev *event.Event) {
	if !r.leftOut(ev) {
		r.summaries.Directory(ev)
	}
}

// joinWrite holds ev for the other writes of its open file, or, when ev is the close, returns the
// events ready to store: none when the write is past the cap, which leaves it unhashed too. No file is read while recording is paused, so none is hashed.
func (r *recorder) joinWrite(rec *eslogger.Record, ev *event.Event) []*event.Event {
	if !rec.FromClose {
		r.writes.Add(ev, rec.Start)
		return nil
	}
	closed := r.writes.Close(ev, rec.Start)
	if quiet(closed) && !r.storable(ev) {
		return nil
	}
	if r.paused.Load() != nil {
		return r.pending.skip(closed, event.HashPaused)
	}
	return r.pending.start(closed, rec.Version, r.now())
}

// follow keeps the pipeline in step with ev, which a pause leaves out of the store: the session's
// processes and the sizes of files. The exit of a process releases the R10 writes held for it.
func (r *recorder) follow(rec *eslogger.Record, ev *event.Event) []*event.Event {
	r.sessions.Follow(ev.Session.ID, ev)
	r.writes.Observe(ev, rec.Start, rec.Truncates)
	if ev.Kind == event.KindProcExit {
		return r.writes.ReleaseProcess(ev.Proc.PID)
	}
	return nil
}

// maxInfoPerMinute is the most INFO events of the cappable kinds a process stores in a minute, and,
// counted apart, the most changes to temporary files. The rest are counted in the minute's summary. It is a placeholder, to be tuned from a measured agent session.
const maxInfoPerMinute = 200

// countOnly returns the summary count for ev when ev is counted and not stored, or nil when it is
// stored: a folder listing, any event on a build's own files, or a read of a path on the noise list.
// A rename is a build's own only when both of its paths are.
func (r *recorder) countOnly(ev *event.Event) func(*event.Event) {
	if ev.File == nil || !quiet(ev) {
		return nil
	}
	switch {
	case ev.Kind == event.KindFileReaddir:
		return r.summaries.Listing
	case pathclass.IsBuildFile(ev.File.Path) && (ev.File.OldPath == "" || pathclass.IsBuildFile(ev.File.OldPath)):
		return r.summaries.BuildFile
	case ev.Kind == event.KindFileRead && pathclass.IsNoise(ev.File.Path, r.sessions.Workspace(ev.Session.ID)):
		return r.summaries.Noise
	}
	return nil
}

// countEvent counts ev in place of storing it. The writes of one open file count once, at its
// close. The sizes of files are still followed, except for a read, which does not change one.
func (r *recorder) countEvent(rec *eslogger.Record, ev *event.Event, count func(*event.Event)) {
	if ev.Kind != event.KindFileRead {
		r.writes.Observe(ev, rec.Start, rec.Truncates)
	}
	if ev.Kind != event.KindFileWrite || rec.FromClose {
		count(ev)
	}
}

// storable reports whether ev goes on to the store. An INFO event past the process's cap for
// the minute is counted in the summary instead. A repeat that the merger folds is storable
// without using the cap, since it adds no event.
func (r *recorder) storable(ev *event.Event) bool {
	if r.changesTemp(ev) {
		return r.summaries.AdmitTemp(ev, maxInfoPerMinute)
	}
	if !cappable(ev) {
		return true
	}
	return r.merger.Joins(ev) || r.summaries.Admit(ev, maxInfoPerMinute)
}

// changesTemp reports whether ev is a quiet change to a temporary file, which the cap may leave out.
// A rename is one only when both of its paths are temporary, so a file moved in or out is stored.
func (r *recorder) changesTemp(ev *event.Event) bool {
	if ev.File == nil || !changeKinds[ev.Kind] || ev.File.Class != event.PathTemp || !quiet(ev) {
		return false
	}
	return ev.File.OldPath == "" ||
		r.classes.Classify(ev.File.OldPath, r.sessions.Workspace(ev.Session.ID)) == event.PathTemp
}

// changeKinds are the kinds that change a file. The cap leaves them out only for temporary files.
var changeKinds = map[event.Kind]bool{
	event.KindFileCreate: true, event.KindFileWrite: true, event.KindFileDelete: true,
	event.KindFileRename: true, event.KindFileChmod: true, event.KindFileChown: true,
}

// cappableKinds are the kinds a cap may leave out for any file. Execs are always stored.
var cappableKinds = map[event.Kind]bool{
	event.KindFileRead: true, event.KindFileOpen: true, event.KindProcFork: true, event.KindProcExit: true,
}

// protectedClasses are the paths whose events are always stored.
var protectedClasses = map[event.PathClass]bool{
	event.PathSecret: true, event.PathAgentConfig: true, event.PathPersistence: true,
}

// cappable reports whether the cap may leave ev out.
func cappable(ev *event.Event) bool {
	return quiet(ev) && cappableKinds[ev.Kind]
}

// quiet reports whether ev may be left out at all: an INFO event, not about a protected path.
func quiet(ev *event.Event) bool {
	return ev.Level == event.LevelInfo && (ev.File == nil || !protectedClasses[ev.File.Class])
}

// applyChanges passes the opened or the closed sessions of changes, which ev brought, to the
// tracker and the scorer.
func (r *recorder) applyChanges(changes []proctree.SessionChange, ev *event.Event, opened bool) {
	for _, c := range changes {
		if c.Opened == opened {
			r.apply(c, ev.Time, ev)
		}
	}
}

// apply passes one session change to the tracker and the scorer. opener is the event that
// brought it, nil for a session found running.
func (r *recorder) apply(c proctree.SessionChange, at time.Time, opener *event.Event) {
	r.sessions.Apply(c, at)
	if !c.Opened {
		r.scorer.Close(c.ID)
		return
	}
	r.scorer.Open(c.ID, r.scoreSession(c.AgentPID, opener))
}

// lateGrace is how long after a window ends the recorder waits before it releases the window's
// reads and summary, since eslogger delivers an event some time after it happened. A repeat later
// than this starts a new event, and a late event of a written minute adds a second summary record.
const lateGrace = 2 * time.Second

// withDue returns batch followed by what is ready to write now: the merged reads and the held
// writes whose window ended, the closed writes that waited too long for their hash, the summary records of the minutes that ended, and the session
// records due. With final set, it returns all of them, as dashcamd stops.
func (r *recorder) withDue(batch []chain.Record, final bool) []chain.Record {
	now := r.now()
	settled := now.Add(-lateGrace)
	var (
		events    []*event.Event
		summaries []*event.SummaryRecord
		sessions  []*event.SessionRecord
	)
	if final {
		events = slices.Concat(r.merger.Flush(), r.writes.Flush(), r.pending.flush())
		summaries, sessions = r.summaries.Flush(), r.sessions.Flush(now)
	} else {
		events = slices.Concat(r.merger.Due(settled), r.writes.Due(settled), r.pending.due(now))
		summaries, sessions = r.summaries.Due(settled), r.sessions.Due(now)
	}
	slices.SortStableFunc(events, merge.Compare)
	for _, ev := range events {
		batch = append(batch, ev)
	}
	for _, rec := range summaries {
		batch = append(batch, rec)
	}
	for _, rec := range sessions {
		batch = append(batch, rec)
	}
	return batch
}

// write stamps each event with the host, and with an ID when scoring gave it none, and appends the batch, trying again after a
// wait. It returns the last error once every try failed, so dashcamd exits and launchd restarts
// it, rather than dropping the batch.
func (r *recorder) write(ctx context.Context, w *store.Writer, batch []chain.Record) error {
	if len(batch) == 0 {
		return nil
	}
	for _, rec := range batch {
		if ev, isEvent := rec.(*event.Event); isEvent {
			if ev.ID == "" {
				id, err := ulid.New(ulid.Timestamp(ev.Time), r.entropy)
				if err != nil {
					return err
				}
				ev.ID = id.String()
			}
			ev.Host = r.host
		}
	}
	var err error
	for try := 1; try <= r.cfg.timing.tries; try++ {
		if err = w.Append(ctx, batch...); err == nil {
			r.lastBatch = r.now()
			return nil
		}
		r.logger.ErrorContext(ctx, "writing events failed", "events", len(batch), "try", try, "err", err)
		if try < r.cfg.timing.tries {
			time.Sleep(r.cfg.timing.retryWait)
		}
	}
	return err
}

// seedAfterRestart seeds the tree again once eslogger has restarted, since what ran while it was
// down was never seen.
func (r *recorder) seedAfterRestart(ctx context.Context) {
	if restarts := r.src.Stats().Restarts; restarts != r.restarts {
		r.restarts = restarts
		r.seed(ctx)
	}
}

func (r *recorder) seed(ctx context.Context) {
	running, err := r.running()
	if err != nil {
		r.logger.WarnContext(ctx, "listing running processes failed; agents already running are missed", "err", err)
		return
	}
	r.tree.Seed(running)
	now := r.now()
	for _, c := range r.tree.Changes() {
		r.apply(c, now, nil)
	}
}

func (r *recorder) retain(ctx context.Context, w *store.Writer) {
	if _, err := w.Retain(ctx, r.now(), r.cfg.retention); err != nil {
		r.logger.ErrorContext(ctx, "removing old events failed", "err", err)
	}
	r.cutLog(ctx)
}

// health rewrites the health file; stopped marks a clean stop. A failed write is logged only:
// recording matters more than reporting on it.
func (r *recorder) health(ctx context.Context, stopped bool) {
	now, st := r.now(), r.src.Stats()
	f := health.File{
		PID: os.Getpid(), Version: version.String(), Started: r.started, Written: now, LastBatch: r.lastBatch,
		Paused: pausedHealth(r.paused.Load()), Refused: r.refused,
		Collector: health.Collector{
			State: string(st.State), Lines: st.Lines, Events: st.Events, Skipped: st.Skipped,
			DecodeErrors: st.DecodeErrors, Dropped: st.Dropped, LastDropped: st.LastDropped,
			Restarts: st.Restarts, LastLine: st.LastLine, Missing: st.Missing,
		},
		Network:   r.networkHealth(),
		Hashes:    r.pending.health(),
		Models:    r.models.health(),
		Filter:    health.Filter(r.tree.Counts()),
		Retention: health.RetentionOf(r.cfg.retention),
	}
	if secs := now.Sub(r.lastHealth).Seconds(); !r.lastHealth.IsZero() && secs > 0 {
		f.Collector.EventsPerSec = float64(st.Events-r.lastEvents) / secs
	}
	r.lastHealth, r.lastEvents = now, st.Events
	if stopped {
		f.Stopped = now
	}
	if err := health.Write(r.cfg.dataDir, &f); err != nil {
		r.logger.WarnContext(ctx, "writing the health file failed", "err", err)
	}
}
