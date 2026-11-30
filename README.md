# dashcam
Dashcam — a flight recorder for AI coding agents. Logs what agents actually do on your machine (processes, files, network, privileges), scores each event by severity, and lets you query it from the CLI.

## Status

Phase 0 (foundations) is done: its technical gate is met, and a few owner decisions are still
open. Phase 1, the macOS MVP, comes next.

- [doc/phase-0.md](doc/phase-0.md): the Phase 0 plan, every decision with its reasoning, and the
  frozen event schema and SQLite layout.
- [doc/phase-0-results.md](doc/phase-0-results.md): what was measured, the Gate 0 verdict, and
  what Phase 1 has to take into account.

Phase 1 has started. The store is in place: hash-chained NDJSON segments, rotated hourly and
zstd-compressed once closed, with the chain head kept in the SQLite index. `dashcam verify` checks
a store. The daemon records nothing yet. The store lives in `/Library/Application Support/Dashcam`:
segments in `events/` and the index in `index.db`. The repository also holds the incident replays
and the Phase 0 spikes.

## Requirements

- macOS 26 or later on Apple silicon.
- The Go version in `go.mod`, with cgo (Xcode command line tools) for the socket spike.
- golangci-lint v2.
- For the eslogger spike only: root, and Full Disk Access for the terminal app you run it from.

## Layout

| Path | What it holds |
|---|---|
| `cmd/dashcam` | The CLI that queries the store. `dashcam sessions` lists agent sessions; `dashcam query` lists the events that match its filters, as a table, JSON or NDJSON, or counts them with `--group-by`; `dashcam tail` (`query --follow`) shows new events as they are recorded; `dashcam explain` shows why an event got its score; `dashcam status` reports the store and says when the size cap shortened the history; `dashcam verify` checks the hash chain of every stored record |
| `cmd/dashcamd` | The daemon that records agent activity into the store |
| `internal/event` | Event schema v1: events, sessions, kinds, path classes and severity levels |
| `internal/event/synth` | Deterministic synthetic events for benchmarks and tests |
| `internal/store` | Writes records to the segments and the index, bringing the index level with the segments when opened; applies retention (14 days within 20 GB by default), recording each removal in the chain; reads events with their full records; verifies the hash chain; rebuilds the index; the store's folder layout |
| `internal/store/chain` | The hash chain that links every stored record to the one before it |
| `internal/store/segment` | Hourly NDJSON segment files, the store's record of truth; closed segments are zstd-compressed |
| `internal/store/index` | The SQLite index over the event log and the chain head, the queries behind `dashcam query`, and their benchmark |
| `replays/` | Safe, sandboxed replays of the incident patterns Dashcam must flag |
| `spikes/` | Phase 0 experiments: `eslogger`, `sockets` (libproc) and `nettop` |
| `testdata/eslogger/` | Sanitized eslogger output per macOS version, for decoder tests |
| `doc/` | Plans, decisions and results |

## Development

| Task | Command |
|---|---|
| Build | `make build` |
| Build `dashcam` and `dashcamd` into `bin/` | `make bin` |
| Test | `make test` |
| Lint | `make lint` |
| Benchmarks | `make bench` |
| Index benchmark: group-by and sessions over 1M events (about 30 s) | `make bench.store` |
| Query benchmark: first page of full records for every filter, and two read to the end, 1M events (about 65 s) | `make bench.query` |
| Rebuild the index from 1M events in segments (about 2 min) | `make bench.rebuild` |
| Write 1M events to segments, then time `dashcam verify` (about 30 s) | `make bench.verify` |
| eslogger cost: rate, agent share and CPU (root) | `make spike.eslogger` |
| Record eslogger fixtures for this macOS (root) | `make fixtures.eslogger` |
| Socket polling of agent process trees | `make spike.sockets` |
| nettop byte counts for short flows | `make spike.nettop` |

GitHub Actions runs on every pull request and every push to `master`. `ci.yml` builds on macOS
and Linux, checks that `go.mod` and `go.sum` are tidy, and lints and tests on macOS.
`security.yml` runs govulncheck and a Trivy scan of dependencies, secrets and config, also
weekly. Actions are pinned to full commit SHAs, and Dependabot opens weekly update PRs for Go
modules and actions.

Each spike's README explains its flags and output. Pass flags with `SPIKE_ARGS`, for example
`make spike.eslogger SPIKE_ARGS="-duration 2m"`.
