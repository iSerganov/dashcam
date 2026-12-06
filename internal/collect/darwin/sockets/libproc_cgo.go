//go:build darwin && cgo

package sockets

/*
#include <libproc.h>
#include <sys/proc_info.h>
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

// dc_sockets copies up to max internet sockets of pid into out. It returns how many it
// copied, or -1 when the process cannot be read.
static int dc_sockets(int pid, dc_socket *out, int max) {
	int size = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, NULL, 0);
	if (size <= 0) return -1;
	struct proc_fdinfo *fds = malloc(size);
	if (fds == NULL) return -1;
	size = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, size);
	int n = 0;
	for (int i = 0; i < size / (int)PROC_PIDLISTFD_SIZE && n < max; i++) {
		if (fds[i].proc_fdtype != PROX_FDTYPE_SOCKET) continue;
		struct socket_fdinfo si;
		if (proc_pidfdinfo(pid, fds[i].proc_fd, PROC_PIDFDSOCKETINFO, &si, sizeof si) != sizeof si) continue;
		int family = si.psi.soi_family;
		if (family != AF_INET && family != AF_INET6) continue;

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
		s->family = family;
		s->proto = si.psi.soi_protocol;
		s->lport = ntohs((uint16_t)in->insi_lport);
		s->rport = ntohs((uint16_t)in->insi_fport);
		if (family == AF_INET) {
			memcpy(s->laddr, &in->insi_laddr.ina_46.i46a_addr4, 4);
			memcpy(s->raddr, &in->insi_faddr.ina_46.i46a_addr4, 4);
		} else {
			memcpy(s->laddr, &in->insi_laddr.ina_6, 16);
			memcpy(s->raddr, &in->insi_faddr.ina_6, 16);
		}
		n++;
	}
	free(fds);
	return n;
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

// maxSocketsPerProcess bounds what one process can add to a snapshot.
const maxSocketsPerProcess = 1024

var tcpStates = [...]string{
	"CLOSED", "LISTEN", "SYN_SENT", "SYN_RECEIVED", "ESTABLISHED", "CLOSE_WAIT",
	"FIN_WAIT_1", "CLOSING", "LAST_ACK", "FIN_WAIT_2", "TIME_WAIT",
}

// Available reports whether this build can read sockets.
func Available() bool { return true }

// Snapshot returns the sockets of each of pids, in order. A process that cannot be read, because
// it exited or belongs to another user, is left out.
func Snapshot(pids []int) []Process {
	buf := make([]C.dc_socket, maxSocketsPerProcess)
	out := make([]Process, 0, len(pids))
	for _, pid := range pids {
		var sec, usec C.int64_t
		if C.dc_start(C.int(pid), &sec, &usec) != 0 {
			continue
		}
		n := int(C.dc_sockets(C.int(pid), &buf[0], C.int(len(buf))))
		if n < 0 {
			continue
		}
		p := Process{PID: pid, Start: time.Unix(int64(sec), int64(usec)*int64(time.Microsecond)).UTC(), Sockets: make([]Socket, 0, n)}
		for i := range buf[:n] {
			p.Sockets = append(p.Sockets, convert(&buf[i]))
		}
		out = append(out, p)
	}
	return out
}

func convert(raw *C.dc_socket) Socket {
	s := Socket{Proto: UDP, State: StateNone}
	if raw.proto == C.IPPROTO_TCP {
		s.Proto = TCP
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

// bytesOf views a C address array as Go bytes without copying it.
func bytesOf(addr *[16]C.uchar) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), len(addr))
}
