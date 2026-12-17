//go:build darwin && cgo

package sockets

/*
#include <libproc.h>
#include <mach/mach_time.h>
#include <sys/proc_info.h>
#include <sys/resource.h>
#include <netinet/in.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

// dc_socket is the flat copy of the socket_fdinfo fields Go needs. socket_fdinfo is a nest of
// unions that cgo hands to Go as raw bytes, so C reads it and Go reads this. Nothing here, or on
// the Go side, assumes a struct size or an offset: the SDK headers give both, so one source
// builds for arm64 and amd64.
typedef struct {
	int family;
	int proto;
	int state;
	int lport, rport;
	unsigned char laddr[16], raddr[16];
} dc_socket;

// dc_fd_slack is how many descriptors the fd list has room for beyond the count the kernel
// reports, since the process may open more between the sizing call and the listing call.
#define dc_fd_slack 32

// dc_sockets copies up to max TCP and UDP sockets of pid into out. It returns how many it
// copied, or -1 when the process cannot be read.
static int dc_sockets(int pid, dc_socket *out, int max) {
	int size = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, NULL, 0);
	if (size <= 0) return -1;
	size += dc_fd_slack * (int)PROC_PIDLISTFD_SIZE;
	struct proc_fdinfo *fds = malloc(size);
	if (fds == NULL) return -1;
	size = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, size);
	if (size <= 0) {
		free(fds);
		return -1;
	}
	int n = 0;
	for (int i = 0; i < size / (int)PROC_PIDLISTFD_SIZE && n < max; i++) {
		if (fds[i].proc_fdtype != PROX_FDTYPE_SOCKET) continue;
		struct socket_fdinfo si;
		if (proc_pidfdinfo(pid, fds[i].proc_fd, PROC_PIDFDSOCKETINFO, &si, sizeof si) != sizeof si) continue;
		int family = si.psi.soi_family;
		if (family != AF_INET && family != AF_INET6) continue;
		int proto = si.psi.soi_protocol;
		if (proto != IPPROTO_TCP && proto != IPPROTO_UDP) continue;

		struct in_sockinfo *in;
		dc_socket *s = &out[n];
		memset(s, 0, sizeof *s);
		if (si.psi.soi_kind == SOCKINFO_TCP) {
			in = &si.psi.soi_proto.pri_tcp.tcpsi_ini;
			s->state = si.psi.soi_proto.pri_tcp.tcpsi_state;
		} else if (si.psi.soi_kind == SOCKINFO_IN) {
			in = &si.psi.soi_proto.pri_in;
			s->state = -1;
		} else {
			continue;
		}
		// A dual-stack socket has family AF_INET6 even when its peer is IPv4; vflag says which
		// of the two address layouts the socket holds.
		int v6 = (in->insi_vflag & INI_IPV6) != 0;
		s->family = v6 ? AF_INET6 : AF_INET;
		s->proto = proto;
		s->lport = ntohs((uint16_t)in->insi_lport);
		s->rport = ntohs((uint16_t)in->insi_fport);
		if (v6) {
			memcpy(s->laddr, &in->insi_laddr.ina_6, 16);
			memcpy(s->raddr, &in->insi_faddr.ina_6, 16);
		} else {
			memcpy(s->laddr, &in->insi_laddr.ina_46.i46a_addr4, 4);
			memcpy(s->raddr, &in->insi_faddr.ina_46.i46a_addr4, 4);
		}
		n++;
	}
	free(fds);
	return n;
}

// dc_usage is the part of rusage_info_v4 Go needs, with the times in nanoseconds.
typedef struct {
	uint64_t cpu_ns;
	uint64_t disk_read, disk_written;
	uint64_t peak_mem;
	uint64_t born;
} dc_usage;

// dc_rusage fills out with the usage of pid and returns 0, or returns -1 when the process cannot
// be read. It answers for a process that exited and was not yet reaped. rusage counts time in
// Mach absolute units, which are 1 ns on Intel and 125/3 ns on Apple silicon, so it converts them
// with the timebase the kernel reports rather than with a constant.
static int dc_rusage(int pid, dc_usage *out) {
	struct rusage_info_v4 ri;
	if (proc_pid_rusage(pid, RUSAGE_INFO_V4, (rusage_info_t *)&ri) != 0) return -1;
	mach_timebase_info_data_t tb;
	if (mach_timebase_info(&tb) != KERN_SUCCESS || tb.denom == 0) return -1;
	out->cpu_ns = (ri.ri_user_time + ri.ri_system_time) * tb.numer / tb.denom;
	out->disk_read = ri.ri_diskio_bytesread;
	out->disk_written = ri.ri_diskio_byteswritten;
	out->peak_mem = ri.ri_lifetime_max_phys_footprint;
	out->born = ri.ri_proc_start_abstime;
	return 0;
}

// dc_start returns 0 and the creation time of pid, or -1 when the process cannot be read.
static int dc_start(int pid, int64_t *sec, int64_t *usec) {
	struct proc_bsdinfo info;
	if (proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, sizeof info) != sizeof info) return -1;
	*sec = (int64_t)info.pbi_start_tvsec;
	*usec = (int64_t)info.pbi_start_tvusec;
	return 0;
}
*/
import "C"

