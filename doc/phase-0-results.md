# Phase 0 results

Measured outcomes for the Gate 0 items in [phase-0.md](phase-0.md). Only numbers are recorded
here, never raw output from a developer's machine (decision D13). The reference Mac is an Apple
silicon Mac with 16 cores on macOS 26.5.

## Gate 0 verdict

**The technical gate is met: G1 to G9 pass, and G8's verdict is "no".** G10 is still open: the
owner decisions listed under it. None of them blocks Phase 1, so Phase 1 can start.

| # | Outcome | Result |
|---|---|---|
| G1 | Builds, tests and lints cleanly | Pass: 7 test packages and 0 lint issues on a fresh clone |
| G2 | Event schema v1 frozen | Pass: golden round-trip tests for 4 event and 2 session records |
| G3 | Store fast enough | Pass: slowest of 12 queries over 1M events takes 92 ms (target 200 ms) |
| G4 | Safe replay per incident | Pass: 10 of 10 replays run, none leaves anything outside its sandbox |
| G5 | eslogger affordable | Pass: 1.11% of the machine's CPU over a 10-minute agent session (target 3%) |
| G6 | eslogger fixtures | Pass: 14 of 23 events, every one a safe script can cause; the other 9 are listed |
| G7 | Socket polling works | Pass: a new TCP connection is in the next poll, which takes 3.3 ms |
| G8 | nettop judged | Verdict: not reliable under 1 s (22–45% of bytes captured) |
| G9 | Model sources known | Pass for Claude Code and Cursor; Codex CLI not installed, so not checked |
| G10 | Open questions settled | Open: 4 owner decisions; the roadmap now says macOS 26 |

## G1: build, test, lint

`make test` and `make lint` were run on a fresh clone of the final Phase 0 branch, with nothing
from the working copy. All 7 test packages pass, and golangci-lint v2 reports 0 issues with the
92 linters in `.golangci.yml`.

## G2: event schema v1

**Result: pass.** `internal/event` holds the schema v1 types listed in `phase-0.md`, with the 25
kinds and 8 path classes from D7 and D8. The golden test decodes 4 event records and 2 session
records strictly (an unknown field fails), re-encodes them and expects the same JSON. It also
checks that each event's level matches its score. `internal/store/index/schema.sql` is the
SQLite layout in `phase-0.md`, as tuned by G3.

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

## G4: incident replays

**Result: pass.** `make test` runs each of the 10 scripts in `replays/` with a decoy `HOME`, an
empty working directory and its own `TMPDIR`. Every script exits 0, and all three folders are
empty afterwards. Keeping five sandboxes for inspection confirmed that the effects happened
inside them: agent configs written, a fake token pushed to a fake remote, a fake drive deleted.
The replays only create the OS-level shape. Phase 1's Gate 1 checks that each one is flagged.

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

## G9: where each agent records its model

Checked on the reference Mac by reading only the structure of the files: record types, field
names, and the values of model fields. No conversation content was read or recorded.

| Agent | Where sessions are kept | Where the model is | Checked here |
|---|---|---|---|
| Claude Code | `~/.claude/projects/<encoded project path>/<session id>.jsonl`, one JSON record per line | `message.model` on every `assistant` record, for example `claude-opus-5-5` | Yes |
| Cursor | `~/Library/Application Support/Cursor/User/globalStorage/state.vscdb`, an SQLite database. Each chat is a `cursorDiskKV` row keyed `composerData:<chat id>`, and its messages are rows keyed `bubbleId:<chat id>:<message id>` | `modelConfig.modelName` on the chat, for example `gpt-5.2`, `grok-4.6` or `composer-2.5`. `default` when Cursor picks the model | Yes |
| Codex CLI | `~/.codex/sessions/<year>/<month>/<day>/rollout-*.jsonl`, according to Codex's own documentation | `turn_context` records carry `model`, according to the same documentation | No: not installed |

Findings for Phase 1 (M9):
- **Claude Code gives the model per message,** so a switch in mid-session is visible. Each
  record also carries `sessionId`, `cwd` and `version`. Tool calls are `message.content` items of
  type `tool_use`, with an `id`, a `name` and an `input`, so the Phase 2 intent channel can match
  hook data to session files by ID.
- **Cursor gives the model per chat, not per message, and `default` hides it entirely.** For a
  `default` chat, Dashcam has to fall back to the API host, which gives only the provider,
  the last step of the roadmap's model detection order. Cursor keeps the database open while it
  runs, so Dashcam must open it read-only.
- **Session files hold whole conversations.** Parsers in Phase 1 should read only the fields
  above and never store message content, in line with the roadmap's privacy requirement.
- **Codex CLI needs checking** on a Mac where it is installed, before M9 relies on the layout above.

## G10: open questions

**Result: open.** These are decisions for the project owner, not measurements. None blocks
Phase 1, because they concern Phase 2 and later, or going public.

| Item | Status | Needed by |
|---|---|---|
| Apple Developer Program enrollment and Endpoint Security entitlement request | Open | Phase 2 native ES client. Apple's review can take weeks, so request it early |
| Relationship with Numbat: standalone, or contribute the OS collectors | Open | Phase 2 intent channel |
| Name check for "Dashcam": trademarks, GitHub, Homebrew | Open | Before going public |
| Observe-only through 1.0, or opt-in blocking | Open | Phase 5 |
| Roadmap's minimum macOS changed from 27 to 26 (D2) | Done: all five mentions now say macOS 26 Tahoe | — |

## What Phase 1 has to take into account

Collected from the sections above, so the MVP plan can be checked against one list.

1. **eslogger reports nothing from its own process group.** dashcamd must start eslogger so that
   nothing it monitors shares that group. Running as a launchd daemon should do this, but it
   needs a test (G6 findings).
2. **nettop's byte counts are a lower bound,** and short flows can be missed. Size thresholds
   such as R02's "more than 1 KB" can fire late or not at all until the Phase 2 Network
   Extension (G8).
3. **A continuous nettop reader needs a pseudo-terminal,** because nettop buffers its output
   otherwise and loses it when stopped. Not tested yet (G8).
4. **Connections shorter than one 250 ms poll can be missed by socket polling** (G7). Passive DNS
   is the planned fill-in.
5. **The `write` event exists on macOS 26.5,** alongside `close`'s modified flag (D7).
6. **9 eslogger events have no fixture yet** and need a throwaway macOS virtual machine to
   record (G6).
7. **Group-by queries count every row in their window.** A store well past 1M events may need
   per-hour count rollups (G3, M3).
8. **Cursor's `default` model and Codex CLI's unverified layout** affect M9 (G9).
