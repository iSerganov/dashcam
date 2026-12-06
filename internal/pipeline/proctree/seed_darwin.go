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
		kp := &kps[i]
		pid := int(kp.Proc.P_pid)
		exe, args := procArgs(pid)
		procs = append(procs, Proc{
			PID:   pid,
			PPID:  int(kp.Eproc.Ppid),
			Name:  unix.ByteSliceToString(kp.Proc.P_comm[:]),
			Exe:   exe,
			Args:  args,
			Start: time.Unix(kp.Proc.P_starttime.Unix()),
		})
	}
	return procs, nil
}

func procArgs(pid int) (exe string, args []string) {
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
	args = make([]string, 0, min(argc, 2))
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
