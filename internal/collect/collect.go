// Package collect holds what every collector delivers to dashcamd, whatever the operating system:
// the events it saw, the bytes of each network flow, and the state it is in.
package collect

import (
	"net/netip"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// Record is one event as a collector delivers it. Event has no ID, host or chain fields yet:
// dashcamd sets them when it writes the event.
type Record struct {
	Event event.Event
	// Seq numbers the source's events, so a gap in it means that some were dropped. On macOS it
	// is eslogger's global_seq_num.
	Seq uint64
	// PIDVersion is the process's audit-token version on macOS. It changes on every exec, so it
	// cannot tell a reused PID from a process that ran another program; Start can.
	PIDVersion int
	// Start is when the acting process was created. It stays the same across exec, and differs
	// for a later process that got the same PID. It is zero when the source gave none.
	Start time.Time
	// Script is the script a shebang line ran, set on exec only.
	Script string
	// Directory is true for an open of a folder, which is the system walking a path, not a read
	// of content. The recorder counts it and does not store it.
	Directory bool
	// Truncates is true for an open with O_TRUNC, which empties the file it opens.
	Truncates bool
	// FromClose is true for the file.write of a close, which ends the writes of one open.
	FromClose bool
	// Version is which file the event's stat describes, and which content of it; nil when the
	// event had no stat. It is not stored.
	Version *FileVersion
}

// FileVersion tells one file from another by its device and inode, and one content of it from
// another by its size and mtime.
type FileVersion struct {
	Size  int64
	Dev   int64
	Ino   uint64
	Mtime time.Time
}

// State says what a collector is doing.
type State string

// The states Stats reports.
const (
	StateStarting   State = "starting"
	StateRunning    State = "running"
	StateRestarting State = "restarting"
	// StateNoFullDiskAccess means eslogger refused to start because dashcamd lacks Full Disk Access.
	StateNoFullDiskAccess State = "no_full_disk_access"
)

// Stats is a snapshot of a collector's state and counts.
type Stats struct {
	State State
	// Lines counts every line or message read; each one ends as an event, a skipped line or a
	// decode error.
	Lines, Events, Skipped, DecodeErrors int64
	// Dropped counts the events the OS dropped before the collector read them. LastDropped is when the latest of them were missed, zero when none were.
	Dropped     int64
	LastDropped time.Time
	Restarts    int64
	LastLine    time.Time
	// Subscribed and Missing are the wanted events this machine offers and the ones it does not.
	Subscribed, Missing []string
}

// Flow is one network flow's byte counts as of one sample. The counts are totals since the flow
// began, and a flow that ended between two samples is never reported.
type Flow struct {
	PID           int
	Proto         string
	Local, Remote netip.AddrPort
	In, Out       int64
}
