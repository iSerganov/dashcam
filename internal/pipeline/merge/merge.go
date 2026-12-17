// Package merge folds repeated file events into one event with a count. An agent that runs
// "git status" reads the same files again and again, and an editor writes one file in many
// calls; storing each event fills the log with noise.
package merge

import (
	"cmp"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// DefaultWindow is how long after a read the same process's reads of the same path are folded
// into it. No tool call is known yet to give the window a better edge.
const DefaultWindow = time.Second

type key struct {
	pid       int
	sessionID string
	kind      event.Kind
	path      string
}

func keyOf(ev *event.Event) key {
	k := key{pid: ev.Proc.PID, kind: ev.Kind, path: ev.File.Path}
	if ev.Session != nil {
		k.sessionID = ev.Session.ID
	}
	return k
}

// Merger holds each read it may still fold repeats into. It is not safe for concurrent use.
type Merger struct {
	window time.Duration
	held   map[key]*event.Event
}

// New returns a Merger that folds a repeat into the first read when it comes less than window
// after it.
func New(window time.Duration) *Merger {
	return &Merger{window: window, held: map[key]*event.Event{}}
}

// Add takes ev and returns the events that are ready to store, and whether ev was folded into an
// event already held. An event that is not a plain read is ready at once. A read is held, so
// that repeats can join it: a repeat inside the window raises the held event's Count and is
// dropped, and a repeat after the window releases the held event and is held in its place.
//
// Only events at INFO are merged, so no event that matters is ever folded into another. That
// holds only while scoring runs before Add: until it does, every event is at INFO. The held event
// keeps the time of the first read.
func (m *Merger) Add(ev *event.Event) (ready []*event.Event, merged bool) {
	if !mergeable(ev) {
		return []*event.Event{ev}, false
	}
	k := keyOf(ev)
	if first := m.held[k]; first != nil {
		if m.Joins(ev) {
			first.Count = max(first.Count, 1) + 1
			return nil, true
		}
		ready = append(ready, first)
	}
	m.held[k] = ev
	return ready, false
}

// Joins reports whether Add would fold ev into an event it holds, without changing anything.
func (m *Merger) Joins(ev *event.Event) bool {
	if !mergeable(ev) {
		return false
	}
	first := m.held[keyOf(ev)]
	return first != nil && ev.Time.Before(first.Time.Add(m.window))
}

func mergeable(ev *event.Event) bool {
	return ev.Kind == event.KindFileRead && ev.Level == event.LevelInfo && ev.File != nil
}

// Due releases the held events whose window has ended by now, oldest first.
func (m *Merger) Due(now time.Time) []*event.Event {
	return m.release(func(ev *event.Event) bool { return !ev.Time.Add(m.window).After(now) })
}

// ReleaseSession releases the held events of one session, oldest first, so that they are written
// before the session's last record.
func (m *Merger) ReleaseSession(id string) []*event.Event {
	return m.release(func(ev *event.Event) bool { return ev.Session != nil && ev.Session.ID == id })
}

// Flush releases every held event, oldest first.
func (m *Merger) Flush() []*event.Event {
	return m.release(func(*event.Event) bool { return true })
}

func (m *Merger) release(ends func(*event.Event) bool) []*event.Event {
	return release(m.held, ends)
}

// release removes the held events that ends accepts and returns them, oldest first.
func release[K comparable](held map[K]*event.Event, ends func(*event.Event) bool) []*event.Event {
	var out []*event.Event
	for k, ev := range held {
		if ends(ev) {
			out = append(out, ev)
			delete(held, k)
		}
	}
	slices.SortFunc(out, Compare)
	return out
}

// Compare orders released file events by time, then PID, then path, so the events of two
// releases can be put in one order.
func Compare(a, b *event.Event) int {
	return cmp.Or(a.Time.Compare(b.Time), cmp.Compare(a.Proc.PID, b.Proc.PID), cmp.Compare(a.File.Path, b.File.Path))
}
