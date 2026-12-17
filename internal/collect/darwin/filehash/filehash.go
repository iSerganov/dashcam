//go:build darwin

// Package filehash hashes the files agents wrote, and reads their quarantine flag, on worker
// goroutines so that a slow or hung read never stalls recording. It keeps no file content: only
// the digest leaves a job.
package filehash

import (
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

// Job is a written file to hash: Key is the caller's own name for it, and Want the version its
// close reported. The file is hashed only while it is still that version: the same device and
// inode, size and mtime.
type Job struct {
	Key  uint64
	Path string
	Want eslogger.FileVersion
}

// Result is what a Job found: SHA256 is set, or Skipped says why not.
type Result struct {
	Key         uint64
	SHA256      string
	Skipped     event.HashSkip
	Quarantined bool
}

// Pool runs Jobs on a fixed number of workers, from a bounded queue.
type Pool struct {
	workers int
	maxSize int64
	jobs    chan Job
	results chan Result
}

// New returns a Pool of workers that queues at most queue jobs and hashes files of at most
// maxSize bytes.
func New(workers, queue int, maxSize int64) *Pool {
	return &Pool{workers: workers, maxSize: maxSize, jobs: make(chan Job, queue), results: make(chan Result)}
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
			res := Hash(j, p.maxSize)
			select {
			case p.results <- res:
			case <-ctx.Done():
				return
			}
		}
	}
}

// Hash reads j's file and returns its digest and quarantine flag. It opens the path without
// following a symlink in any part of it and without waiting on a FIFO. It reads only a regular
// file on a local volume whose content is on disk, at most maxSize bytes long, that is still the
// version in j.Want before and after the read.
func Hash(j Job, maxSize int64) Result {
	res := Result{Key: j.Key}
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
	h := sha256.New()
	_, err = io.CopyN(h, f, j.Want.Size)
	switch {
	case errors.Is(err, io.EOF):
		res.Skipped = event.HashChanged
	case err != nil:
		res.Skipped = event.HashUnreadable
	default:
		res.Skipped = check(fd, j.Want, maxSize)
	}
	if res.Skipped == "" {
		res.SHA256 = hex.EncodeToString(h.Sum(nil))
	}
	return res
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
