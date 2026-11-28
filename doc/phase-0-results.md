# Phase 0 results

Measured outcomes for the Gate 0 items in [phase-0.md](phase-0.md). Each section is filled in by
the PR that measures it. Only numbers are recorded here, never raw output from a developer's
machine (decision D13).

## G3: store benchmark

Run with `make bench.store` on the reference Mac (Apple silicon, macOS 26.5). The benchmark loads
1,000,000 events from the synthetic generator (seed 1, about 29 days of activity, 470 sessions),
then runs each query 20 times. It reports the mean time to fetch the first page of 50 rows. The
SQL mirrors each `dashcam query` option with the CLI defaults (`--since 24h`, `--min-level LOW`,
newest first) unless the option overrides them.

**Result: pass.** Every query returns in under 200 ms. The slowest is `--group-by model` at
92 ms.

| Query | Mean | Index used |
|---|---:|---|
| defaults (last 24 h, LOW and above) | 0.4 ms | `events_by_ts` |
| `--session latest` | 0.1 ms | `events_by_session_level` |
| `--agent codex-cli --since 7d` | 1.9 ms | `events_by_agent` |
| `--provider openai --model 'gpt-5*' --since 30d` | 42 ms | `events_by_model` |
| `--min-level HIGH --since 7d --sort level` | 0.1 ms | `events_by_level` |
| `--kind 'net.*' --since 30d --order asc` | 1.4 ms | `events_by_ts` |
| `--path '~/.aws/*' --since 30d` | 7.4 ms | `events_by_path` |
| `--unexplained --since 7d` | 1.4 ms | `events_by_ts` |
| `--group-by agent --since 30d` | 77 ms | `events_by_agent` (covering) |
| `--group-by model --since 30d` | 92 ms | `events_by_model` (covering) |
| `--group-by session --since 24h` | 40 ms | `events_by_session_level` (covering) |
| `dashcam sessions --since 24h` | 0.05 ms | full scan of `sessions` |

Inserts in batches of 1,000 run at about 120,000 events per second. That is twelve times the
10,000 events per second the roadmap's completeness target is set at.

Notes:
- The group-by queries count every row in their window. They are the queries most likely to
  slow down on an older Mac or a larger store. A store well past 1M events may need per-hour
  count rollups. That is a Phase 1 (M3) decision, not a Gate 0 one.
- Index changes made because of these numbers are recorded under D10 in `phase-0.md`.

## G5: eslogger cost

Run with `make spike.eslogger` on the reference Mac (16 cores) for 10 minutes while Claude Code
worked on a task in a real repository. The spike subscribed to all 23 roadmap events and decoded
every line, as the Phase 1 collector will.

**Result: pass.** eslogger plus decoding used **1.11% of the machine's CPU**, against a target of
3%.

| Measure | Value |
|---|---:|
| Events per second, whole system | 2,273 |
| Share from agent process trees | 34.2% |
| Dropped events (gaps in `global_seq_num`) | 0 |
| Undecodable lines | 0 |
| CPU, eslogger | 13.2% of one core |
| CPU, decoding in Go | 4.6% of one core |
| CPU, together | 17.8% of one core = **1.11% of all cores** |

| Event | Per second | From agents |
|---|---:|---:|
| `close` | 1,240 | 30% |
| `open` | 586 | 58% |
| `write` | 253 | 8% |
| `readdir` | 126 | 16% |
| `fork`, `exit` | 17 each | 12% |
| `create`, `unlink` | 10 each | 55–58% |
| `exec` | 5 | 39% |
| all others | under 4 each | — |

A 94-second run with no agent busy saw 1,509 events per second, and cost the same: 18.2% of one
core. The cost does not grow in step with event volume, so at this workload G5 has about three
times headroom.

## G6: eslogger fixtures

Recorded with `make fixtures.eslogger` into `testdata/eslogger/26.5/`: up to three sanitized
events per type, from the trigger script's own process tree only. `list-events.txt` holds the
104 events this eslogger offers.

**Result: 14 of 23 roadmap events captured**, which is every event a safe script can cause:
`close`, `create`, `exec`, `exit`, `fork`, `open`, `readdir`, `rename`, `setmode`, `setowner`,
`setuid`, `sudo`, `unlink`, `write`.

