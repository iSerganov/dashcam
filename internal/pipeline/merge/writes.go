package merge

import (
	"maps"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// WriteWindow is the longest a write is held without a close. A file kept open, such as a log,
// gets one event per window.
const WriteWindow = time.Minute

// writeKey is one open file: the process, told from a later one with the same PID by its start,
// and the path.
type writeKey struct {
	pid   int
	start int64
	path  string
}

func writeKeyOf(ev *event.Event, start time.Time) writeKey {
	return writeKey{pid: ev.Proc.PID, start: start.UnixNano(), path: ev.File.Path}
}

// generations keeps the entries set in the last two rounds of limit new keys: when the newer map
// is full, it becomes the older one and the entries of the round before are dropped.
type generations[K comparable, V any] struct {
	limit    int
	cur, old map[K]V
}

func newGenerations[K comparable, V any](limit int) generations[K, V] {
	return generations[K, V]{limit: limit, cur: map[K]V{}, old: map[K]V{}}
}

func (g *generations[K, V]) get(k K) (V, bool) {
	if v, ok := g.cur[k]; ok {
		return v, true
	}
	v, ok := g.old[k]
	return v, ok
}

func (g *generations[K, V]) set(k K, v V) {
	if _, in := g.cur[k]; !in && len(g.cur) >= g.limit {
		g.old, g.cur = g.cur, map[K]V{}
	}
	g.cur[k] = v
}

func (g *generations[K, V]) forget(k K) {
	delete(g.cur, k)
	delete(g.old, k)
}

func (g *generations[K, V]) deleteFunc(del func(K) bool) {
	keyOnly := func(k K, _ V) bool { return del(k) }
	maps.DeleteFunc(g.cur, keyOnly)
	maps.DeleteFunc(g.old, keyOnly)
}

// Writes joins the writes of one open file into one file.write, with the file's size before
// the writes and its stat after them. It is not safe for concurrent use.
type Writes struct {
	window time.Duration
	held   map[writeKey]*event.Event
	// before holds the size of each open file before its first write, while it is known.
	before generations[writeKey, int64]
	// sizes holds the last size seen of each path.
	sizes generations[string, int64]
}

// NewWrites returns a Writes that holds a write for at most window without a close. It remembers
// sizes for the last maxPaths to 2*maxPaths paths and open files.
func NewWrites(window time.Duration, maxPaths int) *Writes {
	return &Writes{
		window: window,
		held:   map[writeKey]*event.Event{},
		before: newGenerations[writeKey, int64](maxPaths),
		sizes:  newGenerations[string, int64](maxPaths),
	}
}

// Observe learns what ev, an event of a process created at start, says about its file's size. A
// create gives a size before of 0, and an open for writing the file's size at the open. An open
// that truncates gives the last size seen of the path instead, since its own stat can be of
// the emptied file. Any stat becomes the last size seen of its path.
func (w *Writes) Observe(ev *event.Event, start time.Time, truncates bool) {
	if ev.File == nil {
		return
	}
	k := writeKeyOf(ev, start)
	switch {
	case ev.Kind == event.KindFileCreate:
		w.before.set(k, 0)
	case ev.Kind == event.KindFileOpen && truncates:
		if size, known := w.sizes.get(k.path); known {
			w.before.set(k, size)
		}
	case ev.Kind == event.KindFileOpen && ev.File.Stat != nil:
		w.before.set(k, ev.File.Stat.Size)
	}
	if ev.File.Stat != nil {
		w.sizes.set(k.path, ev.File.Stat.Size)
	}
}

// Add takes a file.write of a process created at start that is not a close. The first write of
// an open file is held, with the size before it when known, and later writes raise its count.
func (w *Writes) Add(ev *event.Event, start time.Time) {
	k := writeKeyOf(ev, start)
	first, held := w.held[k]
	if !held {
		w.held[k] = w.withSizeBefore(k, ev)
		return
	}
	first.Count = max(first.Count, 1) + 1
	takeStat(first, ev)
}

// Close takes the file.write of a close by a process created at start, and returns the event
// ready to store: the held write, completed with the file's stat at the close, or the close
// itself when no write is held.
func (w *Writes) Close(ev *event.Event, start time.Time) *event.Event {
	k := writeKeyOf(ev, start)
	first, held := w.held[k]
	if held {
		takeStat(first, ev)
	} else {
		first = w.withSizeBefore(k, ev)
	}
	delete(w.held, k)
	w.before.forget(k)
	return first
}

// Due releases the writes held for the window or longer by now, oldest first. A later write of
// the same open file starts a new event, whose size before is this one's size after.
func (w *Writes) Due(now time.Time) []*event.Event {
	return w.releaseEnded(func(ev *event.Event) bool { return !ev.Time.Add(w.window).After(now) })
}

// ReleaseProcess releases the writes of the process pid, which exited, oldest first.
func (w *Writes) ReleaseProcess(pid int) []*event.Event {
	w.before.deleteFunc(func(k writeKey) bool { return k.pid == pid })
	return release(w.held, func(ev *event.Event) bool { return ev.Proc.PID == pid })
}

// ReleaseSession releases the writes of one session, oldest first, so that they are written
// before the session's last record.
func (w *Writes) ReleaseSession(id string) []*event.Event {
	return release(w.held, func(ev *event.Event) bool { return ev.Session != nil && ev.Session.ID == id })
}

// Flush releases every held write, oldest first. As after Due, a later write of the same open file
// starts a new event.
func (w *Writes) Flush() []*event.Event {
	return w.releaseEnded(func(*event.Event) bool { return true })
}

// releaseEnded releases the held writes that end, and keeps each one's size after as the size before the
// next write of the same open file.
func (w *Writes) releaseEnded(ends func(*event.Event) bool) []*event.Event {
	for k, ev := range w.held {
		if ends(ev) && ev.File.Stat != nil {
			w.before.set(k, ev.File.Stat.Size)
		}
	}
	return release(w.held, ends)
}

func (w *Writes) withSizeBefore(k writeKey, ev *event.Event) *event.Event {
	if size, known := w.before.get(k); known {
		ev.File.SizeBefore = &size
	}
	return ev
}

func takeStat(first, ev *event.Event) {
	if ev.File.Stat != nil {
		first.File.Stat = ev.File.Stat
	}
}
