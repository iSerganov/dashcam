//go:build darwin

package proctree

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// Running lists the processes running now, from the kernel's process table.
func Running() ([]Proc, error) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, fmt.Errorf("proctree: list running processes: %w", err)
	}
	procs := make([]Proc, 0, len(kps))
	for i := range kps {
		procs = append(procs, procOf(&kps[i], 2))
	}
	return procs, nil
}

// Lineage depth and arguments: enough to see an npm or editor process above a shell or two.
const (
	lineageDepth = 8
	lineageArgs  = 8
)

// ancestryDepth is the most parents Ancestry reads, so that a chain of any length ends.
const ancestryDepth = 256

// Lineage returns the process pid, then up to 8 of its parents, nearest first, each with its
// first 8 arguments. It stops below launchd, and at a process that is already gone.
func Lineage(pid int) []Proc {
	return withParents(pid, lineageDepth)
}

// Ancestry is Lineage with up to 256 parents. When its last process has a parent other than
// launchd, the chain was cut short.
func Ancestry(pid int) []Proc {
	return withParents(pid, ancestryDepth)
}

func withParents(pid, parents int) []Proc {
	var procs []Proc
	for len(procs) <= parents && pid > 1 {
		kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil || int(kp.Proc.P_pid) != pid {
			break
		}
		p := procOf(kp, lineageArgs)
		procs = append(procs, p)
		pid = p.PPID
	}
	return procs
}

// procOf returns the process kp describes, with at most maxArgs arguments.
func procOf(kp *unix.KinfoProc, maxArgs int) Proc {
	pid := int(kp.Proc.P_pid)
	exe, args := procArgs(pid, maxArgs)
	return Proc{
		PID:   pid,
		PPID:  int(kp.Eproc.Ppid),
		Name:  unix.ByteSliceToString(kp.Proc.P_comm[:]),
		Exe:   exe,
		Args:  args,
		Start: time.Unix(kp.Proc.P_starttime.Unix()),
	}
}

func procArgs(pid, maxArgs int) (exe string, args []string) {
	// The kernel refuses another user's process unless dashcamd runs as root, and then the process
	// is matched by its name only. The buffer holds argc, the executable path, NUL padding, then
	// the arguments, each ending in a NUL.
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(buf) < 4 {
		return "", nil
	}
	argc := int(binary.LittleEndian.Uint32(buf))
	exePath, rest, found := bytes.Cut(buf[4:], []byte{0})
	if !found {
		return "", nil
	}
	rest = bytes.TrimLeft(rest, "\x00")
	args = make([]string, 0, max(0, min(argc, maxArgs)))
	for len(args) < cap(args) {
		arg, after, found := bytes.Cut(rest, []byte{0})
		if !found {
			break
		}
		args = append(args, string(arg))
		rest = after
	}
	return string(exePath), args
}
