//go:build darwin

package filehash

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

// MaxSize is the largest file hashed, a placeholder until a measured session sets it.
const MaxSize = 64 << 20

const quarantineAttr = "com.apple.quarantine"

// Pool runs Jobs on a fixed number of workers, from a bounded queue.
type Pool struct {
	workers int
	maxSize int64
	diff    Differ
	jobs    chan Job
	results chan Result
}

// New returns a Pool of workers that queues at most queue jobs, hashes files of at most maxSize
// bytes, and counts lines with diff, which may be nil.
func New(workers, queue int, maxSize int64, diff Differ) *Pool {
	return &Pool{
		workers: workers, maxSize: maxSize, diff: diff, jobs: make(chan Job, queue), results: make(chan Result),
	}
}

// Submit queues j without waiting. It returns false when the queue is full, and the caller then
// marks the file event.HashBusy.
func (p *Pool) Submit(j Job) bool {
	select {
	case p.jobs <- j:
		return true
	default:
		return false
	}
}

// Results delivers one Result for each job a worker took, hashed or skipped. A job still queued
// when Run's context ends gets none.
func (p *Pool) Results() <-chan Result {
	return p.results
}

// Run hashes queued jobs until ctx is done, and returns once every worker has stopped. A worker
// inside a read stops only when the read returns, so a caller that is shutting down should not
// wait for Run.
func (p *Pool) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for range p.workers {
		wg.Go(func() { p.work(ctx) })
	}
	wg.Wait()
}

func (p *Pool) work(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-p.jobs:
			res := Hash(ctx, j, p.maxSize, p.diff)
			select {
			case p.results <- res:
			case <-ctx.Done():
				return
			}
		}
	}
}

// maxDiffSize is the largest file kept in memory for diff to count its lines.
const maxDiffSize = 1 << 20

// Hash reads j's file and returns its digest and quarantine flag, or busy past j.Deadline. When
// j.Diff is set and the file is at most maxDiffSize, it also passes the content it read to diff,
// so the file is read once for both, and stops diff at j.Deadline or when ctx is done. It opens
// the path without
// following a symlink in any part of it and without waiting on a FIFO. It reads only a regular
// file on a local volume whose content is on disk, at most maxSize bytes long, that is still the
// version in j.Want before and after the read.
func Hash(ctx context.Context, j Job, maxSize int64, diff Differ) Result {
	res := Result{Key: j.Key}
	if !j.Deadline.IsZero() && time.Now().After(j.Deadline) {
		res.Skipped = event.HashBusy
		return res
	}
	fd, err := unix.Open(j.Path, unix.O_RDONLY|unix.O_NOFOLLOW_ANY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		res.Skipped = openSkip(err)
		return res
	}
	f := os.NewFile(uintptr(fd), j.Path)
	defer func() { _ = f.Close() }()
	res.Quarantined = quarantined(fd)
	if res.Skipped = check(fd, j.Want, maxSize); res.Skipped != "" {
		return res
	}
	keep := j.Diff && diff != nil && j.Want.Size <= maxDiffSize
	sum, content, skipped := digest(f, j.Want.Size, keep)
	if skipped == "" {
		skipped = check(fd, j.Want, maxSize)
	}
	if res.Skipped = skipped; skipped != "" {
		return res
	}
	res.SHA256 = sum
	res.Diff, res.DiffSkipped = countLines(ctx, j, diff, content)
	return res
}

// countLines runs diff on content, which Hash read from j's file, until j.Deadline, when j asks
// for its lines to be counted.
func countLines(ctx context.Context, j Job, diff Differ, content []byte) (*event.Diff, string) {
	switch {
	case !j.Diff || diff == nil:
		return nil, ""
	case j.Want.Size > maxDiffSize:
		return nil, DiffTooLarge
	}
	if !j.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, j.Deadline)
		defer cancel()
	}
	d, skipped := diff(ctx, j.Path, content)
	if skipped != "" {
		return nil, skipped
	}
	return &d, ""
}

// digest reads size bytes of f and returns their SHA-256, with the bytes themselves when keep is
// set, or changed when the file is shorter than size.
func digest(f io.Reader, size int64, keep bool) (sum string, content []byte, skipped event.HashSkip) {
	h := sha256.New()
	var buf *bytes.Buffer
	dst := io.Writer(h)
	if keep {
		// The size is known, so the buffer is made once rather than grown by doubling.
		buf = bytes.NewBuffer(make([]byte, 0, size))
		dst = io.MultiWriter(h, buf)
	}
	_, err := io.CopyN(dst, f, size)
	switch {
	case errors.Is(err, io.EOF):
		return "", nil, event.HashChanged
	case err != nil:
		return "", nil, event.HashUnreadable
	}
	if buf == nil {
		return hex.EncodeToString(h.Sum(nil)), nil, ""
	}
	return hex.EncodeToString(h.Sum(nil)), buf.Bytes(), ""
}

func openSkip(err error) event.HashSkip {
	switch {
	case errors.Is(err, unix.ELOOP):
		return event.HashNotRegular
	case errors.Is(err, unix.ENOENT):
		return event.HashChanged
	default:
		return event.HashUnreadable
	}
}

// check returns why the open file fd is not to be hashed, or "" when it is. A file on a network
// or user-space volume, or one whose content is still in the cloud, is unreadable: a read of it
// can wait without end.
func check(fd int, want eslogger.FileVersion, maxSize int64) event.HashSkip {
	var (
		st unix.Stat_t
		fs unix.Statfs_t
	)
	if unix.Fstat(fd, &st) != nil || unix.Fstatfs(fd, &fs) != nil {
		return event.HashUnreadable
	}
	sameFile := int64(st.Dev) == want.Dev && st.Ino == want.Ino
	sameContent := st.Size == want.Size && time.Unix(st.Mtim.Sec, st.Mtim.Nsec).Equal(want.Mtime)
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return event.HashNotRegular
	case !sameFile || !sameContent:
		return event.HashChanged
	case fs.Flags&unix.MNT_LOCAL == 0 || st.Flags&unix.SF_DATALESS != 0:
		return event.HashUnreadable
	case st.Size > maxSize:
		return event.HashTooLarge
	}
	return ""
}

func quarantined(fd int) bool {
	_, err := unix.Fgetxattr(fd, quarantineAttr, nil)
	return err == nil
}
