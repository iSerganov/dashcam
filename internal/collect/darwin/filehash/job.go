// Package filehash hashes the files agents wrote, and reads their quarantine flag, on worker
// goroutines so that a slow or hung read never stalls recording. It keeps no file content: only
// the digest leaves a job. The hashing runs on macOS only; Job and Result build everywhere, so
// code that hands out jobs does too.
package filehash

import (
	"time"

	"github.com/iSerganov/dashcam/internal/collect/darwin/eslogger"
	"github.com/iSerganov/dashcam/internal/event"
)

// Job is a written file to hash: Key is the caller's own name for it, and Want the version its
// close reported. The file is hashed only while it is still that version: the same device and
// inode, size and mtime. A job a worker reaches after Deadline is busy, and its file is not
// opened, since the caller has stopped waiting for it.
type Job struct {
	Key      uint64
	Path     string
	Want     eslogger.FileVersion
	Deadline time.Time
}

// Result is what a Job found: SHA256 is set, or Skipped says why not.
type Result struct {
	Key         uint64
	SHA256      string
	Skipped     event.HashSkip
	Quarantined bool
}
