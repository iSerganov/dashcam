//go:build darwin

// Package sessionfile reads the model names agents write to their session files. It reads only
// what was appended since its last read, and decodes only the fields that name the model, so no
// message content is kept.
package sessionfile

import (
	"bufio"
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
)

// Tail is how far before its end a file seen for the first time is read from, so a long session
// that was already running gives its recent models without a read of its whole history.
const Tail = 1 << 20

// maxFiles caps the files followed. Past it, the one read longest ago is forgotten, and its next
// read starts again from its tail.
const maxFiles = 1024

// Reasons a read is skipped, as Result.Skipped gives them.
const (
	SkipNotOwned   = "not_owned"
	SkipNotRegular = "not_regular"
	SkipNotLocal   = "not_local"
	SkipUnreadable = "unreadable"
)

// Job asks for the new lines of the session file at Path, which a process of Session running as
// UID wrote.
type Job struct {
	Session string
	Path    string
	UID     int
	Kind    modelid.Kind
}

// Result reports what one read of a session file found. Models lists, in order, the models the
// new lines named that differ from the one before; Subagent is set when the file is a subagent's.
// LongLines counts lines skipped for their length.
type Result struct {
	Session   string
	Models    []string
	Subagent  bool
	LongLines int
	Skipped   string
}

// Reader reads session files on one goroutine, from a bounded queue.
type Reader struct {
	// queue holds jobs and forgotten sessions in one line, so a Forget is handled after every job
	// queued before it.
	queue   chan request
	results chan Result
	// files and the rest are used only by Run's goroutine.
	files map[string]*file
	clock uint64
	buf   *bufio.Reader
	line  []byte
}

// request is a Job, or a session to forget when forget is set.
type request struct {
	job    Job
	forget string
}

// file is how far a followed session file was read.
type file struct {
	session string
	dev     int32
	ino     uint64
	offset  int64
	// skipping is set while the read is inside a line it does not decode: the first, partial
	// line of a tail, or a line over maxLine.
	skipping bool
	// last is the model last reported for the file, so a read that finds it again reports nothing.
	last string
	used uint64
}

// New returns a Reader that queues at most queue jobs and forgotten sessions.
func New(queue int) *Reader {
	return &Reader{queue: make(chan request, queue), results: make(chan Result), files: map[string]*file{}}
}

// Submit queues j without waiting. It returns false when the queue is full; the next write to
// the file queues it again, and the read then finds every line written since.
func (r *Reader) Submit(j Job) bool {
	return r.enqueue(request{job: j})
}

// Forget asks Run to drop what it knows of session's files, without waiting. It returns false
// when the queue is full; the files are then forgotten when maxFiles pushes them out.
func (r *Reader) Forget(session string) bool {
	return r.enqueue(request{forget: session})
}

// Results delivers a Result for each read that found a new model, a long line or a reason to
// skip the file.
func (r *Reader) Results() <-chan Result {
	return r.results
}

// Run reads queued files until ctx is done.
func (r *Reader) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-r.queue:
			if req.forget != "" {
				r.drop(req.forget)
				continue
			}
			res, found := r.read(ctx, req.job)
			if !found {
				continue
			}
			select {
			case r.results <- res:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (r *Reader) enqueue(req request) bool {
	select {
	case r.queue <- req:
		return true
	default:
		return false
	}
}

// drop forgets session's files.
func (r *Reader) drop(session string) {
	for path, f := range r.files {
		if f.session == session {
			delete(r.files, path)
		}
	}
}

// read reads the lines added to j's file since the last read. It reports false when there is
// nothing to tell.
func (r *Reader) read(ctx context.Context, j Job) (Result, bool) {
	res := Result{Session: j.Session, Subagent: j.Kind == modelid.KindClaudeSubagent}
	fd, err := unix.Open(j.Path, unix.O_RDONLY|unix.O_NOFOLLOW_ANY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		delete(r.files, j.Path)
		return res, false
	case errors.Is(err, unix.ELOOP):
		res.Skipped = SkipNotRegular
		return res, true
	case err != nil:
		res.Skipped = SkipUnreadable
		return res, true
	}
	f := os.NewFile(uintptr(fd), j.Path)
	defer func() { _ = f.Close() }()
	st, skipped := check(fd, j.UID)
	if skipped != "" {
		res.Skipped = skipped
		return res, true
	}
	followed := r.follow(j, &st)
	res.Models, res.LongLines, err = r.scan(ctx, f, followed, st.Size, j.Kind)
	if err != nil {
		res.Skipped = SkipUnreadable
	}
	return res, len(res.Models) > 0 || res.LongLines > 0 || res.Skipped != ""
}

// follow returns what is known of j's file, st, starting again from its tail when the file is
// new, replaced or cut short.
func (r *Reader) follow(j Job, st *unix.Stat_t) *file {
	f := r.files[j.Path]
	if f == nil || f.dev != st.Dev || f.ino != st.Ino || st.Size < f.offset {
		if f == nil && len(r.files) >= maxFiles {
			r.evict()
		}
		f = &file{dev: st.Dev, ino: st.Ino}
		if st.Size > Tail {
			f.offset, f.skipping = st.Size-Tail, true
		}
		r.files[j.Path] = f
	}
	if f.session != j.Session {
		f.session, f.last = j.Session, ""
	}
	r.clock++
	f.used = r.clock
	return f
}

// evict forgets the file read longest ago.
func (r *Reader) evict() {
	var oldest string
	for path, f := range r.files {
		if oldest == "" || f.used < r.files[oldest].used {
			oldest = path
		}
	}
	delete(r.files, oldest)
}

// check returns the open file fd's status, or why it is not to be read. A file on a network or
// user-space volume, or one whose content is still in the cloud, is not local: a read of it can
// wait without end. A file owned by anyone but uid was not the agent's to write.
func check(fd, uid int) (unix.Stat_t, string) {
	var (
		st unix.Stat_t
		fs unix.Statfs_t
	)
	if unix.Fstat(fd, &st) != nil || unix.Fstatfs(fd, &fs) != nil {
		return st, SkipUnreadable
	}
	switch {
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return st, SkipNotRegular
	case int64(st.Uid) != int64(uid):
		return st, SkipNotOwned
	case fs.Flags&unix.MNT_LOCAL == 0 || st.Flags&unix.SF_DATALESS != 0:
		return st, SkipNotLocal
	}
	return st, ""
}
