package eslogger

import (
	"encoding/json"
	"path"

	"github.com/iSerganov/dashcam/internal/event"
)

// Open flags as the kernel reports them in an open event's fflag (FREAD and FWRITE in
// sys/fcntl.h), not the O_ flags passed to open(2).
const (
	flagRead  = 0x1
	flagWrite = 0x2
)

// fileAt decodes the events whose payload names the file in "target".
func fileAt(kind event.Kind) decodeFunc {
	return func(raw json.RawMessage, rec *Record) (bool, error) {
		p, err := payload[struct {
			Target file `json:"target"`
		}](raw)
		if err != nil {
			return false, err
		}
		return true, rec.setFile(kind, "target.path", p.Target.Path, "")
	}
}

// decodeOpen records an open for reading only as file.read. Any other open is file.open: what
// it wrote is recorded by write and by the close that follows.
func decodeOpen(raw json.RawMessage, rec *Record) (bool, error) {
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
	return true, rec.setFile(kind, "file.path", p.File.Path, "")
}

// decodeClose stores only the close of a modified file. An unmodified close is most of
// eslogger's output, and the open before it is already recorded.
func decodeClose(raw json.RawMessage, rec *Record) (bool, error) {
	p, err := payload[struct {
		Modified bool `json:"modified"`
		Target   file `json:"target"`
	}](raw)
	if err != nil || !p.Modified {
		return false, err
	}
	return true, rec.setFile(event.KindFileWrite, "target.path", p.Target.Path, "")
}

func decodeCreate(raw json.RawMessage, rec *Record) (bool, error) {
	p, err := payload[struct {
		Destination destination `json:"destination"`
	}](raw)
	if err != nil {
		return false, err
	}
	return true, rec.setFile(event.KindFileCreate, "destination", p.Destination.path(), "")
}

func decodeRename(raw json.RawMessage, rec *Record) (bool, error) {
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
	return true, rec.setFile(event.KindFileRename, "destination", p.Destination.path(), p.Source.Path)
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

func (d destination) path() string {
	switch {
	case d.ExistingFile != nil:
		return d.ExistingFile.Path
	case d.NewPath != nil && d.NewPath.Dir.Path != "" && d.NewPath.Filename != "":
		return path.Join(d.NewPath.Dir.Path, d.NewPath.Filename)
	default:
		return ""
	}
}

// setFile sets the event's kind and file, and fails when the payload held no path under field.
func (rec *Record) setFile(kind event.Kind, field, filePath, oldPath string) error {
	if filePath == "" {
		return errMissing(field)
	}
	rec.Event.Kind = kind
	rec.Event.File = &event.File{Path: filePath, OldPath: oldPath}
	return nil
}
