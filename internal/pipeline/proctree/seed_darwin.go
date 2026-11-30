//go:build darwin

package proctree

import (
	"fmt"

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
		procs = append(procs, Proc{
			PID:  int(kp.Proc.P_pid),
			PPID: int(kp.Eproc.Ppid),
			Name: unix.ByteSliceToString(kp.Proc.P_comm[:]),
		})
	}
	return procs, nil
}