import (
	"net/netip"
	"time"
	"unsafe"
)

const maxSocketsPerProcess = 1024

// stateUnknown is the State of a TCP socket whose state libproc reports as a value this package
// does not know.
const stateUnknown = "UNKNOWN"

var tcpStates = [...]string{
	"CLOSED", "LISTEN", "SYN_SENT", "SYN_RECEIVED", "ESTABLISHED", "CLOSE_WAIT",
	"FIN_WAIT_1", "CLOSING", "LAST_ACK", "FIN_WAIT_2", "TIME_WAIT",
}

// Available reports whether this build can read sockets.
func Available() bool { return true }

// Snapshot returns the sockets of each of pids, in order. A process that cannot be read, because
// it exited or belongs to another user, is left out, and so is one whose PID was reused while it
// was being read. A process holds at most 1024 sockets in the result; the rest are dropped.
func Snapshot(pids []int) []Process {
	buf := make([]C.dc_socket, maxSocketsPerProcess)
	out := make([]Process, 0, len(pids))
	for _, pid := range pids {
		start, ok := startOf(pid)
		if !ok {
			continue
		}
		n := int(C.dc_sockets(C.int(pid), &buf[0], C.int(len(buf))))
		if n < 0 {
			continue
		}
		if again, ok := startOf(pid); !ok || !again.Equal(start) {
			continue
		}
		p := Process{PID: pid, Start: start, Sockets: make([]Socket, 0, n)}
		for i := range buf[:n] {
			p.Sockets = append(p.Sockets, convert(&buf[i]))
		}
		out = append(out, p)
	}
	return out
}

// UsageOf returns what the process pid has used since it started, and false when it cannot be
// read: it is gone, was reaped, or belongs to another user while dashcamd is not root. A process
// that exited but was not yet reaped by its parent still answers.
func UsageOf(pid int) (Usage, bool) {
	var raw C.dc_usage
	if C.dc_rusage(C.int(pid), &raw) != 0 {
		return Usage{}, false
	}
	return Usage{
		CPU:         time.Duration(raw.cpu_ns),
		DiskRead:    int64(raw.disk_read),
		DiskWritten: int64(raw.disk_written),
		PeakMem:     int64(raw.peak_mem),
		Born:        uint64(raw.born),
	}, true
}

func startOf(pid int) (time.Time, bool) {
	var sec, usec C.int64_t
	if C.dc_start(C.int(pid), &sec, &usec) != 0 {
		return time.Time{}, false
	}
	return time.Unix(int64(sec), int64(usec)*int64(time.Microsecond)).UTC(), true
}

func convert(raw *C.dc_socket) Socket {
	s := Socket{Proto: UDP, State: StateNone}
	if raw.proto == C.IPPROTO_TCP {
		s.Proto = TCP
		s.State = stateUnknown
		if st := int(raw.state); st >= 0 && st < len(tcpStates) {
			s.State = tcpStates[st]
		}
	}
	size := 16
	if raw.family == C.AF_INET {
		size = 4
	}
	local, _ := netip.AddrFromSlice(bytesOf(&raw.laddr)[:size])
	remote, _ := netip.AddrFromSlice(bytesOf(&raw.raddr)[:size])
	s.Local = netip.AddrPortFrom(local.Unmap(), uint16(raw.lport))
	s.Remote = netip.AddrPortFrom(remote.Unmap(), uint16(raw.rport))
	return s
}

func bytesOf(addr *[16]C.uchar) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), len(addr))
}
