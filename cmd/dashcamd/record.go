package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/proctree"
	"github.com/iSerganov/dashcam/internal/pipeline/session"
	"github.com/iSerganov/dashcam/internal/store"
	"github.com/iSerganov/dashcam/internal/store/chain"
)

// source sends decoded eslogger records until its context ends; eslogger.Supervisor is one.
type source interface {
	Run(ctx context.Context, out chan<- eslogger.Record)
	Stats() eslogger.Stats
}

// timing sets how often the recorder writes, retains and retries. Tests shorten it.
type timing struct {
	batch       int
	flushEvery  time.Duration
	retainEvery time.Duration
	healthEvery time.Duration
	retryWait   time.Duration
	tries       int
}

var defaultTiming = timing{
	batch: 1000, flushEvery: 250 * time.Millisecond, retainEvery: time.Hour, healthEvery: 10 * time.Second,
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
	running func() ([]proctree.Proc, error)
	logger  *slog.Logger
	now     func() time.Time

	host     string
	tree     *proctree.Tree
	sessions *session.Tracker
	entropy  *ulid.MonotonicEntropy
	restarts int64

	started, lastBatch, lastHealth time.Time
	lastEvents                     int64
}

func (r *recorder) run(ctx context.Context) (err error) {
	w, err := store.OpenWriter(ctx, r.cfg.dataDir, r.now)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.Close()) }()
	r.tree = proctree.New(r.cfg.agents)
	r.sessions = session.New(maxSessionPaths)
	r.entropy = ulid.Monotonic(rand.Reader, 0)
	r.started = r.now()
	r.health(ctx, false)
	r.seed(ctx)
	r.retain(ctx, w)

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
	err = r.loop(context.WithoutCancel(ctx), w, recs)
	r.health(ctx, err == nil)
	return err
}

// loop writes until recs is closed, which happens only after the source stopped, so every
// record it sent is written.
func (r *recorder) loop(ctx context.Context, w *store.Writer, recs <-chan eslogger.Record) error {
	flush := time.NewTicker(r.cfg.timing.flushEvery)
	defer flush.Stop()
	retain := time.NewTicker(r.cfg.timing.retainEvery)
	defer retain.Stop()
	healthTick := time.NewTicker(r.cfg.timing.healthEvery)
	defer healthTick.Stop()
	var batch []chain.Record
	for {
		var err error
		select {
		case rec, open := <-recs:
			if !open {
				return r.write(ctx, w, r.withSessions(batch, r.sessions.Flush))
			}
			if ev := r.attribute(&rec); ev != nil {
				batch = append(batch, ev)
			}
			if len(batch) >= r.cfg.timing.batch {
				err, batch = r.write(ctx, w, batch), nil
			}
		case <-flush.C:
			err, batch = r.write(ctx, w, r.withSessions(batch, r.sessions.Due)), nil
			r.seedAfterRestart(ctx)
		case <-retain.C:
			r.retain(ctx, w)
		case <-healthTick.C:
			r.health(ctx, false)
		}
		if err != nil {
			return err
		}
	}
}

// attribute returns rec's event with its session and lineage set, or nil when rec comes from no
// agent tree. It also keeps the session tracker in step with the tree. A session the event opens
// is applied before the event is counted, and one it closes after, so the last event of a session
// is counted in it.
func (r *recorder) attribute(rec *eslogger.Record) *event.Event {
	att, keep := r.tree.Keep(rec)
	changes := r.tree.Changes()
	r.applyChanges(changes, rec.Event.Time, true)
	var ev *event.Event
	if keep {
		ev = &rec.Event
		ev.Session = &event.Session{ID: att.SessionID, Agent: att.Agent, AgentPID: att.AgentPID}
		ev.Proc.Lineage = att.Lineage
		r.sessions.Observe(att.SessionID, ev)
	}
	r.applyChanges(changes, rec.Event.Time, false)
	return ev
}

// applyChanges passes the opened or the closed sessions of changes to the tracker.
func (r *recorder) applyChanges(changes []proctree.SessionChange, at time.Time, opened bool) {
	for _, c := range changes {
		if c.Opened == opened {
			r.sessions.Apply(c, at)
		}
	}
}

// withSessions returns batch followed by the session records that due makes ready now.
func (r *recorder) withSessions(batch []chain.Record, due func(time.Time) []*event.SessionRecord) []chain.Record {
	for _, rec := range due(r.now()) {
		batch = append(batch, rec)
	}
	return batch
}

// write stamps each event with an ID and the host, and appends the batch, trying again after a
// wait. It returns the last error once every try failed, so dashcamd exits and launchd restarts
// it, rather than dropping the batch.
func (r *recorder) write(ctx context.Context, w *store.Writer, batch []chain.Record) error {
	if len(batch) == 0 {
		return nil
	}
	for _, rec := range batch {
		if ev, isEvent := rec.(*event.Event); isEvent {
			id, err := ulid.New(ulid.Timestamp(ev.Time), r.entropy)
			if err != nil {
				return err
			}
			ev.ID, ev.Host = id.String(), r.host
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
		r.sessions.Apply(c, now)
	}
}

func (r *recorder) retain(ctx context.Context, w *store.Writer) {
	if _, _, err := w.Retain(ctx, r.now(), r.cfg.retention); err != nil {
		r.logger.ErrorContext(ctx, "removing old events failed", "err", err)
	}
}

// health rewrites the health file; stopped marks a clean stop. A failed write is logged only:
// recording matters more than reporting on it.
func (r *recorder) health(ctx context.Context, stopped bool) {
	now, st := r.now(), r.src.Stats()
	f := health.File{
		PID: os.Getpid(), Started: r.started, Written: now, LastBatch: r.lastBatch,
		Collector: health.Collector{
			State: string(st.State), Lines: st.Lines, Events: st.Events, Skipped: st.Skipped,
			DecodeErrors: st.DecodeErrors, Dropped: st.Dropped, Restarts: st.Restarts, LastLine: st.LastLine,
			Missing: st.Missing,
		},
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
