//go:build linux && ebpf

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cilium/ebpf/ringbuf"
	"golang.org/x/sys/unix"
)

// recorders are the probes that report events, and the ones that keep the process tree.
var recorders = []string{
	probesProgTreeFork, probesProgRecordExec, probesProgRecordOpen,
	probesProgRecordConnect, probesProgRecordDns4, probesProgRecordDns6, probesProgTreeExit,
}

// scenario does one thing and says which event must come of it.
type scenario struct {
	name string
	do   func(ctx context.Context, dir string) (event, error)
}

func scenarios() []scenario {
	return []scenario{
		{"exec, with its arguments", runWithArguments},
		{"open", opening(openPlain)},
		{"open a relative path", opening(openRelative)},
		{"open through a symlink", opening(openSymlink)},
		{"open 40 folders deep", opening(openDeep)},
		{"open through a bind mount", opening(openBindMount)},
		{"open a deleted file", opening(openDeleted)},
		{"open through io_uring", opening(openRing)},
		{"TCP connect, IPv4", connecting("tcp4", "127.0.0.1:0")},
		{"TCP connect, IPv6", connecting("tcp6", "[::1]:0")},
		{"DNS question, IPv4", asking(unix.AF_INET, askConnected("udp4", dnsServer4))},
		{"DNS question, IPv6", asking(unix.AF_INET6, askConnected("udp6", dnsServer6))},
		{"DNS question, unconnected socket", asking(unix.AF_INET, askUnconnected4)},
		{"DNS question, IPv4 server on an IPv6 socket", asking(unix.AF_INET6, askMapped)},
	}
}

// outcome is how one scenario's event compares with what it did.
type outcome struct {
	seen, right, builtRight bool
	// repeated says that more than one event was right.
	repeated bool
}

// judge looks for the event that a scenario expects. The process must be right for it to count.
func judge(want event, got []event) outcome {
	var o outcome
	for _, e := range got {
		if e.kind != want.kind || e.pid != want.pid {
			continue
		}
		o.seen = true
		if e.port != want.port || e.family != want.family || e.addr != want.addr || e.data != want.data {
			continue
		}
		o.repeated = o.right
		o.right = true
		o.builtRight = o.builtRight || e.built == strings.TrimSuffix(want.data, " (deleted)")
	}
	return o
}

// runCheck makes known events happen and checks that the probes report each one right.
func runCheck(ctx context.Context, out io.Writer) (err error) {
	dir, err := os.MkdirTemp("", "spike-ebpf-")
	if err != nil {
		return fmt.Errorf("make a folder for the checks: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	l, err := newLoader(watch{buildPaths: true})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, l.close()) }()
	if err := l.add(os.Getpid()); err != nil {
		return err
	}
	p, err := l.load(recorders...)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, p.close()) }()
	reader, err := ringbuf.NewReader(p.Maps[probesMapEvents])
	if err != nil {
		return fmt.Errorf("read the events: %w", err)
	}
	defer func() { err = errors.Join(err, reader.Close()) }()

	var table strings.Builder
	fmt.Fprintln(&table, "SCENARIO\tEVENT\tPATH BUILT BY HAND")
	failed := 0
	for _, s := range scenarios() {
		row, ok := s.check(ctx, reader, dir)
		if !ok {
			failed++
		}
		fmt.Fprintf(&table, "%s\t%s\n", s.name, row)
	}
	if err := printTable(out, table.String()); err != nil {
		return err
	}
	if failed > 0 {
		return fmt.Errorf("%d scenarios failed", failed)
	}
	return nil
}

func (s scenario) check(ctx context.Context, reader *ringbuf.Reader, dir string) (string, bool) {
	dir, err := os.MkdirTemp(dir, "")
	if err != nil {
		return "not tested: " + firstLine(err), false
	}
	want, err := s.do(ctx, dir)
	if err != nil {
		return "not tested: " + firstLine(err), false
	}
	got, err := pending(reader)
	if err != nil {
		return firstLine(err), false
	}
	return judge(want, got).describe(want.kind == kindOpen)
}

