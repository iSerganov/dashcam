package eslogger

import (
	"encoding/json"
	"path"

	"github.com/iSerganov/dashcam/internal/collect"
	"github.com/iSerganov/dashcam/internal/event"
)

// Open flags as the kernel reports them in an open event's fflag (FREAD, FWRITE and O_TRUNC in
// sys/fcntl.h): FREAD and FWRITE stand for the access mode passed to open(2).
const (
	flagRead     = 0x1
	flagWrite    = 0x2
	flagTruncate = 0x400
)

// fileAt decodes the events whose payload names the file in "target", and stores it with set.
func fileAt(kind event.Kind, set func(*collect.Record, event.Kind, string, file) error) decodeFunc {
	return func(raw json.RawMessage, rec *collect.Record) (bool, error) {
		p, err := payload[struct {
			Target file `json:"target"`
		}](raw)
		if err != nil {
			return false, err
		}
		return true, set(rec, kind, "target.path", p.Target)
	}
}

// decodeOpen records an open for reading only as file.read. Any other open is file.open: what
// it wrote is recorded by write and by the close that follows.
func decodeOpen(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		Flags int  `json:"fflag"`
		File  file `json:"file"`
	}](raw)
	if err != nil {
		return false, err
	}
	kind := event.KindFileOpen
	if p.Flags&flagRead != 0 && p.Flags&flagWrite == 0 {
		kind = event.KindFileRead
	}
	rec.Directory = p.File.isDir()
	rec.Truncates = p.Flags&flagTruncate != 0
	return true, setFileStat(rec, kind, "file.path", p.File)
}

// decodeClose stores only the close of a modified file. An unmodified close is most of
// eslogger's output, and the open before it is already recorded.
func decodeClose(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		Modified bool `json:"modified"`
		Target   file `json:"target"`
	}](raw)
	if err != nil || !p.Modified {
		return false, err
	}
	rec.FromClose = true
	return true, setFileStat(rec, event.KindFileWrite, "target.path", p.Target)
}

func decodeCreate(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		Destination destination `json:"destination"`
	}](raw)
	if err != nil {
		return false, err
	}
	return true, setFileStat(rec, event.KindFileCreate, "destination", p.Destination.file())
}

func decodeRename(raw json.RawMessage, rec *collect.Record) (bool, error) {
	p, err := payload[struct {
		Source      file        `json:"source"`
		Destination destination `json:"destination"`
	}](raw)
	if err != nil {
		return false, err
	}
	if p.Source.Path == "" {
		return false, errMissing("source.path")
	}
	if err := setFile(rec, event.KindFileRename, "destination", p.Destination.file()); err != nil {
		return false, err
	}
	rec.Event.File.OldPath = p.Source.Path
	rec.Event.File.PathTruncated = rec.Event.File.PathTruncated || p.Source.Truncated
	return true, nil
}

// destination is where create and rename put a file: an existing file they replace, or a new
// name inside a folder.
type destination struct {
	ExistingFile *file `json:"existing_file"`
	NewPath      *struct {
		Dir      file   `json:"dir"`
		Filename string `json:"filename"`
	} `json:"new_path"`
}

func (d destination) file() file {
	switch {
	case d.ExistingFile != nil:
		return *d.ExistingFile
	case d.NewPath != nil && d.NewPath.Dir.Path != "" && d.NewPath.Filename != "":
		return file{Path: path.Join(d.NewPath.Dir.Path, d.NewPath.Filename), Truncated: d.NewPath.Dir.Truncated}
	default:
		return file{}
	}
}

// setFile sets the event's kind and file, and fails when the payload held no path under field.
// A path eslogger cut short is stored as it is, flagged, so a long path can't hide an event.
func setFile(rec *collect.Record, kind event.Kind, field string, f file) error {
	if f.Path == "" {
		return errMissing(field)
	}
	rec.Event.Kind = kind
	rec.Event.File = &event.File{Path: f.Path, PathTruncated: f.Truncated}
	return nil
}

// setFileStat is setFile plus the file's stat, for the events whose stat says what the action
// left: the file opened, written or just created. eslogger reports a create after the file
// exists, as an existing_file, so its stat is of the new file.
func setFileStat(rec *collect.Record, kind event.Kind, field string, f file) error {
	if err := setFile(rec, kind, field, f); err != nil {
		return err
	}
	rec.Event.File.Stat = f.stat()
	rec.Version = f.version()
	return nil
}
