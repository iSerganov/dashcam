//go:build ignore

// SPDX-License-Identifier: GPL-2.0 OR BSD-2-Clause

// The spike's kernel programs. They only read: none of them blocks a call or changes its result.

typedef unsigned char __u8;
typedef unsigned short __u16;
typedef unsigned int __u32;
typedef unsigned long long __u64;

#define SEC(name) __attribute__((section(name), used))
#define __always_inline inline __attribute__((always_inline))
#define __uint(name, val) int(*name)[val]
#define __type(name, val) typeof(val) *name

static void *(*const bpf_map_lookup_elem)(void *map, const void *key) = (void *)1;
static long (*const bpf_map_update_elem)(void *map, const void *key, const void *value, __u64 flags) = (void *)2;
static long (*const bpf_map_delete_elem)(void *map, const void *key) = (void *)3;
static __u64 (*const bpf_get_current_pid_tgid)(void) = (void *)14;
static long (*const bpf_skb_load_bytes_relative)(const void *skb, __u32 offset, void *to, __u32 len, __u32 start) = (void *)68;
static long (*const bpf_probe_read_user)(void *dst, __u32 size, const void *src) = (void *)112;
static long (*const bpf_probe_read_kernel)(void *dst, __u32 size, const void *src) = (void *)113;
static long (*const bpf_probe_read_kernel_str)(void *dst, __u32 size, const void *src) = (void *)115;
static long (*const bpf_ringbuf_output)(void *map, void *data, __u64 size, __u64 flags) = (void *)130;
static long (*const bpf_d_path)(void *path, char *buf, __u32 size) = (void *)147;
static struct task_struct *(*const bpf_get_current_task_btf)(void) = (void *)158;

#define BPF_MAP_TYPE_HASH 1
#define BPF_MAP_TYPE_PERCPU_ARRAY 6
#define BPF_MAP_TYPE_RINGBUF 27
#define BPF_HDR_START_NET 1

// The fields the probes read, and no others. The loader finds each one's real offset in the
// running kernel's type information.
#pragma clang attribute push(__attribute__((preserve_access_index)), apply_to = record)

struct vfsmount {
	struct dentry *mnt_root;
};

struct path {
	struct vfsmount *mnt;
	struct dentry *dentry;
};

struct qstr {
	const unsigned char *name;
};

struct dentry {
	struct dentry *d_parent;
	struct qstr d_name;
};

struct mount {
	struct mount *mnt_parent;
	struct dentry *mnt_mountpoint;
	struct vfsmount mnt;
};

struct file {
	struct path f_path;
};

struct fs_struct {
	struct path root;
};

struct mm_struct {
	unsigned long arg_start;
	unsigned long arg_end;
};

typedef struct {
	int counter;
} atomic_t;

struct signal_struct {
	atomic_t live;
};

struct task_struct {
	int tgid;
	struct mm_struct *mm;
	struct fs_struct *fs;
	struct signal_struct *signal;
	struct task_struct *real_parent;
};

struct in6_addr {
	__u8 bytes[16];
};

struct sock_common {
	__u32 skc_daddr;
	__u16 skc_dport;
	__u16 skc_family;
	struct in6_addr skc_v6_daddr;
};

struct sock {
	struct sock_common __sk_common;
};

struct msghdr {
	void *msg_name;
};

#pragma clang attribute pop

#define READ(src, field)                                                                           \
	({                                                                                         \
		typeof((src)->field) value = 0;                                                    \
		bpf_probe_read_kernel(&value, sizeof(value),                                       \
				      __builtin_preserve_access_index(&(src)->field));             \
		value;                                                                             \
	})

#define AF_INET 2
#define AF_INET6 10
#define PATH_SIZE 4096
#define NAME_SIZE 256
#define MAX_DEPTH 64
#define DNS_PORT 53

enum kind { KIND_EXEC = 1, KIND_OPEN, KIND_CONNECT, KIND_DNS };

struct event {
	__u32 kind;
	__u32 pid;
	__u32 data_len;
	__u32 built_len;
	__u16 family;
	__u16 port;
	__u8 addr[16];
	__u32 pad;
	__u8 data[PATH_SIZE];
	__u8 built[PATH_SIZE + NAME_SIZE];
};

#define HEADER_SIZE __builtin_offsetof(struct event, data)

enum counter { LOST, OTHER_DNS, STUB_CALLS, COUNTERS };

// Watch every process but this program, instead of the ones in tree.
volatile const __u8 watch_all;
// The spike's own process, which watch_all leaves out: reading events must not make more of them.
volatile const __u32 self;
// Also build each opened file's path by walking its directory entries, as deletes will need.
volatile const __u8 build_paths;

