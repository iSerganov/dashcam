//go:build linux && ebpf

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// treeOf gives a process and everything it has started so far.
func treeOf(root int) ([]int, error) {
	proc := os.DirFS("/proc")
	stats, err := fs.Glob(proc, "[0-9]*/stat")
	if err != nil {
		return nil, err
	}
	children := map[int][]int{}
	for _, path := range stats {
		raw, err := fs.ReadFile(proc, path)
		if err != nil {
			continue // The process has ended.
		}
		if pid, parent, ok := parseStat(string(raw)); ok {
			children[parent] = append(children[parent], pid)
		}
	}
	tree := []int{root}
	for i := 0; i < len(tree); i++ {
		tree = append(tree, children[tree[i]]...)
	}
	return tree, nil
}

// parseStat reads a process and its parent from /proc/PID/stat. The name between them is in
// parentheses, and can hold spaces and parentheses itself.
func parseStat(stat string) (pid, parent int, ok bool) {
	first, rest, found := strings.Cut(stat, " (")
	_, rest, closed := strings.CutLast(rest, ") ")
	if !found || !closed {
		return 0, 0, false
	}
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return 0, 0, false
	}
	pid, err := strconv.Atoi(first)
	if err != nil {
		return 0, 0, false
	}
	parent, err = strconv.Atoi(fields[1])
	return pid, parent, err == nil
}

// process is a running process that can be waited for, though this program did not start it.
type process int

func openProcess(pid int) (process, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return 0, fmt.Errorf("find the process to measure: %w", err)
	}
	return process(fd), nil
}

func (p process) close() error { return unix.Close(int(p)) }

// wait returns when the process has ended or ctx is done.
func (p process) wait(ctx context.Context) error {
	const pollMillis = 100
	for ctx.Err() == nil {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(p), Events: unix.POLLIN}}, pollMillis) //nolint:gosec // A file descriptor is small.
		if err != nil && !errors.Is(err, unix.EINTR) {
			return fmt.Errorf("wait for the measured process: %w", err)
		}
		if n > 0 {
			return nil
		}
	}
	return nil
}

// ownCPU is the processor time this program has used.
func ownCPU() (time.Duration, error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, fmt.Errorf("read this program's CPU time: %w", err)
	}
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()), nil
}

// peakMemory is the most memory this program has held, in MiB.
func peakMemory() (int, error) {
	raw, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, err
	}
	for line := range bytes.Lines(raw) {
		if after, ok := bytes.CutPrefix(line, []byte("VmHWM:")); ok {
			kib, err := strconv.Atoi(string(bytes.Fields(after)[0]))
			return kib / 1024, err
		}
	}
	return 0, nil
}
