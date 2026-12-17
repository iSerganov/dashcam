// Package eslogger turns the JSON lines Apple's eslogger prints into Dashcam events. The kind
// each eslogger event becomes is listed in doc/phase-0.md, decision D7.
package eslogger

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/iSerganov/dashcam/internal/event"
)

// Source is the event source of every record this package decodes.
const Source = "darwin.eslogger"

// ErrUnknownEvent is returned for an eslogger event this package has no decoder for.
var ErrUnknownEvent = errors.New("eslogger: unknown event")

// ErrNotOneEvent is returned for a message whose "event" object does not hold exactly one event.
var ErrNotOneEvent = errors.New("eslogger: a message must hold exactly one event")

// FieldError is returned for a known event whose message or payload has a field that is missing
// or of the wrong type. It never holds the line itself, which can hold paths and command lines.
type FieldError struct {
	Event string
	Err   error
}

func (e *FieldError) Error() string {
	return fmt.Sprintf("eslogger: %s event: %v", e.Event, e.Err)
}

func (e *FieldError) Unwrap() error {
	return e.Err
}

// Record is one decoded eslogger message. Event has no ID, host or chain fields yet: dashcamd
// sets them when it writes the event.
type Record struct {
	Event event.Event
	// Seq is eslogger's global_seq_num; a gap in it means Endpoint Security dropped events.
	Seq uint64
	// PIDVersion is the process's audit-token version. It changes on every exec, so it cannot tell
	// a reused PID from a process that ran another program; Start can.
	PIDVersion int
	// Start is when the acting process was created. It stays the same across exec, and differs
	// for a later process that got the same PID. It is zero when eslogger gave none.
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

// Decode turns one eslogger line into a Record. It returns false, with no error, for a message
// Dashcam does not store, such as the close of a file that was not modified.
//
// An error is a *json.SyntaxError for a line that is not JSON, ErrNotOneEvent, ErrUnknownEvent,
// or a *FieldError.
func Decode(line []byte) (Record, bool, error) {
	var m message
	// After a field of the wrong type, Unmarshal still fills the others, so the event is known.
	envelopeErr := json.Unmarshal(line, &m)
	if _, notJSON := errors.AsType[*json.SyntaxError](envelopeErr); notJSON {
		return Record{}, false, envelopeErr
	}
	name, raw, err := m.onlyEvent()
	if err != nil {
		return Record{}, false, err
	}
	decodeEvent, known := decoders[name]
	if !known {
		return Record{}, false, fmt.Errorf("%w %q", ErrUnknownEvent, name)
	}
	if envelopeErr != nil {
		return Record{}, false, &FieldError{Event: name, Err: envelopeErr}
	}
	rec, keep, err := m.decode(raw, decodeEvent)
	if err != nil {
		return Record{}, false, &FieldError{Event: name, Err: err}
	}
	return rec, keep, nil
}

// decodeFunc fills rec from one event's payload, and returns false when the event is not stored.
type decodeFunc func(raw json.RawMessage, rec *Record) (bool, error)

var decoders = map[string]decodeFunc{
	"exec": decodeExec,
	"fork": decodeFork,
	"exit": decodeExit,

	"open":     decodeOpen,
	"close":    decodeClose,
	"write":    fileAt(event.KindFileWrite, (*Record).setFileStat),
	"create":   decodeCreate,
	"unlink":   fileAt(event.KindFileDelete, (*Record).setFile),
	"rename":   decodeRename,
	"setmode":  fileAt(event.KindFileChmod, (*Record).setFile),
	"setowner": fileAt(event.KindFileChown, (*Record).setFile),
	"readdir":  fileAt(event.KindFileReaddir, (*Record).setFile),

	"sudo":                    userChange(event.KindPrivSudo),
	"su":                      userChange(event.KindPrivSu),
	"setuid":                  decodeSetuid,
	"authorization_judgement": requestedBy(event.KindPrivAuth),
	"tcc_modify":              requestedBy(event.KindPrivTCC),

	"btm_launch_item_add":  decodeLaunchItemAdd,
	"kextload":             procOnly(event.KindOSKext),
	"get_task":             decodeTaskAccess,
	"trace":                decodeTaskAccess,
	"remote_thread_create": decodeTaskAccess,
	"screensharing_attach": procOnly(event.KindOSScreen),
}

type message struct {
	Time    time.Time                  `json:"time"`
	Seq     uint64                     `json:"global_seq_num"`
	Process process                    `json:"process"`
	Event   map[string]json.RawMessage `json:"event"`
}

func (m *message) onlyEvent() (string, json.RawMessage, error) {
	if len(m.Event) == 1 {
		for name, raw := range m.Event {
			return name, raw, nil
		}
	}
	return "", nil, ErrNotOneEvent
}

func (m *message) decode(raw json.RawMessage, decodeEvent decodeFunc) (Record, bool, error) {
	if m.Time.IsZero() {
		return Record{}, false, errMissing("time")
	}
	if m.Process.AuditToken.PID == 0 {
		return Record{}, false, errMissing("process.audit_token.pid")
	}
	rec := Record{
		Event: event.Event{
			RecordType: event.RecordTypeEvent,
			Time:       m.Time,
			Source:     Source,
			Proc:       m.Process.proc(),
		},
		Seq:        m.Seq,
		PIDVersion: m.Process.AuditToken.PIDVersion,
		Start:      m.Process.StartTime.Time,
	}
	keep, err := decodeEvent(raw, &rec)
	return rec, keep, err
}

type process struct {
	AuditToken struct {
		PID        int `json:"pid"`
		PIDVersion int `json:"pidversion"`
		EUID       int `json:"euid"`
	} `json:"audit_token"`
	PPID       int       `json:"ppid"`
	Executable file      `json:"executable"`
	SigningID  string    `json:"signing_id"`
	TeamID     string    `json:"team_id"`
	StartTime  startTime `json:"start_time"`
}

// startTime is a time.Time that stays zero when the JSON value is not an RFC 3339 time, so a
// start_time in an unexpected format does not make the whole event fail to decode.
type startTime struct{ time.Time }

func (t *startTime) UnmarshalJSON(b []byte) error {
	var v time.Time
	if json.Unmarshal(b, &v) == nil {
		t.Time = v
	}
	return nil
}

func (p *process) proc() event.Proc {
	return event.Proc{
		PID:       p.AuditToken.PID,
		PPID:      p.PPID,
		Exe:       p.Executable.Path,
		SigningID: p.SigningID,
		TeamID:    p.TeamID,
		UID:       p.AuditToken.EUID,
	}
}

type file struct {
	Path      string    `json:"path"`
	Truncated bool      `json:"path_truncated"`
	Stat      *fileStat `json:"stat"`
}

type fileStat struct {
	Size  int64     `json:"st_size"`
	Mode  uint32    `json:"st_mode"`
	UID   int       `json:"st_uid"`
	GID   int       `json:"st_gid"`
	Dev   int64     `json:"st_dev"`
	Ino   uint64    `json:"st_ino"`
	Mtime time.Time `json:"st_mtimespec"`
}

// Mode bits of stat(2): the file-type field and its value for a folder.
const (
	modeTypeMask = 0o170000
	modeDir      = 0o040000
)

func (f file) isDir() bool {
	return f.Stat != nil && f.Stat.Mode&modeTypeMask == modeDir
}

func (f file) stat() *event.FileStat {
	if f.Stat == nil {
		return nil
	}
	return &event.FileStat{Size: f.Stat.Size, Mode: f.Stat.Mode, UID: f.Stat.UID, GID: f.Stat.GID}
}

func (f file) version() *FileVersion {
	if f.Stat == nil {
		return nil
	}
	return &FileVersion{Size: f.Stat.Size, Dev: f.Stat.Dev, Ino: f.Stat.Ino, Mtime: f.Stat.Mtime}
}

func errMissing(field string) error {
	return fmt.Errorf("%s is missing", field)
}

func payload[T any](raw json.RawMessage) (T, error) {
	var p T
	err := json.Unmarshal(raw, &p)
	return p, err
}

func decodeExec(raw json.RawMessage, rec *Record) (bool, error) {
	p, err := payload[struct {
		Target process  `json:"target"`
		Args   []string `json:"args"`
		Cwd    file     `json:"cwd"`
		Script *file    `json:"script"`
	}](raw)
	if err != nil {
		return false, err
	}
	if p.Target.AuditToken.PID == 0 {
		return false, errMissing("target.audit_token.pid")
	}
	rec.Event.Kind = event.KindProcExec
	rec.setProc(&p.Target)
	rec.Event.Proc.Args = redactArgs(p.Args)
	rec.Event.Proc.Cwd = p.Cwd.Path
	if p.Script != nil {
		rec.Script = p.Script.Path
	}
	return true, nil
}

// decodeFork records the child, whose PPID is the parent, so lineage reads from child to parent.
func decodeFork(raw json.RawMessage, rec *Record) (bool, error) {
	p, err := payload[struct {
		Child process `json:"child"`
	}](raw)
	if err != nil {
		return false, err
	}
	if p.Child.AuditToken.PID == 0 {
		return false, errMissing("child.audit_token.pid")
	}
	rec.Event.Kind = event.KindProcFork
	rec.setProc(&p.Child)
	return true, nil
}

// Parts of a wait status, from sys/wait.h: the low 7 bits hold the signal that ended the
// process, 0 when it exited, and the next 8 bits hold its exit code.
const (
	waitSignalMask = 0x7f
	waitStopped    = 0x7f
	waitCodeShift  = 8
	waitCodeMask   = 0xff
)

// decodeExit reads the wait status in "stat" as an exit code or a signal, and the run time
// from the process's start.
func decodeExit(raw json.RawMessage, rec *Record) (bool, error) {
	p, err := payload[struct {
		Status *int `json:"stat"`
	}](raw)
	if err != nil {
		return false, err
	}
	rec.Event.Kind = event.KindProcExit
	exit := event.Exit{}
	if p.Status != nil {
		switch sig := *p.Status & waitSignalMask; sig {
		case 0:
			code := *p.Status >> waitCodeShift & waitCodeMask
			exit.Code = &code
		case waitStopped:
		default:
			exit.Signal = sig
		}
	}
	if !rec.Start.IsZero() && rec.Event.Time.After(rec.Start) {
		exit.RunMS = rec.Event.Time.Sub(rec.Start).Milliseconds()
	}
	if exit != (event.Exit{}) {
		rec.Event.Proc.Exit = &exit
	}
	return true, nil
}

// procOnly decodes the events stored with their kind and acting process only.
func procOnly(kind event.Kind) decodeFunc {
	return func(_ json.RawMessage, rec *Record) (bool, error) {
		rec.Event.Kind = kind
		return true, nil
	}
}

// setProc makes p the event's acting process.
func (rec *Record) setProc(p *process) {
	rec.Event.Proc = p.proc()
	rec.PIDVersion = p.AuditToken.PIDVersion
	rec.Start = p.StartTime.Time
}
