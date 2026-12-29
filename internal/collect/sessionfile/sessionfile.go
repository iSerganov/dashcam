package sessionfile

import (
	"bufio"
	"context"
	"errors"

	"golang.org/x/sys/unix"

	"github.com/iSerganov/dashcam/internal/collect/localfile"
	"github.com/iSerganov/dashcam/internal/pipeline/modelid"
)

// Tail is how far before its end a file seen for the first time is read from, so a long session
// that was already running gives its recent models without a read of its whole history.
const Tail = 1 << 20

// maxFiles caps the files followed. Past it, the one read longest ago is forgotten, and its next
// read starts again from its tail.
const maxFiles = 1024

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
	dev     int64
	ino     uint64
	offset  int64
	// skipping is set while the read is inside a line it does not decode: the first, partial
	// line of a tail, or a line over maxLine.
	skipping bool
	// last is the model last reported for the file, so a read that finds it again reports nothing.
	last string
	used uint64
}

// New returns a Reader that queues at most queue jobs and forgotten sessions, and holds as many
// results until they are taken, so a caller that takes them only now and then does not stop reads.
func New(queue int) *Reader {
	return &Reader{
		queue: make(chan request, queue), results: make(chan Result, queue), files: map[string]*file{},
	}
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
	res := Result{Session: j.Session, Agent: j.Agent, Subagent: j.Kind == modelid.KindClaudeSubagent}
	f, err := localfile.Open(j.Path)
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
	defer func() { _ = f.Close() }()
	info, skipped := check(f, j.UID)
	if skipped != "" {
		res.Skipped = skipped
		return res, true
	}
	followed := r.follow(j, info)
	res.Models, res.LongLines, err = r.scan(ctx, f, followed, info.Size, j.Kind)
	if err != nil {
		res.Skipped = SkipUnreadable
	}
	return res, len(res.Models) > 0 || res.LongLines > 0 || res.Skipped != ""
}

// follow returns what is known of j's file, which info describes, starting again from its tail when the file is
// new, replaced or cut short.
func (r *Reader) follow(j Job, info localfile.Info) *file {
	f := r.files[j.Path]
	if f == nil || f.dev != info.Dev || f.ino != info.Ino || info.Size < f.offset {
		if f == nil && len(r.files) >= maxFiles {
			r.evict()
		}
		f = &file{dev: info.Dev, ino: info.Ino}
		if info.Size > Tail {
			f.offset, f.skipping = info.Size-Tail, true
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

// check returns what f is, or why it is not to be read: a read of a file that is not local can
// wait without end, and a file owned by anyone but uid was not the agent's to write.
func check(f *localfile.File, uid int) (localfile.Info, string) {
	info, err := f.Info()
	switch {
	case err != nil:
		return info, SkipUnreadable
	case !info.Regular:
		return info, SkipNotRegular
	case info.UID != uid:
		return info, SkipNotOwned
	case !info.Local:
		return info, SkipNotLocal
	}
	return info, ""
}
