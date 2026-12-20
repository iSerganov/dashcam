// Package segment keeps the store's record of truth: hash-chained NDJSON lines in segment files
// named events-SSSSSSSS-YYYYMMDDHH.ndjson. The sequence number S puts the segments in write order,
// so a plain name sort reads the chain from the start, and H is the UTC hour the segment began in.
// Once the Writer moves on to the next segment, the closed one is replaced by its zstd copy,
// events-SSSSSSSS-YYYYMMDDHH.ndjson.zst. Only the newest segment stays plain.
package segment

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/iSerganov/dashcam/internal/store/chain"
)

const (
	namePrefix = "events-"
	plainExt   = ".ndjson"
	seqDigits  = 8
	hourLayout = "2006010215"
	lockName   = "writer.lock"
	dirMode    = 0o750
	fileMode   = 0o640
	maxLineLen = 1 << 20
)

// SyncEvery is how often Append syncs the batches written before.
const SyncEvery = time.Second

var (
	// ErrLocked is returned by Open when another Writer holds the store.
	ErrLocked = errors.New("store is open in another writer")
	// ErrTooLong is returned by Append for a record whose line, newline excluded, passes 1 MiB.
	ErrTooLong = errors.New("record line is longer than 1 MiB")

	errLineTooLong = errors.New("a line at the end of the segment is longer than 1 MiB")
)

// Location is where a record's line starts: its segment file name and byte offset.
type Location struct {
	Segment string
	Offset  int64
}

// Writer appends records to the newest segment while the UTC hour stays the same, and starts the
// next segment when the hour changes in either direction, so a clock that jumps and comes back
// only misnames the batches written while it was wrong. It locks the store, so a second Writer on
// the same folder fails with ErrLocked. It is not safe for concurrent use.
type Writer struct {
	root    *os.Root
	lock    *os.File
	now     func() time.Time
	prev    string
	err     error
	dropped int64
	newest  segmentID
	file    *os.File
	name    string
	size    int64
	synced  time.Time
}

type segmentID struct {
	seq  int
	hour string
}

func (id segmentID) name() string {
	return fmt.Sprintf("%s%0*d-%s%s", namePrefix, seqDigits, id.seq, id.hour, plainExt)
}

// parseName reads a segment file name, plain or compressed. Writing the result back must give the
// same name, which refuses any other prefix, suffix, width or spelling of the numbers.
func parseName(name string) (segmentFile, bool) {
	plain, compressed := strings.CutSuffix(name, zstExt)
	rest := strings.TrimSuffix(strings.TrimPrefix(plain, namePrefix), plainExt)
	seq, hour, _ := strings.Cut(rest, "-")
	n, err := strconv.Atoi(seq)
	if err != nil {
		return segmentFile{}, false
	}
	if _, err := time.Parse(hourLayout, hour); err != nil {
		return segmentFile{}, false
	}
	id := segmentID{seq: n, hour: hour}
	return segmentFile{id: id, compressed: compressed}, id.name() == plain
}

// Open opens the store in dir, creating dir if needed. now picks the segment of each batch. The
// chain continues from the last complete line of the newest segment, or starts at chain.Genesis in
// an empty store. A partial line that a crash left at the end of a segment is cut off first.
func Open(dir string, now func() time.Time) (*Writer, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("create store %s: %w", dir, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("open store %s: %w", dir, err)
	}
	w := &Writer{root: root, now: now}
	if err := w.load(); err != nil {
		return nil, errors.Join(err, w.Close())
	}
	return w, nil
}

// Head returns the hash of the newest record in the store, the head that index.InsertEvents
// records after each batch.
func (w *Writer) Head() string {
	return w.prev
}

// Dropped returns how many bytes of partial lines Open cut from the end of the segments, so the
// caller can report that a crash interrupted a write.
func (w *Writer) Dropped() int64 {
	return w.dropped
}