struct {
	__uint(type, BPF_MAP_TYPE_HASH);
	__uint(max_entries, 65536);
	__type(key, __u32);
	__type(value, __u8);
} tree SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_RINGBUF);
	__uint(max_entries, 16 * 1024 * 1024);
} events SEC(".maps");

struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__uint(max_entries, COUNTERS);
	__type(key, __u32);
	__type(value, __u64);
} counters SEC(".maps");

// One slot for each kind. The kernel does not run a program again on a CPU where it is already
// running, so two calls never share a slot.
struct {
	__uint(type, BPF_MAP_TYPE_PERCPU_ARRAY);
	__uint(max_entries, KIND_DNS + 1);
	__type(key, __u32);
	__type(value, struct event);
} scratch SEC(".maps");

static __always_inline void count(__u32 which)
{
	__u64 *n = bpf_map_lookup_elem(&counters, &which);

	if (n)
		*n += 1;
}

static __always_inline int watched(__u32 tgid)
{
	if (watch_all)
		return tgid != self;
	return bpf_map_lookup_elem(&tree, &tgid) != 0;
}

static __always_inline __u32 current_tgid(void)
{
	return bpf_get_current_pid_tgid() >> 32;
}

static __always_inline struct event *new_event(__u32 kind, __u32 tgid)
{
	struct event *e = bpf_map_lookup_elem(&scratch, &kind);

	if (!e)
		return 0;
	e->kind = kind;
	e->pid = tgid;
	e->data_len = 0;
	e->built_len = 0;
	e->family = 0;
	e->port = 0;
	__builtin_memset(e->addr, 0, sizeof(e->addr));
	return e;
}

static __always_inline void send(struct event *e, __u64 size)
{
	if (bpf_ringbuf_output(&events, e, size, 0))
		count(LOST);
}

SEC("tp_btf/sched_process_fork")
int tree_fork(__u64 *ctx)
{
	struct task_struct *parent = (void *)ctx[0];
	struct task_struct *child = (void *)ctx[1];
	__u32 from = parent->tgid, to = child->tgid;
	__u8 one = 1;

	if (from != to && bpf_map_lookup_elem(&tree, &from))
		bpf_map_update_elem(&tree, &to, &one, 0);
	return 0;
}

SEC("tp_btf/sched_process_exit")
int tree_exit(__u64 *ctx)
{
	struct task_struct *task = (void *)ctx[0];
	__u32 tgid = task->tgid;

	if (task->signal->live.counter == 0)
		bpf_map_delete_elem(&tree, &tgid);
	return 0;
}

SEC("tp_btf/sched_process_exec")
int record_exec(__u64 *ctx)
{
	struct task_struct *task = (void *)ctx[0];
	__u32 tgid = task->tgid;
	unsigned long start, size;
	struct event *e;

	if (!watched(tgid))
		return 0;
	e = new_event(KIND_EXEC, tgid);
	if (!e)
		return 0;
	start = task->mm->arg_start;
	size = task->mm->arg_end - start;
	if (size > PATH_SIZE - 1)
		size = PATH_SIZE - 1;
	size &= PATH_SIZE - 1;
	if (bpf_probe_read_user(e->data, size, (void *)start))
		size = 0;
	e->data_len = size;
	send(e, HEADER_SIZE + size);
	return 0;
}

// Writes the names from the file up to the process's root, deepest first, each with its final zero.
static __always_inline __u32 build_path(struct path *path, __u8 *buf)
{
	struct task_struct *task = bpf_get_current_task_btf();
	struct fs_struct *fs = READ(task, fs);
	struct dentry *root_dentry = READ(fs, root.dentry);
	struct vfsmount *root_mnt = READ(fs, root.mnt);
	struct dentry *dentry = READ(path, dentry);
	struct vfsmount *mnt = READ(path, mnt);
	__u32 off = 0;

	for (int i = 0; i < MAX_DEPTH; i++) {
		struct dentry *parent;
		long n;

		if (dentry == root_dentry && mnt == root_mnt)
			break;
		if (dentry == READ(mnt, mnt_root)) {
			struct mount *m = (void *)mnt - __builtin_preserve_field_info(((struct mount *)0)->mnt, 0);
			struct mount *up = READ(m, mnt_parent);

			if (up == m)
				break;
			dentry = READ(m, mnt_mountpoint);
			mnt = __builtin_preserve_access_index(&up->mnt);
			continue;
		}
		parent = READ(dentry, d_parent);
		if (parent == dentry)
			break;
		off &= PATH_SIZE - 1;
		n = bpf_probe_read_kernel_str(buf + off, NAME_SIZE, READ(dentry, d_name.name));
		if (n < 0)
			break;
		off += n;
		dentry = parent;
	}
	return off;
}

