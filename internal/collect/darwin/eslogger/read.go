package eslogger

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/iSerganov/dashcam/internal/collect"
)

// reader decodes eslogger's output and keeps the counts Stats reports. It is safe for one
// goroutine to read while others call Stats.
type reader struct {
	maxLine int

	mu    sync.Mutex
	stats collect.Stats
}

// Stats returns a copy of the counters. It is safe to call while Run runs.
func (rd *reader) Stats() collect.Stats {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	st := rd.stats
	st.Subscribed = slices.Clone(st.Subscribed)
	st.Missing = slices.Clone(st.Missing)
	return st
}

// read decodes stdout line by line until EOF. A line longer than maxLine is a decode error and
// reading goes on with the next line.
func (rd *reader) read(ctx context.Context, stdout io.Reader, out chan<- collect.Record) error {
	r := bufio.NewReaderSize(stdout, 64<<10)
	var lastSeq uint64 // global_seq_num starts over with each eslogger; 0 means unknown
	for {
		line, tooLong, err := rd.readLine(r)
		if len(line) > 0 || tooLong {
			var rec collect.Record
			stored, decodeErr := false, errLineTooLong
			if !tooLong {
				rec, stored, decodeErr = Decode(line)
			}
			rd.count(rec, stored, decodeErr, &lastSeq)
			if stored {
				select {
				case out <- rec:
				case <-ctx.Done():
				}
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

var errLineTooLong = errors.New("eslogger: line too long")

func (rd *reader) readLine(r *bufio.Reader) ([]byte, bool, error) {
	var line []byte
	tooLong := false
	for {
		chunk, err := r.ReadSlice('\n')
		if len(line)+len(chunk) > rd.maxLine {
			tooLong, line = true, nil
		} else if !tooLong {
			line = append(line, chunk...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return bytes.TrimSuffix(line, []byte("\n")), tooLong, err
		}
	}
}

func (rd *reader) count(rec collect.Record, stored bool, err error, lastSeq *uint64) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	st := &rd.stats
	st.Lines++
	st.LastLine = time.Now()
	st.State = collect.StateRunning
	switch {
	case err != nil:
		st.DecodeErrors++
		*lastSeq = 0 // the failed line's number is unknown, so the next one is no gap
		return
	case stored:
		st.Events++
	default:
		st.Skipped++
	}
	if *lastSeq != 0 && rec.Seq > *lastSeq+1 {
		st.Dropped += int64(rec.Seq - *lastSeq - 1) //nolint:gosec // a gap is far below MaxInt64
		st.LastDropped = st.LastLine
	}
	*lastSeq = rec.Seq
}

func (rd *reader) update(change func(*collect.Stats)) {
	rd.mu.Lock()
	defer rd.mu.Unlock()
	change(&rd.stats)
}
