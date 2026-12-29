package main

import (
	"context"
	"maps"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/collect/filehash"
	"github.com/iSerganov/dashcam/internal/event"
	"github.com/iSerganov/dashcam/internal/health"
	"github.com/iSerganov/dashcam/internal/pipeline/gitdiff"
)

// hashWait is how long a closed write waits for its hash before it is stored as busy.
const hashWait = 5 * time.Second

// hasher hashes written files on its own goroutines; filehash.Pool is one.
type hasher interface {
	Submit(j filehash.Job) bool
	Results() <-chan filehash.Result
	Run(ctx context.Context)
}

// Hash workers and queue length: placeholders, to be set from a measured agent session.
const hashWorkers, hashQueue = 2, 256

func newHasher() hasher {
	return filehash.New(hashWorkers, hashQueue, filehash.MaxSize, gitdiff.Count)
}

// startHashing starts the hash workers, and returns where their results arrive: nil, which the
// loop never selects, when there are none. Nothing waits for the workers to stop, since one can
// be inside a read that does not return.
func (r *recorder) startHashing(ctx context.Context) <-chan filehash.Result {
	if r.hasher == nil {
		return nil
	}
	go r.hasher.Run(ctx)
	return r.hasher.Results()
}

// readyHashes completes the writes whose results have already arrived, without waiting for more.
func (r *recorder) readyHashes(hashResults <-chan filehash.Result) []*event.Event {
	var out []*event.Event
	for {
		select {
		case res := <-hashResults:
			out = append(out, r.pending.done(res)...)
		default:
			return out
		}
	}
}

// waitingWrite is a closed write waiting for the hash of its file since a time.
type waitingWrite struct {
	ev    *event.Event
	since time.Time
}

// pendingHashes holds the closed writes whose files are being hashed, and counts the outcomes.
// It lives on the recorder's goroutine, so the events it holds are never shared with a worker. A
// write it holds is stored when its hash arrives, so it can come after its process's proc.exit
// or its session's last record. Each event names its session, so only the file order changes.
type pendingHashes struct {
	pool    hasher
	last    uint64
	pending map[uint64]waitingWrite
	hashed  int64
	skipped map[event.HashSkip]int64
	// diffed and diffSkipped count the line counts of workspace files, done and left out.
	diffed      int64
	diffSkipped map[string]int64
}

func newPendingHashes(pool hasher) *pendingHashes {
	return &pendingHashes{
		pool: pool, pending: map[uint64]waitingWrite{}, skipped: map[event.HashSkip]int64{}, diffSkipped: map[string]int64{},
	}
}

// start sends the file of ev, a closed write of version v, to be hashed, and returns the events
// ready to store. ev waits for its hash, unless there is nothing to hash it with or against: no
// pool, no version, or a path the OS cut short. A secret is stored at once without a hash, and a
// full queue stores the write at once as busy.
func (h *pendingHashes) start(ev *event.Event, v *collect.FileVersion, now time.Time) []*event.Event {
	switch {
	case h.pool == nil || v == nil || ev.File.PathTruncated:
		return []*event.Event{ev}
	case ev.File.Class == event.PathSecret:
		return h.skip(ev, event.HashSecret)
	}
	h.last++
	job := filehash.Job{
		Key: h.last, Path: ev.File.Path, Want: *v, Deadline: now.Add(hashWait), Diff: countsLines(ev.File),
	}
	if !h.pool.Submit(job) {
		return h.skip(ev, event.HashBusy)
	}
	h.pending[h.last] = waitingWrite{ev: ev, since: now}
	return nil
}

// done completes the write res is for, and returns it. A result for a write already stored as
// busy is dropped.
func (h *pendingHashes) done(res filehash.Result) []*event.Event {
	p, ok := h.pending[res.Key]
	if !ok {
		return nil
	}
	delete(h.pending, res.Key)
	p.ev.File.Quarantined, p.ev.File.Diff = res.Quarantined, res.Diff
	switch {
	case res.Diff != nil:
		h.diffed++
	case res.DiffSkipped != "":
		h.diffSkipped[res.DiffSkipped]++
	}
	if res.Skipped != "" {
		return h.skip(p.ev, res.Skipped)
	}
	p.ev.File.SHA256 = res.SHA256
	h.hashed++
	return []*event.Event{p.ev}
}

// due returns the writes that waited hashWait by now, as busy.
func (h *pendingHashes) due(now time.Time) []*event.Event {
	return h.giveUp(func(p waitingWrite) bool { return !p.since.Add(hashWait).After(now) })
}

// flush returns every waiting write, as busy, as dashcamd stops.
func (h *pendingHashes) flush() []*event.Event {
	return h.giveUp(func(waitingWrite) bool { return true })
}

// health returns the counts for the health file, or nil when nothing is hashed.
func (h *pendingHashes) health() *health.Hashes {
	if h.pool == nil {
		return nil
	}
	out := &health.Hashes{Hashed: h.hashed, Skipped: make(map[string]int64, len(h.skipped)), Diffed: h.diffed}
	for reason, n := range h.skipped {
		out.Skipped[string(reason)] = n
	}
	if len(h.diffSkipped) > 0 {
		out.DiffSkipped = maps.Clone(h.diffSkipped)
	}
	return out
}

// countsLines reports whether the lines of a write to f are counted: f is in the workspace, and
// not in a folder of installed packages or in git's own folder, whose files git does not track
// and whose writes come by the thousand.
func countsLines(f *event.File) bool {
	return f.Class == event.PathWorkspace && !strings.Contains(f.Path, "/node_modules/") && !strings.Contains(f.Path, "/.git/")
}

func (h *pendingHashes) giveUp(ends func(waitingWrite) bool) []*event.Event {
	var out []*event.Event
	for key, p := range h.pending {
		if ends(p) {
			delete(h.pending, key)
			out = append(out, h.skip(p.ev, event.HashBusy)...)
		}
	}
	return out
}

func (h *pendingHashes) skip(ev *event.Event, reason event.HashSkip) []*event.Event {
	ev.File.HashSkipped = reason
	h.skipped[reason]++
	return []*event.Event{ev}
}
