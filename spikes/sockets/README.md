# spike-sockets

A Phase 0 spike for Gate 0 item G7 (see [doc/phase-0.md](../../doc/phase-0.md)). Endpoint
Security has no network events, so the macOS MVP finds an agent's connections by polling
libproc. Every poll this spike finds the agents by process name, walks their process trees
through parent PIDs, and reads each process's TCP and UDP sockets through cgo (decision D12).

It prints each new connection as it appears, which shows remote addresses, then a summary of
counts and poll times. Only the summary goes into the results doc.

```sh
make spike.sockets                            # 1 minute, agents claude and codex
make spike.sockets SPIKE_ARGS="-duration 5m"
```

No root is needed, because agents run as you. Ctrl-C stops early and still prints the summary.

| Flag | Default | Meaning |
|---|---|---|
| `-agents` | `claude,codex` | Comma-separated process names that start an agent tree |
| `-interval` | `250ms` | Time between polls |
| `-duration` | `1m` | How long to poll |