// Append seals recs into the chain and writes them to the current segment in one write, so a
// killed process loses at most the batch it was writing. It returns where each line starts. A
// batch that fails to write is cut back off the segment. Earlier batches are synced to disk
// before the write once a second has passed since the last sync.
func (w *Writer) Append(recs ...chain.Record) ([]Location, error) {
	if w.err != nil {
		return nil, w.err
	}
	if len(recs) == 0 {
		return nil, nil
	}
	now := w.now()
	if err := w.useSegment(now.UTC().Format(hourLayout)); err != nil {
		return nil, err
	}
	if err := w.syncIfDue(now); err != nil {
		return nil, err
	}

	sealer := chain.NewSealer(w.prev)
	var batch []byte
	locs := make([]Location, len(recs))
	for i, rec := range recs {
		line, err := sealer.Seal(rec)
		if err != nil {
			return nil, fmt.Errorf("seal record %d: %w", i, err)
		}
		if len(line) > maxLineLen+1 {
			return nil, fmt.Errorf("record %d: %w", i, ErrTooLong)
		}
		locs[i] = Location{Segment: w.name, Offset: w.size + int64(len(batch))}
		batch = append(batch, line...)
	}
	if err := w.write(batch); err != nil {
		return nil, err
	}
	w.prev = sealer.Last()
	return locs, nil
}

// Close syncs the current segment to disk, closes it, and releases the store.
func (w *Writer) Close() error {
	err := w.closeSegment()
	if w.lock != nil {
		err = errors.Join(err, w.lock.Close())
	}
	return errors.Join(err, w.root.Close())
}

// Sync syncs the current segment to disk now, and Append then waits SyncEvery before it syncs
// again. Unless full, it only passes the data to the drive: on macOS a full sync also flushes the
// drive's cache, which takes milliseconds, and one full sync of any file on the drive afterwards
// makes the data of every segment synced before it durable.
func (w *Writer) Sync(full bool) error {
	if w.err != nil {
		return w.err
	}
	now := w.now()
	if w.file == nil {
		w.synced = now
		return nil
	}
	return w.sync(now, full)
}

func (w *Writer) load() error {
	lock, err := lockStore(w.root)
	if err != nil {
		return err
	}
	w.lock = lock
	files, err := finishCompression(w.root)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		w.newest = files[len(files)-1].id
	}
	w.prev, w.dropped, err = lastHash(w.root, files)
	return err
}

func (w *Writer) write(batch []byte) error {
	if _, err := w.file.Write(batch); err != nil {
		err = fmt.Errorf("write segment %s: %w", w.name, err)
		if terr := w.file.Truncate(w.size); terr != nil {
			// Part of the batch stays in the file, and appending after it would break the chain.
			w.err = errors.Join(err, fmt.Errorf("cut partial batch: %w", terr))
			return w.err
		}
		return err
	}
	w.size += int64(len(batch))
	return nil
}

func (w *Writer) syncIfDue(now time.Time) error {
	if since := now.Sub(w.synced); since >= 0 && since < SyncEvery {
		return nil
	}
	return w.sync(now, true)
}

func (w *Writer) sync(now time.Time, full bool) error {
	sync := w.file.Sync
	if !full {
		sync = func() error { return fsync(w.file) }
	}
	if err := sync(); err != nil {
		// After a failed sync the kernel may have dropped the unwritten data.
		w.err = fmt.Errorf("sync segment %s: %w", w.name, err)
		return w.err
	}
	w.synced = now
	return nil
}

// fsync calls fsync on f, which os.File.Sync replaces with F_FULLFSYNC on macOS.
func fsync(f *os.File) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var syncErr error
	if err := conn.Control(func(fd uintptr) { syncErr = syscall.Fsync(int(fd)) }); err != nil {
		return err
	}
	return syncErr
}

