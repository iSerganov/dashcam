//go:build linux && ebpf

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/btf"
)

// how is the way a hook sees a call.
type how int

const (
	entry   how = iota // before a kernel function runs
	exit               // after it returned, with its result
	trace              // a tracepoint
	packets            // a socket filter that sees packets, not calls
)

func (h how) String() string {
	return [...]string{"fentry", "fexit", "tracepoint", "socket filter"}[h]
}

func (h how) attachType() ebpf.AttachType {
	return map[how]ebpf.AttachType{
		entry: ebpf.AttachTraceFEntry, exit: ebpf.AttachTraceFExit, trace: ebpf.AttachTraceRawTp,
	}[h]
}

type hook struct {
	how how
	fn  string
}

// activity is something an agent does, the call that makes it happen, and the hooks that may see
// it, best first.
type activity struct {
	name    string
	trigger func(ctx context.Context, dir string) error
	hooks   []hook
}

var (
	// The fallback for every way to read or write: it sees the call, and not how many bytes it moved.
	anyFileAccess = hook{entry, "security_file_permission"}
	anySend       = hook{entry, "security_socket_sendmsg"}
)

// activities is every hook that L4 to L7 plan to use, with its replacements.
func activities() []activity {
	return []activity{
		{"process: exec", spawn, []hook{{trace, "sched_process_exec"}, {entry, "security_bprm_committed_creds"}}},
		{"process: fork", spawn, []hook{{trace, "sched_process_fork"}}},
		{"process: exit", spawn, []hook{{trace, "sched_process_exit"}}},
		{"file: open", readFile, []hook{{entry, "security_file_open"}, {entry, "vfs_open"}}},
		{"file: read", readFile, []hook{{exit, "vfs_read"}, anyFileAccess}},
		{"file: write", writeFile, []hook{{exit, "vfs_write"}, anyFileAccess}},
		{"file: readv", readvFile, []hook{{exit, "vfs_readv"}, anyFileAccess}},
		{"file: writev", writevFile, []hook{{exit, "vfs_writev"}, anyFileAccess}},
		{"file: read through io_uring", ringRead, []hook{{exit, "io_read"}, anyFileAccess}},
		{"file: write through io_uring", ringWrite, []hook{{exit, "io_write"}, anyFileAccess}},
		{"file: copy_file_range", copyRange, []hook{{exit, "vfs_copy_file_range"}, anyFileAccess}},
		{"file: sendfile", sendFile, []hook{{exit, "do_splice_direct"}, anyFileAccess}},
		{"file: last close", readFile, []hook{{entry, "__fput"}, {entry, "filp_close"}}},
		{"file: create", createFile, []hook{{entry, "security_path_mknod"}, {entry, "security_inode_create"}}},
		{"file: mkdir", makeDir, []hook{{entry, "security_path_mkdir"}, {entry, "security_inode_mkdir"}}},
		{"file: unlink", removeFile, []hook{{entry, "security_path_unlink"}, {entry, "security_inode_unlink"}}},
		{"file: rmdir", makeDir, []hook{{entry, "security_path_rmdir"}, {entry, "security_inode_rmdir"}}},
		{"file: rename", renameFile, []hook{{entry, "security_path_rename"}, {entry, "security_inode_rename"}}},
		{"file: link", linkFile, []hook{{entry, "security_path_link"}, {entry, "security_inode_link"}}},
		{"file: symlink", symlinkFile, []hook{{entry, "security_path_symlink"}, {entry, "security_inode_symlink"}}},
		{"file: chmod", chmodFile, []hook{{entry, "security_path_chmod"}, {entry, "chmod_common"}}},
		{"file: chown", chownFile, []hook{{entry, "security_path_chown"}, {entry, "chown_common"}}},
		{"file: truncate", truncateFile, []hook{{entry, "security_path_truncate"}, {entry, "vfs_truncate"}}},
		{"file: mapped for writing", mapFile, []hook{{entry, "security_mmap_file"}}},
		{"network: TCP connect", exchangeTCP, []hook{{entry, "tcp_connect"}, {entry, "security_socket_connect"}}},
		{"network: TCP accept", exchangeTCP, []hook{{exit, "inet_csk_accept"}, {entry, "security_socket_accept"}}},
		{"network: TCP listen", exchangeTCP, []hook{{entry, "inet_csk_listen_start"}, {entry, "security_socket_listen"}}},
		{"network: TCP close", exchangeTCP, []hook{{entry, "tcp_close"}, {entry, "tcp_set_state"}}},
		{"network: TCP bytes sent", exchangeTCP, []hook{{exit, "tcp_sendmsg"}, anySend}},
		{"network: TCP bytes received", exchangeTCP, []hook{{entry, "tcp_cleanup_rbuf"}, {exit, "tcp_recvmsg"}}},
		{"network: UDP send, IPv4", askDNS4, []hook{{entry, "udp_sendmsg"}, anySend}},
		{"network: UDP send, IPv6", askDNS6, []hook{{entry, "udpv6_sendmsg"}, anySend}},
		{"network: DNS packets", askDNS4, []hook{{packets, "port 53"}}},
		{"network: UDP receive", exchangeUDP, []hook{{exit, "udp_recvmsg"}}},
		{"privilege: user ID change", changeUser, []hook{{entry, "security_task_fix_setuid"}, {entry, "commit_creds"}}},
		{"privilege: capability change", setCapabilities, []hook{{entry, "security_capset"}, {entry, "commit_creds"}}},
		{"system: another process's memory", readChildMemory, []hook{{entry, "security_ptrace_access_check"}}},
		{"system: module load from a file", loadBadModuleFile, []hook{{entry, "security_kernel_read_file"}}},
		{"system: module load from memory", loadBadModule, []hook{{entry, "security_kernel_load_data"}}},
		{"system: eBPF load", createMap, []hook{{entry, "security_bpf"}}},
	}
}

