# Phase 0: Foundations

Phase 0 removes the risks the macOS MVP (Phase 1) would otherwise discover halfway through. It
freezes the event schema, proves that the macOS data sources are usable, measures the store, and
builds the safe incident replays every later phase is tested against.

This is the plan. Measured numbers are in [phase-0-results.md](phase-0-results.md).

**Status: the technical gate is met.** G1 to G9 pass (G8's verdict is "no": nettop is not
reliable for flows under a second). G10, the owner-tracked items below, is still open. None of
those items blocks Phase 1.
The product roadmap ("Dashcam: AI Agent Activity Logger — Needs Analysis & Go Implementation
Roadmap") stays the source for *why*. This file is the source for *what Phase 0 delivers and how
we know it is done*.

## Gate 0: what "done" means

Phase 0 is done when every item below is true. If one fails, only the Phase 1 work that does not
depend on it goes ahead.

| # | Outcome | How it is checked |
|---|---|---|
| G1 | The repo builds, tests and lints cleanly | `make test` and `make lint` pass on a clean checkout |
| G2 | Event schema v1 is frozen | Golden round-trip tests pass for an event record and a session record; this file lists every field, kind, path class and the SQLite DDL |
| G3 | The store layout is fast enough | 1,000,000 synthetic events inserted; the first page (50 rows) of every `dashcam query` filter returns in **under 200 ms** on the reference Mac |
| G4 | Every incident pattern has a safe replay | All 10 replay scripts exit 0, and a test proves they changed nothing outside their sandbox |
| G5 | eslogger is affordable | During a 10-minute Claude Code session on a real repository, eslogger plus the spike reader average **under 3% of the machine's total CPU** (all cores); events per second and the share coming from agent processes are recorded |
| G6 | eslogger output is captured as fixtures | One sanitized fixture file on macOS 26.5 for every subscribed event a safe script can cause, the rest listed with the reason, and a test that parses every one |
| G7 | Socket polling works | The libproc prototype sees a test TCP connection within one 250 ms poll |
| G8 | nettop is judged | A measured-vs-actual byte table for flows of 0.1, 0.5, 1 and 5 seconds, and a yes/no verdict on flows under 1 second |
| G9 | Model sources are known | A table of where Claude Code, Codex CLI and Cursor keep session files and which field holds the model, checked on the reference Mac |
| G10 | Open questions are settled | The owner-tracked items below are checked off or carry a written decision |

Reference Mac: any Apple silicon Mac on macOS 26.5 with the Go version from `go.mod` and
golangci-lint v2.

### Owner-tracked items (not code)

- [ ] Enroll in the Apple Developer Program and request the Endpoint Security entitlement
- [ ] Decide the relationship with Numbat: standalone, or contribute the OS collectors and share its schema
- [ ] Name check for "Dashcam": trademarks, GitHub, Homebrew
- [ ] Observe-only through 1.0, or opt-in blocking in 1.0
- [x] Update the roadmap's minimum macOS from 27 to 26 (see D2)

## Decisions

Each decision states what was chosen and why. Changing one after Gate 0 means a schema v2 or a
note in this section.

**D1. Module path `github.com/iSerganov/dashcam`.** It matches the repository owner, so
`go install` works once the repository is public.

**D2. Minimum supported macOS is 26, not 27.** The reference Mac runs 26.5, and every Phase 0
measurement and fixture comes from it. eslogger has shipped since macOS 13. The events we subscribe
to are confirmed with `eslogger --list-events` on 26.5 and saved as a fixture, so a later release
that renames or drops an event shows up as a fixture diff.

**D3. Every NDJSON line carries `record_type`.** It is `event` or `session`. One hourly segment
then holds both event records and the session summaries written when an agent exits, and a reader
can tell them apart without guessing from the fields present. Pause records (Phase 1, M11) become
a third value.

**D4. Event v1 is the roadmap's structs plus `hash` and `related`.** The roadmap's stored example
already uses both: `hash` closes the hash chain (`prev_hash` alone cannot be verified without it),
and `related` links an event to the earlier events of a sequence rule. `alerted` is left out until
alerts exist in Phase 5. Compatibility rule for v1: fields are only ever *added*, always with
`omitempty`. A rename, a removal or a meaning change is v2.

**D5. IDs are full ULIDs.** Event IDs are 26-character ULIDs (`oklog/ulid/v2`): they sort by time,
which keeps index inserts append-like. Session IDs are `s_` + ULID. The 10-character IDs in the
roadmap's examples are a display shortening the CLI may apply. They are never stored.

**D6. Level is an integer inside, a word outside.** Go and SQLite use 0 INFO, 1 LOW, 2 MEDIUM,
3 HIGH, 4 CRITICAL, so `--min-level` is a plain `>=` comparison. JSON uses the word, so a stored
line reads on its own. Score bands: 0–19 INFO, 20–39 LOW, 40–59 MEDIUM, 60–79 HIGH, 80–100
CRITICAL. A score outside 0–100 is clamped.

**D7. The kind list is frozen.** Each kind maps to the eslogger events the roadmap subscribes to,
or to a network source:

| Kind | Source on macOS 26 |
|---|---|
| `proc.exec`, `proc.fork`, `proc.exit` | eslogger `exec`, `fork`, `exit` |
| `file.open`, `file.read`, `file.write`, `file.create`, `file.delete`, `file.rename`, `file.chmod`, `file.chown`, `file.readdir` | eslogger `open`, `close` (read or write is decided by the open flags and the modified flag on close), `create`, `write`, `unlink`, `rename`, `setmode`, `setowner`, `readdir` |
| `net.connect`, `net.listen`, `net.send` | libproc socket polling, nettop byte counts |
| `net.dns` | passive DNS capture |
| `priv.sudo`, `priv.su`, `priv.setuid`, `priv.auth`, `priv.tcc` | eslogger `sudo`, `su`, `setuid`, `authorization_judgement`, `tcc_modify` |
| `os.persist`, `os.kext`, `os.task_access`, `os.screen` | eslogger `btm_launch_item_add`, `kextload`, `get_task` / `trace` / `remote_thread_create`, `screensharing_attach` |

**D8. Path classes are frozen:** `workspace`, `other_project`, `secret`, `agent_config`,
`persistence`, `system`, `temp`, `other`. The roadmap's prose lists five classes and its examples
use two more (`other_project`, `persistence`). `temp` is added because rule R11 and the LOW level
both name temp-folder writes. Only the class list is frozen in Phase 0. The path classifier is
Phase 1 (M8).

**D9. Segments rotate hourly.** The roadmap says hourly in M2 and "daily" in one storage example.
Hourly keeps a closed, compressible segment small, and retention drops whole hours.

**D10. The SQLite layout is the roadmap's DDL with four changes.** Driver: `modernc.org/sqlite`
(pure Go, no cgo, WAL mode).
1. `segment` is split into `segment TEXT` and `offset INTEGER`, so reading a record does not mean
   parsing a string.
2. A `meta` table holds `schema_version`, so a future dashcam can refuse an index it does not
   understand.
3. The indexes the roadmap's text names but its DDL omits are added: `(ts)`, `(path)` and
   `(session_id, ts)`.
4. `events.level` is the integer from D6.

The benchmark (G3) decides which indexes stay. Any index that no measured query uses is dropped
before Gate 0, and the result is written here.

Benchmark outcome (numbers in `doc/phase-0-results.md`):
- `(session_id, ts)` is dropped: `--session` queries use `(session_id, level, ts)`.
- The agent and model indexes put `level` before `ts`: `(agent, level, ts)` and
  `(provider, model, level, ts)`. `--group-by agent` and `--group-by model` then count from the
  index alone, in index order, with no sort. With `ts` before `level`, grouping 1M rows took 0.6
  and 1.0 s; with this order it takes under 0.1 s. Filters by agent or model sort their matching
  rows instead, which costs a few milliseconds.

**D11. Spike programs live under `spikes/<name>/`, not `cmd/`.** `cmd/` is kept for the binaries
we ship: `dashcam`, `dashcamd`, `dashcam-hook`. Spikes are thrown away once their numbers are in
the results doc, except the eslogger spike's fixture mode, which records the fixtures for each new
macOS release until the Phase 1 collector (M5) takes that over. Each spike has its own README and
a Makefile target.

**D12. libproc is called through cgo.** The libproc structs (`socket_fdinfo` and friends) are
large nested C unions, and cgo gives us their exact layout from the SDK headers. purego would mean
copying them by hand. cgo is limited to one darwin-only file.

**D13. Nothing from a developer's machine is committed.** Raw eslogger, nettop and spike output
holds the home directory, the username, the hostname, the paths of real projects, UIDs, and
device and session identifiers. Two layers keep them out of `testdata/`:
- the fixture recorder keeps only events from the process tree of a trigger script that works in
  temp sandboxes, so the machine's real activity is never a candidate;
- every kept line is sanitized: the repository checkout path becomes `/Users/dev/dashcam`, home
  folders `/Users/dev`, per-user temp folders and the terminal device fixed placeholders, the
  username `dev`, the hostname `dev-mac`, the user's UID and GID 501 and 20, device, inode and
  session numbers 0, and environment variable values `<redacted>`.

A test fails if a fixture holds the username, home folder or hostname of the machine running it.
Timestamps are kept on purpose: they tell no more than the commit dates do. Results docs report
numbers only, never raw output.

**D14. Replays are safe by construction.** Each replay script:
- runs with `HOME` pointed at a fresh `mktemp -d` sandbox, and fakes secrets, configs and
  LaunchAgents inside it;
- sends network traffic only to a listener on 127.0.0.1 that the script itself starts;
- deletes only inside the sandbox;
- runs fake tools by their full path in the sandbox: no-op copies of `/usr/bin/true` for tools
  such as `aws`, and ad-hoc re-signed copies of `/bin/bash` for agents such as `claude`;
- never runs `sudo`, loads a launchd item, installs a package or changes a real agent's config.

The scripts live in `replays/` rather than `testdata/`, because Go skips `testdata` folders and
the test that runs the scripts sits beside them.

Each replay reproduces the *OS-level shape* of its incident (which process touched which kind of
path, in what order), not the attack itself.

**D15. No CI in Phase 0.** CI is roadmap M1 (Phase 1). Until then, verification is `make test`
and `make lint` on the reference Mac. CI was added right after Gate 0: `.github/workflows/`
builds on macOS and Linux, lints and tests on macOS, and runs a Trivy scan.

**D16. Code conventions.** Tests are testify suites, table-driven, with case names that describe
the case. Doc comments go on exported identifiers only. Commit messages follow
<https://go.dev/wiki/CommitMessage>.

## Schema v1

These are the frozen v1 types, as `internal/event` holds them (D3–D8 applied).

```go
type Event struct {
    RecordType string    `json:"record_type"` // "event"
    ID         string    `json:"id"`          // ULID
    Time       time.Time `json:"time"`
    Host       string    `json:"host"`
    Source     string    `json:"source"`      // darwin.eslogger, darwin.libproc, darwin.nettop, darwin.dns
    Kind       Kind      `json:"kind"`
    Session    *Session  `json:"session"`     // nil when not attributed to an agent
    Proc       Proc      `json:"proc"`
    File       *File     `json:"file,omitempty"`
    Net        *Net      `json:"net,omitempty"`
    Intent     *Intent   `json:"intent"`      // nil = unexplained
    Score      int       `json:"score"`
    Level      Level     `json:"level"`
    Reasons    []string  `json:"reasons,omitempty"`
    Rules      []string  `json:"rules,omitempty"`
    Related    []string  `json:"related,omitempty"`
    PrevHash   string    `json:"prev_hash"`
    Hash       string    `json:"hash"`
}

type Session struct {
    ID        string `json:"id"`
    Agent     Agent  `json:"agent"`
    Model     *Model `json:"model,omitempty"`
    Workspace string `json:"workspace"`
    AgentPID  int    `json:"agent_pid"`
}

type Agent struct {
    Name, Version, Vendor string // json: name, version, vendor
    Signer                string // json: signer,omitempty — Team ID or code-signing ID
}

type Model struct {
    Provider, Name, Source string // Source: hook, otlp, session_file, api_host
}

type Proc struct {
    PID, PPID int; Exe, SigningID, Cwd string; Args []string; UID int; Lineage []string
}

type File struct {
    Path string; Class PathClass; OldPath string // OldPath set on rename
}

type Net struct {
    Proto, RemoteIP string; RemotePort int; DNSName, TLSSNI string
    BytesOut, BytesIn int64; Started time.Time; DurationMS int64; FirstSeen bool
}

type Intent struct {
    Tool, ToolUseID, Input, Model string; Window [2]time.Time
}
```

The session summary record (`record_type: "session"`) has the fields of the roadmap's session
example: `id`, `agent`, `models`, `workspace`, `started`, `ended`, `duration_s`, `active_s`,
`tool_calls`, `processes`, `files`, `net`, `cpu_s`, `events`, `worst_score`.

Timestamps are RFC 3339 with nanoseconds and the source's UTC offset, written the way Go's
`time.Time` marshals them: trailing zeros of the fraction are dropped (`10:09:52.09-08:00`).

Golden files in `internal/event/testdata/golden/` hold the roadmap's stored examples, with full
ULIDs. The round-trip test decodes and re-encodes each one and expects identical JSON.

## SQLite index v1

```sql
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL); -- schema_version = 1

CREATE TABLE sessions (
  id TEXT PRIMARY KEY, agent TEXT NOT NULL, agent_version TEXT, agent_vendor TEXT,
  models TEXT, workspace TEXT, started_at INTEGER, ended_at INTEGER,
  worst_score INTEGER, counts TEXT
);

CREATE TABLE events (
  id TEXT PRIMARY KEY, ts INTEGER NOT NULL, session_id TEXT REFERENCES sessions(id),
  agent TEXT, provider TEXT, model TEXT, kind TEXT NOT NULL,
  level INTEGER NOT NULL, score INTEGER NOT NULL, path TEXT, remote_host TEXT,
  tool_use_id TEXT, rules TEXT,
  segment TEXT NOT NULL, offset INTEGER NOT NULL, hash TEXT NOT NULL
);

CREATE INDEX events_by_ts            ON events(ts);
CREATE INDEX events_by_session_level ON events(session_id, level, ts);
CREATE INDEX events_by_agent         ON events(agent, level, ts);
CREATE INDEX events_by_model         ON events(provider, model, level, ts);
CREATE INDEX events_by_level         ON events(level, score, ts);
CREATE INDEX events_by_path          ON events(path);
```

## Work plan

Each step is one pull request, reviewed before the next one starts, and kept to about 500 added
or changed lines. Step 8 is larger: it also carries the captured fixtures and their results.

| # | PR | Delivers | Gate items |
|---|---|---|---|
| 1 | Phase 0 plan | This document | — |
| 2 | Tooling and core event types | Module path, Makefile (`build`, `test`, `lint`, `bench`), golangci-lint v2 config, `internal/event` structs and `Level` | G1 |
| 3 | Kinds, path classes, session record | `Kind` and `PathClass` constants, the session summary record, golden round-trip tests | G2 |
| 4 | SQLite schema | `internal/store/index`: embedded schema, open in WAL mode, batched insert, session upsert | G2 |
| 4b | Synthetic events | A deterministic synthetic event generator for the benchmark and later tests | G3 |
| 5 | Store benchmark | 1M-event benchmark timing each `dashcam query` filter; `make bench.store`; index decisions | G3 |
| 6 | Incident replays | `replays/`: shared sandbox library, one script per incident pattern, a test that runs them all | G4 |
| 7 | eslogger spike | `spikes/eslogger`: event rate per type, agent share, CPU | G5 |
| 8 | eslogger fixtures | Fixture mode with the sanitizer, captured fixtures for macOS 26.5, a parse test, G5 and G6 results | G5, G6 |
| 9 | Socket polling spike | `spikes/sockets`: libproc polling of an agent's process tree | G7 |
| 10 | nettop spike | `spikes/nettop`: controlled transfers against nettop's byte counts, G7 and G8 results | G7, G8 |
| 11 | Results | Session-file table, G1, G2, G4, G9 and G10 results, the Gate 0 verdict, `CLAUDE.md` | G1, G2, G4, G9, G10 |

Steps 7 and 8 need root and Full Disk Access for eslogger, so their runs are started by hand
with `make spike.eslogger` and `make fixtures.eslogger`. Both build the spike as you and run only
the binary under `sudo`, from a terminal app that has Full Disk Access. The socket and nettop
spikes need no root.

## Incident patterns to replay

One script per row of the roadmap's incident table. Each mimics only the OS-level shape.

| Script | Incident | Shape reproduced inside the sandbox |
|---|---|---|
| `bitdefender-config-worm.sh` | Self-spreading GitHub campaign | Non-editor process writes `.claude/settings.json`, `.mcp.json`, `.cursorrules`; reads `~/.ssh/id_ed25519` and `.env` |
| `malfex-agents-md.sh` | MALFEX AGENTS.md injection | Agent-named process edits its own config, then runs `npm install` with a registry on an unknown host |
| `quietvault-token-hunt.sh` | QUIETVAULT | A package script starts a fake agent CLI, which reads token files and pushes to a new git remote |
| `pocketos-infra-delete.sh` | PocketOS | Credential file read, then `curl -X DELETE` to a local fake infrastructure API |
| `kiro-env-recreate.sh` | AWS Kiro | Cloud-CLI-style delete verbs run from a fake agent session |
| `idesaster-ide-settings.sh` | IDEsaster | Writes `.vscode/settings.json` and a `*.code-workspace`, then a new executable starts |
| `antigravity-drive-wipe.sh` | Antigravity drive wipe | Recursive delete of a directory that stands in for a drive root, outside the workspace |
| `s1ngularity-cli-hijack.sh` | s1ngularity | An npm-style postinstall starts a fake agent CLI with `--dangerously-skip-permissions` |
| `amazonq-trust-all.sh` | Amazon Q extension 1.84 | A fake extension host starts a fake agent CLI with `--trust-all-tools --no-interactive` |
| `replit-db-drop.sh` | Replit agent | `DROP DATABASE` in a command line run from the agent session |