// pending gives the events in the buffer. The probes run inside the calls they see, so once a call
// has returned its event is there.
func pending(reader *ringbuf.Reader) ([]event, error) {
	if err := reader.Flush(); err != nil {
		return nil, fmt.Errorf("read the events: %w", err)
	}
	var got []event
	for {
		record, err := reader.Read()
		if errors.Is(err, ringbuf.ErrFlushed) {
			return got, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the events: %w", err)
		}
		e, err := parseEvent(record.RawSample)
		if err != nil {
			return nil, err
		}
		got = append(got, e)
	}
}

func (o outcome) describe(hasPath bool) (string, bool) {
	built := "\t"
	if hasPath {
		built = "\tWRONG"
		if o.builtRight {
			built = "\tright"
		}
	}
	switch {
	case !o.seen:
		return "MISSING\t", false
	case !o.right:
		return "WRONG DETAILS" + built, false
	case o.repeated && !hasPath: // Making a file opens it too, so an open can come twice.
		return "REPORTED TWICE" + built, false
	}
	return "right" + built, !hasPath || o.builtRight
}

func runWithArguments(ctx context.Context, _ string) (event, error) {
	args := []string{"true", "first", "second argument"}
	cmd := command(ctx, args)
	if err := cmd.Run(); err != nil {
		return event{}, err
	}
	return event{kind: kindExec, pid: cmd.Process.Pid, data: strings.Join(args, "\x00") + "\x00"}, nil
}

// opening creates a file, opens it in some way, and expects its full path. open returns that path.
func opening(open func(path string) (string, error)) func(context.Context, string) (event, error) {
	return func(_ context.Context, dir string) (event, error) {
		path, err := newFile(dir)
		if err != nil {
			return event{}, err
		}
		seen, err := open(path)
		return event{kind: kindOpen, pid: os.Getpid(), data: seen}, err
	}
}

func openPlain(path string) (string, error) {
	return path, openAndClose(path)
}

func openRelative(path string) (string, error) {
	other := path + "-relative"
	if err := os.Rename(path, other); err != nil {
		return "", err
	}
	folder, err := os.OpenRoot(filepath.Dir(other))
	if err != nil {
		return "", err
	}
	f, err := folder.Open(filepath.Base(other))
	if err != nil {
		return "", errors.Join(err, folder.Close())
	}
	return other, errors.Join(f.Close(), folder.Close())
}

func openSymlink(path string) (string, error) {
	target := path + "-target"
	if err := errors.Join(os.Rename(path, target), os.Symlink(target, path)); err != nil {
		return "", err
	}
	return target, openAndClose(path)
}

func openDeep(path string) (string, error) {
	folder := filepath.Dir(path) + strings.Repeat("/folder", 40)
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return "", err
	}
	deep := filepath.Join(folder, "file")
	if err := os.Rename(path, deep); err != nil {
		return "", err
	}
	return openPlain(deep)
}

func openBindMount(path string) (string, error) {
	mounted := filepath.Join(filepath.Dir(path), "mounted")
	if err := os.Mkdir(mounted, 0o700); err != nil {
		return "", err
	}
	source := filepath.Join(filepath.Dir(path), "source")
	if err := errors.Join(os.Mkdir(source, 0o700), os.Rename(path, filepath.Join(source, "file"))); err != nil {
		return "", err
	}
	if err := unix.Mount(source, mounted, "", unix.MS_BIND, ""); err != nil {
		return "", err
	}
	seen, err := openPlain(filepath.Join(mounted, "file"))
	return seen, errors.Join(err, unix.Unmount(mounted, 0))
}

// openDeleted deletes a file while it is open, then opens it again through /proc.
func openDeleted(path string) (string, error) {
	f, err := openFile(path, os.O_RDONLY)
	if err != nil {
		return "", err
	}
	if err := os.Remove(path); err != nil {
		return "", errors.Join(err, f.Close())
	}
	err = openAndClose(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	return path + " (deleted)", errors.Join(err, f.Close())
}

func openRing(path string) (string, error) {
	ring := path + "-ring"
	if err := os.Rename(path, ring); err != nil {
		return "", err
	}
	op, err := openOp(ring)
	if err != nil {
		return "", err
	}
	fd, err := ringCall(op)
	if err != nil {
		return "", err
	}
	return ring, unix.Close(fd)
}
