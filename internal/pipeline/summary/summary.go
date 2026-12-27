// Package summary counts what the recorder leaves out of the log, per process and minute, so a
// process that opens 40,000 files in a minute shows how many reads were dropped rather than
// vanishing into one merged event, and one that opens thousands of connections shows how many
// went past the cap.
package summary

import (
	"cmp"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

type key struct {
	pid       int
	minute    time.Time
	sessionID string
}

type counts struct {
	process                                               string
	reads, merged, directories, netDropped, noise, capped int
	listings, buildFiles                                  int
	// stored counts the INFO events Admit let through, and storedTemp those of AdmitTemp.
	stored, storedTemp int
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

// NetDropped counts a net.connect event of ev's process left out over the cap.
func (t *Tracker) NetDropped(ev *event.Event) {
	t.of(ev).netDropped++
}

// Noise counts a read of a library, locale or runtime file that was not stored.
func (t *Tracker) Noise(ev *event.Event) {
	t.of(ev).noise++
}

// Listing counts a listing of a folder that was not stored.
func (t *Tracker) Listing(ev *event.Event) {
	t.of(ev).listings++
}

// BuildFile counts an event on a file in a build's own folders that was not stored.
func (t *Tracker) BuildFile(ev *event.Event) {
	t.of(ev).buildFiles++
}

// Admit reports whether ev may be stored under a cap of limit INFO events per process and
// minute. It counts ev as stored when it may be, and as capped when it may not.
func (t *Tracker) Admit(ev *event.Event, limit int) bool {
	c := t.of(ev)
	return c.admit(&c.stored, limit)
}

// AdmitTemp is Admit for a change to a temporary file. It has a limit of its own, so a process
// that read many files still has its first changes stored.
func (t *Tracker) AdmitTemp(ev *event.Event, limit int) bool {
	c := t.of(ev)
	return c.admit(&c.storedTemp, limit)
}

func (c *counts) admit(stored *int, limit int) bool {
	if *stored >= limit {
		c.capped++
		return false
	}
	*stored++
	return true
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
		if c.merged+c.directories+c.netDropped+c.noise+c.capped+c.listings+c.buildFiles > 0 {
			out = append(out, &event.SummaryRecord{
				RecordType: event.RecordTypeSummary, Window: event.WindowMinute, Start: k.minute,
				SessionID: k.sessionID, PID: k.pid, Process: c.process,
				Reads: c.reads, Merged: c.merged, Directories: c.directories, NetDropped: c.netDropped,
				Noise: c.noise, Capped: c.capped, Listings: c.listings, BuildFiles: c.buildFiles,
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
		c = &counts{process: processName(&ev.Proc)}
		t.windows[k] = c
	}
	return c
}

// processName is the base name of p's executable or, for a network event, which carries no
// executable, the name in the first entry of its lineage, "name pid".
func processName(p *event.Proc) string {
	if p.Exe == "" && len(p.Lineage) > 0 {
		if i := strings.LastIndexByte(p.Lineage[0], ' '); i > 0 {
			return p.Lineage[0][:i]
		}
	}
	return filepath.Base(p.Exe)
}
