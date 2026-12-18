//go:build darwin

package sessionfile

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"

	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
)

const (
	// maxLine is the longest line decoded. The longest seen in a Claude Code session is about
	// 630 KB.
	maxLine = 4 << 20
	// maxPass is the most one read takes in. It holds a whole line of maxLine wherever the line
	// starts, so a read that stops inside a line can start again from it.
	maxPass = 2 * maxLine
	bufSize = 64 << 10
)

// modelKey is in every line that can name a model, so a line without it is not decoded.
var modelKey = []byte(`"model"`)

// record holds the only fields decoded from a session-file line.
type record struct {
	Type    string `json:"type"`
	Model   string `json:"model"`
	Message struct {
		Model string `json:"model"`
	} `json:"message"`
	Payload struct {
		Model string `json:"model"`
	} `json:"payload"`
}

// scan reads the complete lines of fr between its offset and size, at most maxPass bytes, and
// returns the models they name that differ from the one before, and how many lines were too
// long to decode. It leaves the offset at the start of a line it has not finished, so the next
// read takes in all of it.
func (r *Reader) scan(
	ctx context.Context, f *os.File, fr *file, size int64, kind modelid.Kind,
) (models []string, long int, err error) {
	if _, err = f.Seek(fr.offset, io.SeekStart); err != nil {
		return nil, 0, err
	}
	br := io.LimitReader(f, min(size-fr.offset, maxPass))
	if r.buf == nil {
		r.buf = bufio.NewReaderSize(br, bufSize)
	}
	r.buf.Reset(br)
	defer r.buf.Reset(nil)
	line, pos := r.line[:0], fr.offset
	defer func() {
		if cap(line) <= Tail {
			r.line = line
		}
	}()
	for ctx.Err() == nil {
		chunk, rerr := r.buf.ReadSlice('\n')
		pos += int64(len(chunk))
		var tooLong bool
		if line, tooLong = fr.add(line, chunk); tooLong {
			long++
		}
		switch {
		case rerr == nil:
			if !fr.skipping {
				models = fr.note(models, modelIn(line, kind))
			}
			fr.offset, fr.skipping, line = pos, false, line[:0]
		case errors.Is(rerr, bufio.ErrBufferFull):
		case errors.Is(rerr, io.EOF):
			if fr.skipping {
				fr.offset = pos
			}
			return models, long, nil
		default:
			return models, long, rerr
		}
	}
	return models, long, nil
}

// add appends chunk to line, unless the line is being skipped. A line that would grow past
// maxLine is dropped and skipped to its end, and add reports it.
func (fr *file) add(line, chunk []byte) ([]byte, bool) {
	switch {
	case fr.skipping:
		return line, false
	case len(line)+len(chunk) > maxLine:
		fr.skipping = true
		return line[:0], true
	}
	return append(line, chunk...), false
}

// note appends model to models when it is a model and differs from the last one the file named.
func (fr *file) note(models []string, model string) []string {
	if model == "" || model == fr.last {
		return models
	}
	fr.last = model
	return append(models, model)
}

// modelIn returns the model a line of a kind file names, or "" when it names none.
func modelIn(line []byte, kind modelid.Kind) string {
	if !bytes.Contains(line, modelKey) {
		return ""
	}
	var rec record
	if json.Unmarshal(line, &rec) != nil {
		return ""
	}
	var model string
	switch kind {
	case modelid.KindClaude, modelid.KindClaudeSubagent:
		if rec.Type == "assistant" {
			model = rec.Message.Model
		}
	case modelid.KindCodex:
		if rec.Type == "turn_context" {
			model = cmp.Or(rec.Model, rec.Payload.Model)
		}
	case modelid.KindNone:
	}
	if !modelid.Valid(model) {
		return ""
	}
	return model
}
