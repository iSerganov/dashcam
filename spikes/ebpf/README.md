# spike-ebpf

The Phase 2 spike L1. On a Mac, Dashcam reads what `eslogger` prints. Linux has no such tool, so
Dashcam will load small programs of its own, called probes, into the kernel with eBPF. This spike
answers three questions before the real ones are written:

1. **Which kernel functions can a probe attach to?** `hooks` attaches to every one that the plan
   needs, makes the matching call, and checks that the probe ran. Each has a replacement to fall
   back on.
2. **Are the events right?** `check` starts a program, opens files in awkward ways, connects and
   sends to the DNS port, then compares each event with what it did.
3. **What do the probes cost?** `measure` counts the events and the CPU time of the probes and of
   the program that reads them, and `overhead` times a command with and without them.

```sh
make spike.ebpf                              # hooks, then check
make spike.ebpf.load                         # measure and overhead, over load.sh
make spike.ebpf.agent CONTAINER=dashcam-agent DURATION=600   # measure a working agent
make test.ebpf lint.ebpf                     # the unit tests and the linter
```

## What it needs

- **Docker.** The spike runs as root in a container that may load probes, with none of the
  machine's folders in it but `bin/` and `load.sh`, both read-only.
- **LLVM**, to compile `probes.c`: `brew install llvm` on a Mac, or `clang` and `llvm` on Linux. The
  compiled probes are not in git, so every target compiles them first.

**The kernel is the machine's, not the container's.** On Linux that is the machine's own. On a Mac
it is the kernel of Docker's virtual machine, which has the Mac's architecture: an amd64 image on
Apple silicon still tests an arm64 kernel.

## Measuring a working agent

Give the agent a container of its own, so that nothing else is counted:

```sh
docker run -it --name dashcam-agent node:24 bash
npm install -g @anthropic-ai/claude-code     # in the container, then log in
git clone https://github.com/golang/example && cd example && claude
```

Give it real work: change code, run the tests. Meanwhile, in another terminal, run
`make spike.ebpf.agent CONTAINER=dashcam-agent`. It counts what the shell of `docker run` starts, so
do not start the agent with `docker exec`, and it stops early when that shell ends. Then
`docker rm -f dashcam-agent` removes the container with the login in it.

## Reading the report

- The limit is **3% of a machine with 4 cores**, for the probes and the reader together.
- The kernel runs the probes inside other programs' time, so no process list shows their cost. The
  spike reads it from the kernel's BPF statistics.
- Every other planned hook gets a stub that only counts calls, so the cost of being called is in the
  total. The work that the real probes will do there is not.
- `events lost` counts events that found the buffer full. `calls skipped` counts calls that arrived
  while the same probe was already running on that CPU.

The spike prints counts, times and verdicts, and never a path, an argument or an address. The DNS
probe sees that a question was sent, and does not read it.

`probes.c` is licensed `GPL-2.0 OR BSD-2-Clause`, since the kernel lends some of its helpers only to
GPL-compatible programs. The rest is under the repository's license.