SEC("fentry/security_file_open")
int record_open(__u64 *ctx)
{
	struct file *file = (void *)ctx[0];
	__u32 tgid = current_tgid();
	struct event *e;
	long n;

	if (!watched(tgid))
		return 0;
	e = new_event(KIND_OPEN, tgid);
	if (!e)
		return 0;
	n = bpf_d_path(&file->f_path, (char *)e->data, PATH_SIZE);
	if (n < 0)
		n = 0;
	n &= PATH_SIZE - 1;
	e->data_len = n;
	if (build_paths) {
		e->built_len = build_path(&file->f_path, e->built);
		send(e, sizeof(*e));
		return 0;
	}
	send(e, HEADER_SIZE + n);
	return 0;
}

SEC("fentry/tcp_connect")
int record_connect(__u64 *ctx)
{
	struct sock *sk = (void *)ctx[0];
	__u32 tgid = current_tgid();
	struct event *e;

	if (!watched(tgid))
		return 0;
	e = new_event(KIND_CONNECT, tgid);
	if (!e)
		return 0;
	e->family = sk->__sk_common.skc_family;
	e->port = __builtin_bswap16(sk->__sk_common.skc_dport);
	if (e->family == AF_INET)
		bpf_probe_read_kernel(e->addr, 4, __builtin_preserve_access_index(&sk->__sk_common.skc_daddr));
	else
		bpf_probe_read_kernel(e->addr, 16, __builtin_preserve_access_index(&sk->__sk_common.skc_v6_daddr));
	send(e, HEADER_SIZE);
	return 0;
}

// Records that a process asked a DNS server something. It does not read what.
static __always_inline int record_dns(struct sock *sk, struct msghdr *msg)
{
	__u32 tgid = current_tgid();
	// The family, then the port, in both sockaddr_in and sockaddr_in6.
	__u16 name[2] = {};
	__u16 port = sk->__sk_common.skc_dport;
	struct event *e;

	if (msg->msg_name) {
		bpf_probe_read_kernel(name, sizeof(name), msg->msg_name);
		port = name[1];
	}
	if (port != __builtin_bswap16(DNS_PORT))
		return 0;
	if (!watched(tgid)) {
		count(OTHER_DNS);
		return 0;
	}
	e = new_event(KIND_DNS, tgid);
	if (!e)
		return 0;
	e->family = sk->__sk_common.skc_family;
	e->port = DNS_PORT;
	send(e, HEADER_SIZE);
	return 0;
}

SEC("fentry/udp_sendmsg")
int record_dns4(__u64 *ctx)
{
	struct sock *sk = (void *)ctx[0];

	// An IPv6 socket asks an IPv4 server: udpv6_sendmsg calls this function, and has a probe itself.
	if (sk->__sk_common.skc_family == AF_INET6)
		return 0;
	return record_dns((void *)ctx[0], (void *)ctx[1]);
}

SEC("fentry/udpv6_sendmsg")
int record_dns6(__u64 *ctx)
{
	return record_dns((void *)ctx[0], (void *)ctx[1]);
}

// Counts the calls that watched processes make. The loader attaches copies of it to every hook that
// has no probe of its own.
SEC("fentry/vfs_open")
int stub(__u64 *ctx)
{
	if (watched(current_tgid()))
		count(STUB_CALLS);
	return 0;
}

// Counts the DNS packets on a packet socket, which sees every process's.
SEC("socket")
int dns_packets(void *skb)
{
	__u8 first = 0, protocol = 0;
	__u16 ports[2] = {};
	__u32 header = 40;

	if (bpf_skb_load_bytes_relative(skb, 0, &first, 1, BPF_HDR_START_NET))
		return 0;
	if (first >> 4 == 4)
		header = (first & 15) * 4;
	if (bpf_skb_load_bytes_relative(skb, first >> 4 == 4 ? 9 : 6, &protocol, 1, BPF_HDR_START_NET))
		return 0;
	if (protocol != 17 || bpf_skb_load_bytes_relative(skb, header, ports, sizeof(ports), BPF_HDR_START_NET))
		return 0;
	if (ports[0] == __builtin_bswap16(DNS_PORT) || ports[1] == __builtin_bswap16(DNS_PORT))
		count(STUB_CALLS);
	return 0;
}

char __license[] SEC("license") = "Dual BSD/GPL";