func (w *Writer) useSegment(hour string) error {
	if w.file != nil && hour == w.newest.hour {
		return nil
	}
	prev, next := w.newest, w.newest
	if hour != next.hour {
		next = segmentID{seq: next.seq + 1, hour: hour}
	}
	if err := w.closeSegment(); err != nil {
		return err
	}
	f, size, err := openSegment(w.root, next.name())
	if err != nil {
		return err
	}
	w.file, w.name, w.size, w.newest = f, next.name(), size, next
	// The next segment is open before the closed one is compressed, so the newest segment is
	// always plain. A failed compression is finished by the next Open.
	if prev.hour != "" && prev != next {
		return compress(w.root, prev)
	}
	return nil
}

func openSegment(root *os.Root, name string) (*os.File, int64, error) {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND, fileMode)
	if err != nil {
		return nil, 0, fmt.Errorf("open segment: %w", err)
	}
	info, err := f.Stat()
	if err == nil && info.Size() == 0 {
		err = syncDir(root)
	}
	if err != nil {
		return nil, 0, errors.Join(fmt.Errorf("segment %s: %w", name, err), f.Close())
	}
	return f, info.Size(), nil
}

func syncDir(root *os.Root) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func (w *Writer) closeSegment() error {
	if w.file == nil {
		return nil
	}
	f := w.file
	w.file, w.name, w.size = nil, "", 0
	if err := f.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync segment: %w", err), f.Close())
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close segment: %w", err)
	}
	return nil
}

func lockStore(root *os.Root) (*os.File, error) {
	f, err := root.OpenFile(lockName, os.O_RDWR|os.O_CREATE, fileMode)
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	conn, err := f.SyscallConn()
	if err == nil {
		cerr := conn.Control(func(fd uintptr) {
			err = syscall.Flock(int(fd), syscall.LOCK_EX|syscall.LOCK_NB)
		})
		err = errors.Join(cerr, err)
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		err = ErrLocked
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("lock store: %w", err), f.Close())
	}
	return f, nil
}

func lastHash(root *os.Root, files []segmentFile) (string, int64, error) {
	var dropped int64
	for _, f := range slices.Backward(files) {
		var line []byte
		var cut int64
		var err error
		if f.compressed {
			line, err = lastCompressedLine(root, f)
		} else {
			line, cut, err = lastLine(root, f.id.name())
		}
		dropped += cut
		if err != nil {
			return "", dropped, fmt.Errorf("segment %s: %w", f.fileName(), err)
		}
		if line != nil {
			hash, err := chain.HashOf(line)
			return hash, dropped, err
		}
	}
	return chain.Genesis, dropped, nil
}

// lastLine returns the last complete line of a segment, newline excluded, or nil when it has none.
// It cuts off a partial line after the last newline, and returns how many bytes it cut.
func lastLine(root *os.Root, name string) ([]byte, int64, error) {
	f, err := root.OpenFile(name, os.O_RDWR, 0)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := info.Size()
	tail := make([]byte, min(size, 2*(maxLineLen+1)))
	if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	line, cut, err := splitTail(tail, int64(len(tail)) == size)
	if err != nil || cut == 0 {
		return line, 0, err
	}
	if err := f.Truncate(size - cut); err != nil {
		return nil, 0, fmt.Errorf("cut partial line: %w", err)
	}
	if err := f.Sync(); err != nil {
		return nil, cut, fmt.Errorf("sync after cutting partial line: %w", err)
	}
	return line, cut, nil
}

// splitTail returns the last complete line in the end of a segment, and the length of the partial
// line after it. whole says whether tail is the entire segment. Lines are at most maxLineLen bytes,
// so the last 2*(maxLineLen+1) bytes hold both the partial line and the line before it.
func splitTail(tail []byte, whole bool) ([]byte, int64, error) {
	end := bytes.LastIndexByte(tail, '\n') + 1
	cut := int64(len(tail) - end)
	if end == 0 {
		if !whole {
			return nil, 0, errLineTooLong
		}
		return nil, cut, nil
	}
	start := bytes.LastIndexByte(tail[:end-1], '\n') + 1
	if start == 0 && !whole {
		return nil, 0, errLineTooLong
	}
	return tail[start : end-1], cut, nil
}
