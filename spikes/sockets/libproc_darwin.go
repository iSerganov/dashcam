//go:build darwin

package main

/*
#include <libproc.h>
#include <sys/proc_info.h>
#include <netinet/in.h>
#include <stdlib.h>
#include <string.h>

// dc_socket is the flat copy of the socket_fdinfo fields the spike needs. socket_fdinfo is a
// nest of unions that cgo hands to Go as raw bytes, so C reads it and Go reads this.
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

// dc_name copies the name of pid into out and returns its length, or 0 when it cannot be read.
static int dc_name(int pid, char *out, int size) {
	return proc_name(pid, out, (uint32_t)size);
}

// dc_ppid returns the parent PID of pid, or -1 when the process cannot be read.
static int dc_ppid(int pid) {
	struct proc_bsdinfo info;
	if (proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, sizeof info) != sizeof info) return -1;
	return (int)info.pbi_ppid;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"net/netip"
	"unsafe"
)

const maxSocketsPerProcess = 1024

var errListProcesses = errors.New("list processes")

var tcpStates = [...]string{
	"CLOSED", "LISTEN", "SYN_SENT", "SYN_RECEIVED", "ESTABLISHED", "CLOSE_WAIT",
	"FIN_WAIT_1", "CLOSING", "LAST_ACK", "FIN_WAIT_2", "TIME_WAIT",
}

// socketsOf returns the TCP and UDP sockets pid holds open.
func socketsOf(pid int) ([]socket, error) {
	buf := make([]C.dc_socket, maxSocketsPerProcess)
	n := int(C.dc_sockets(C.int(pid), &buf[0], C.int(len(buf))))
	if n < 0 {
		return nil, fmt.Errorf("read sockets of pid %d", pid)
	}
	out := make([]socket, 0, n)
	for _, raw := range buf[:n] {
		out = append(out, convert(&raw))
	}
	return out, nil
}

func convert(raw *C.dc_socket) socket {
	s := socket{proto: protoUDP, state: "-"}
	if raw.proto == C.IPPROTO_TCP {
		s.proto = protoTCP
		if st := int(raw.state); st >= 0 && st < len(tcpStates) {
			s.state = tcpStates[st]
		}
	}
	size := 16
	if raw.family == C.AF_INET {
		size = 4
	}
	local, _ := netip.AddrFromSlice(bytesOf(&raw.laddr)[:size])
	remote, _ := netip.AddrFromSlice(bytesOf(&raw.raddr)[:size])
	s.local = netip.AddrPortFrom(local, uint16(raw.lport))
	s.remote = netip.AddrPortFrom(remote, uint16(raw.rport))
	return s
}

// bytesOf views a C address array as Go bytes without copying it.
func bytesOf(addr *[16]C.uchar) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), len(addr))
}

// parentOf returns the parent PID of every process given, skipping any that cannot be read,
// such as other users' processes when the spike does not run as root.
func parentOf(pids []int) map[int]int {
	parents := make(map[int]int, len(pids))
	for _, pid := range pids {
		if ppid := int(C.dc_ppid(C.int(pid))); ppid >= 0 {
			parents[pid] = ppid
		}
	}
	return parents
}

// nameOf returns the process name of pid, or "" when it cannot be read.
func nameOf(pid int) string {
	var buf [256]C.char
	if C.dc_name(C.int(pid), &buf[0], C.int(len(buf))) <= 0 {
		return ""
	}
	return C.GoString(&buf[0])
}

// allPIDs returns the PID of every running process.
func allPIDs() ([]int, error) {
	n := int(C.proc_listallpids(nil, 0))
	if n <= 0 {
		return nil, errListProcesses
	}
	buf := make([]C.int, n*2)
	n = int(C.proc_listallpids(unsafe.Pointer(&buf[0]), C.int(len(buf)*C.sizeof_int)))
	if n <= 0 {
		return nil, errListProcesses
	}
	pids := make([]int, n)
	for i := range pids {
		pids[i] = int(buf[i])
	}
	return pids, nil
}