| Not captured | Why a safe script cannot cause it |
|---|---|
| `su` | Asks for a password at the terminal |
| `authorization_judgement` | Comes from an authorization dialog |
| `tcc_modify` | Changes the Mac's privacy settings |
| `btm_launch_item_add` | Registers a real login or background item |
| `kextload` | Loads a kernel extension |
| `get_task` | `vmmap` on the script's own shell caused none in its tree |
| `trace` | Needs a debugger to attach to a process |
| `remote_thread_create` | Is code injection into another process |
| `screensharing_attach` | Needs a screen-sharing session |

The spike runs did see `setuid`, `get_task`, `sudo`, `authorization_judgement` and
`tcc_modify` from other processes on the machine, so eslogger delivers them. The Phase 1 decoder
needs fixtures for the 9 missing events from a throwaway macOS virtual machine, where they can be
caused without risk.

## eslogger findings

- **eslogger reports nothing from its own process group.** No event from any process the spike
  started arrived until the trigger ran in a new session. In Phase 1, a process that shares
  eslogger's process group is invisible to Dashcam. dashcamd running as a launchd daemon has a
  process group of its own, but this needs a test.
- **macOS 26.5 offers the `write` event.** An earlier check cut the event list off at 100 lines
  and missed it, and D7 briefly said otherwise.
- **eslogger can filter by program path** (`--select <path prefix>`). It cannot follow a process
  tree, so it does not replace filtering in Go, but it weakens the roadmap's "eslogger cannot
  filter by process" risk.
- **`close` is 55% of all events** and most of eslogger's cost. If CPU becomes a problem, it is
  the first subscription to look at, at the price of the "file was modified" signal D7 uses.

## G7: socket polling

Measured by `make test` (a TCP connection and a connected UDP socket opened by the test process),
and by a 30-second `make spike.sockets` run against a working Claude Code session.

**Result: pass.** A TCP connection opened just before a poll is in that poll, and one read of
a process's sockets takes far less than the 250 ms interval.

| Measure | Value |
|---|---:|
| Polls | 121 in 30 s, every 250 ms |
| Poll time, mean / max | 3.3 ms / 6.2 ms |
| CPU for polling | about 1.3% of one core (0.08% of all cores) |
| Processes in agent trees | up to 29 |
| Connections with a remote end | 10 |
| Seen in only one poll | 2 |

Two of ten connections were seen in a single poll, so a connection shorter than one interval can
be missed entirely. The roadmap already expects this for the MVP (passive DNS fills gaps, and a
Network Extension replaces polling in Phase 2). G8 measures how well nettop's byte counts cover
the same short flows.

## G8: nettop byte counts

Run with `make spike.nettop SPIKE_ARGS="-repeat 5"`: 256 KiB sent over local TCP connections of
each length, five of each, while nettop sampled every second. "Bytes captured" is the average
share of the 256 KiB nettop reported, counting a flow it never saw as 0%.

**Result: nettop is not reliable for flows under 1 second.** It saw about half of them and
captured under half of their bytes. Even flows lasting a second were undercounted by about 40%.

| Flow length | Seen by nettop | Counted exactly | Bytes captured |
|---:|---:|---:|---:|
| 0.1 s | 2 of 5 | 1 | 22% |
| 0.5 s | 3 of 5 | 1 | 45% |
| 1 s | 5 of 5 | 0 | 58% |
| 5 s | 5 of 5 | 3 | 95% |

Why: nettop reports a flow's bytes as of its last sample, and a flow that closes drops out of the
next sample with no final total. Everything sent after the last sample before close is lost, and
a flow that opens and closes between two samples is not reported at all. `make test` pins the
case nettop does get right: a flow still open across a sample is counted exactly.

Findings for Phase 1:
- **nettop's counts are a lower bound, not a measurement.** Rule R02 ("more than 1 KB sent to a
  new host") can still fire on a partial count, but a short upload can be missed entirely. Exact
  per-flow bytes need the Network Extension content filter (Phase 2), as the roadmap plans.
- **The sample interval is whole seconds.** `-s 0.2` is rejected, so 1 s is the finest resolution.
- **nettop buffers its output when it is not writing to a terminal, and loses all of it if
  interrupted.** A continuous collector has to run nettop on a pseudo-terminal. `script` cannot
  provide one without a real terminal, so this means a pseudo-terminal opened from Go. That is not
  tested yet.
