// Package summary counts what the recorder leaves out of the log, per process and minute, so a
// process that opens 40,000 files in a minute shows how many reads were dropped rather than
// vanishing into one merged event.
package summary

import (
	"cmp"
	"path/filepath"
	"slices"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

type key struct {
	pid       int
	minute    time.Time
	sessionID string
}

type counts struct {
	process                    string
	reads, merged, directories int
}

// Tracker counts the quiet file reads of each process in the minute they happen. It is not safe
// for concurrent use.
type Tracker struct {
	windows map[key]*counts
}

// New returns an empty Tracker.
func New() *Tracker {
	return &Tracker{windows: map[key]*counts{}}
}

// Read counts a file read of ev's process, stored or merged into another event.
func (t *Tracker) Read(ev *event.Event) {
	t.of(ev).reads++
}

// Merged counts a read that was folded into the count of an earlier stored event.
func (t *Tracker) Merged(ev *event.Event) {
	t.of(ev).merged++
}

// Directory counts an open of a folder that was not stored. It is not a read.
func (t *Tracker) Directory(ev *event.Event) {
	t.of(ev).directories++
}

// Due returns the records of the minutes that ended before now, and forgets those minutes. A
// minute in which nothing was left out gets no record. The records come ordered by minute, then
// PID.
func (t *Tracker) Due(now time.Time) []*event.SummaryRecord {
	return t.release(func(k key) bool { return !k.minute.Add(time.Minute).After(now) })
}

// Flush returns the records of every minute, ended or not, and forgets them. dashcamd calls it
// when it stops.
func (t *Tracker) Flush() []*event.SummaryRecord {
	return t.release(func(key) bool { return true })
}

func (t *Tracker) release(ended func(key) bool) []*event.SummaryRecord {
	var out []*event.SummaryRecord
	for k, c := range t.windows {
		if !ended(k) {
			continue
		}
		delete(t.windows, k)
		if c.merged+c.directories > 0 {
			out = append(out, &event.SummaryRecord{
				RecordType: event.RecordTypeSummary, Window: event.WindowMinute, Start: k.minute,
				SessionID: k.sessionID, PID: k.pid, Process: c.process,
				Reads: c.reads, Merged: c.merged, Directories: c.directories,
			})
		}
	}
	slices.SortFunc(out, func(a, b *event.SummaryRecord) int {
		return cmp.Or(a.Start.Compare(b.Start), cmp.Compare(a.PID, b.PID))
	})
	return out
}

func (t *Tracker) of(ev *event.Event) *counts {
	k := key{pid: ev.Proc.PID, minute: ev.Time.Truncate(time.Minute)}
	if ev.Session != nil {
		k.sessionID = ev.Session.ID
	}
	c := t.windows[k]
	if c == nil {
		c = &counts{process: filepath.Base(ev.Proc.Exe)}
		t.windows[k] = c
	}
	return c
}