// result is what became of one hook.
type result struct {
	hook

	calls     uint64
	attachErr error
	runErr    error
}

func (r result) String() string {
	switch {
	case errors.Is(r.attachErr, ebpf.ErrNotSupported) || errors.Is(r.attachErr, btf.ErrNotFound):
		return "not in this kernel"
	case r.attachErr != nil:
		return "does not attach: " + firstLine(r.attachErr)
	case r.runErr != nil:
		return "not tested: " + firstLine(r.runErr)
	case r.calls == 0:
		return "attaches, but does not fire"
	}
	return "works"
}

func (r result) works() bool {
	return r.attachErr == nil && r.runErr == nil && r.calls > 0
}

func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}

// verdict names the first hook that sees the activity, and says whether one does.
func verdict(results []result) (string, bool) {
	for i, r := range results {
		if !r.works() {
			continue
		}
		if i == 0 {
			return "first choice", true
		}
		return "replacement: " + r.fn, true
	}
	return "UNSEEN", false
}

// runHooks attaches every hook in turn, triggers it, and prints which ones fired.
func runHooks(ctx context.Context, out io.Writer) (err error) {
	dir, err := os.MkdirTemp("", "spike-ebpf-")
	if err != nil {
		return fmt.Errorf("make a folder for the triggers: %w", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	l, err := newLoader(watch{})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, l.close()) }()
	if err := l.add(os.Getpid()); err != nil {
		return err
	}
	tree, err := l.load(probesProgTreeFork)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, tree.close()) }()

	var table strings.Builder
	fmt.Fprintln(&table, "ACTIVITY\tHOOK\tRESULT\tVERDICT\tARGUMENTS")
	unseen := 0
	for _, a := range activities() {
		results := make([]result, 0, len(a.hooks))
		for _, h := range a.hooks {
			results = append(results, l.try(ctx, h, a.trigger, dir))
		}
		summary, seen := verdict(results)
		if !seen {
			unseen++
		}
		for i, r := range results {
			if i > 0 {
				a.name, summary = "", ""
			}
			fmt.Fprintf(&table, "%s\t%s %s\t%s\t%s\t%s\n", a.name, r.how, r.fn, r, summary, l.arguments(r.hook))
		}
	}
	if err := printTable(out, table.String()); err != nil {
		return err
	}
	if unseen > 0 {
		return fmt.Errorf("%d activities have no working hook", unseen)
	}
	return nil
}

// try attaches a hook, runs its trigger and counts the calls the hook saw.
func (l *loader) try(ctx context.Context, h hook, trigger func(context.Context, string) error, dir string) (r result) {
	r.hook = h
	p, err := l.loadHook(h)
	if err != nil {
		r.attachErr = err
		return r
	}
	defer func() { r.runErr = errors.Join(r.runErr, p.close()) }()
	before, err := p.counter(counterStubCalls)
	if err != nil {
		r.runErr = err
		return r
	}
	dir, err = os.MkdirTemp(dir, "")
	if err != nil {
		r.runErr = err
		return r
	}
	if err := trigger(ctx, dir); err != nil {
		r.runErr = err
		return r
	}
	// The kernel finishes some closes just after the call returns.
	time.Sleep(10 * time.Millisecond)
	after, err := p.counter(counterStubCalls)
	r.calls, r.runErr = after-before, err
	return r
}

// arguments gives a function's parameters in the running kernel, which change between versions.
func (l *loader) arguments(h hook) string {
	if h.how == trace || h.how == packets {
		return ""
	}
	kernel, err := l.cache.Kernel()
	if err != nil {
		return ""
	}
	var fn *btf.Func
	if err := kernel.TypeByName(h.fn, &fn); err != nil {
		return ""
	}
	proto, ok := fn.Type.(*btf.FuncProto)
	if !ok {
		return ""
	}
	names := make([]string, 0, len(proto.Params))
	for _, p := range proto.Params {
		names = append(names, p.Name)
	}
	return strings.Join(names, ", ")
}
