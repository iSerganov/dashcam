# Dashcam

**A flight recorder for AI coding agents.** Dashcam records what agents actually do on your Mac
(the processes they start, the files they touch, the hosts they talk to, the privileges they ask
for), scores each event by how risky it looks, and lets you ask what happened from the terminal.

[![CI](https://github.com/iSerganov/dashcam/actions/workflows/ci.yml/badge.svg?branch=master)](https://github.com/iSerganov/dashcam/actions/workflows/ci.yml)
[![Security](https://github.com/iSerganov/dashcam/actions/workflows/security.yml/badge.svg?branch=master)](https://github.com/iSerganov/dashcam/actions/workflows/security.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/iSerganov/dashcam)](https://goreportcard.com/report/github.com/iSerganov/dashcam)
[![Go version](https://img.shields.io/github/go-mod/go-version/iSerganov/dashcam)](go.mod)
[![Platform](https://img.shields.io/badge/platform-macOS%2026%2B-lightgrey?logo=apple)](#requirements)
[![Status](https://img.shields.io/badge/status-early%20development-orange)](#project-status)
[![License](https://img.shields.io/github/license/iSerganov/dashcam)](LICENSE)

```console
$ dashcam query --session latest --sort level --limit 3
TIME      ID        LEVEL     SCORE  KIND       WHAT                                      TOOL CALL
02:05:03  K0DT7M1E  CRITICAL     95  net.send   1.3 KiB → webhook-relay.dev · first seen  ✓ Bash
02:05:00  CS6K0DT7  HIGH         78  file.read  ~/.aws/credentials                        ✗ none
02:03:00  5JZCS6K0  HIGH         65  file.read  ~/work/payments-api/.env                  ✓ Read
```

## Contents

- [Dashcam](#dashcam)
  - [Contents](#contents)
  - [Why Dashcam](#why-dashcam)
  - [Project status](#project-status)
  - [Features](#features)
  - [Requirements](#requirements)
  - [Installation](#installation)
    - [With Homebrew](#with-homebrew)
    - [With the installer package](#with-the-installer-package)
    - [From source](#from-source)
    - [After the install](#after-the-install)
  - [Usage](#usage)
    - [Run the recorder](#run-the-recorder)
    - [List sessions](#list-sessions)
    - [Query events](#query-events)
    - [Count events](#count-events)
    - [Explain an event](#explain-an-event)
    - [Check the store](#check-the-store)
    - [Pause recording](#pause-recording)
    - [Menu bar app](#menu-bar-app)
    - [Output for scripts](#output-for-scripts)
  - [Severity levels](#severity-levels)
  - [Where your data lives](#where-your-data-lives)
  - [How it works](#how-it-works)
  - [Development](#development)
    - [Continuous integration](#continuous-integration)
    - [Make a release](#make-a-release)
  - [Contributing](#contributing)
  - [License](#license)

## Why Dashcam

Coding agents run shell commands, install packages and send data across the network on your
behalf. Hook-based monitors see what an agent *says* it will do, through the hooks it chooses to
call. They miss what a child process does, a package's install script, or anything that never
goes through a hook.

Dashcam watches from the operating system's side instead. It records what agent processes and
their children actually did. It links each event to the tool call that explains it, when there is
one. Each event gets a score, so the few that matter stand out from thousands of routine ones.
Everything stays on your Mac.

## Project status

> [!WARNING]
> Dashcam is in early development, and its first release, v0.1.0, is not published yet: until then,
> [build it from source](#from-source). The daemon, `dashcamd`, records the process, file, privilege,
> OS and network events of agent process trees, scores each event and keeps a summary of each agent
> session. Its scores are placeholders until they are tuned on real sessions.

| Part | State |
|---|---|
| Event store: hash-chained log, SQLite index, retention | Done |
| `dashcam` CLI: `sessions`, `query`, `explain`, `status`, `verify`, `pause`, `resume` | Done |
| `dashcamd` recording through `eslogger` | Done; 9 rare events still to check against real recordings |
| Agent process trees, by command name | Done |
| Agent detection by signature, sessions, lineage, models | Done in `dashcamd` |
| Network recording: connections, bytes, DNS | Done in `dashcamd` |
| Scoring rules | Done in `dashcamd`: nine rules in Go; rule files and tuning later |
| Menu bar app: state, pause and resume, recent sessions | Done |
| Homebrew and `.pkg` installers | Done; they need the first release |
| Linux and Windows | Later |

## Features

- **Records what happened, not what was claimed:** processes, file reads and writes, network
  sends, privilege requests and OS-level actions such as screen capture.
- **Sessions:** every event belongs to an agent session, with the agent, its version, the model
  and the workspace.
- **Severity scores:** each event gets a score from 0 to 100, a level, the rules that fired and
  the reasons, in plain words.
- **Fast queries:** filter by session, agent, provider, model, level, time, event kind, path or
  host.
  The first page comes back in well under a second, even with a million events stored.
- **Tamper-evident:** every record is linked into a hash chain. `dashcam verify` shows whether
  any record was edited, deleted or reordered.
- **Script-friendly:** every command prints a table for people, or JSON and NDJSON for `jq` and
  SIEMs.
- **Local and bounded:** by default, INFO and LOW events are kept 24 hours, MEDIUM 7 days, and
  HIGH, CRITICAL and the sessions 14 days, all in at most 2.5 GiB. Nothing is sent
  anywhere.

## Requirements

- macOS 26 or later, on Apple silicon or Intel.
- To build from source: the Go version in [`go.mod`](go.mod), and Xcode for the menu bar app.

## Installation

Each way ends in `dashcam install`. It copies the programs to `/Library/Dashcam`, where only root can
change them, and `Dashcam.app` to `/Applications`, and starts `dashcamd` now and at every boot. Then
it shows how to allow `dashcamd` Full Disk Access, which only you can do: without it, nothing is
recorded.

### With Homebrew

```sh
brew install iserganov/tap/dashcam
sudo dashcam install
```

Homebrew builds Dashcam on your Mac. It never runs anything as root, so the second command is yours to
run, after each `brew upgrade` too: until then the earlier version keeps recording.

### With the installer package

```sh
V=0.1.0
curl -fL --remote-name-all "https://github.com/iSerganov/dashcam/releases/download/v$V/{dashcam-$V.pkg,checksums.txt}"
shasum -a 256 -c --ignore-missing checksums.txt && sudo installer -pkg "dashcam-$V.pkg" -target /
```

The package is not signed with an Apple certificate, so macOS blocks it when you open it in Finder. The
installer does not show the output of `dashcam install`: run `dashcam doctor` in a new terminal window
to see what is left to do.

`shasum` finds a damaged download. To check as well that this repository's release workflow built it,
download `checksums.txt.sigstore.json` from the same release and use
[cosign](https://github.com/sigstore/cosign):

```sh
cosign verify-blob --bundle checksums.txt.sigstore.json \
  --certificate-identity "https://github.com/iSerganov/dashcam/.github/workflows/release.yml@refs/tags/v$V" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums.txt
```

### From source

```sh
git clone https://github.com/iSerganov/dashcam.git
cd dashcam
make bin            # builds bin/dashcam and bin/dashcamd
make app            # optional: the menu bar app, needs Xcode
sudo ./bin/dashcam install
```

Or install only the CLI with Go:

```sh
go install github.com/iSerganov/dashcam/cmd/dashcam@latest
```

### After the install

Open a new terminal window, and `dashcam` is on your `PATH`.

- **Upgrade:** install the new version the same way. If the new `dashcamd` does not start, the earlier
  one is put back; if even that fails, `install` says where it kept the earlier files. An upgrade can
  rebuild the index first, which takes minutes for a large store. macOS knows `dashcamd` by the hash of
  its build, so a new build can lose Full Disk Access; `install` then shows how to allow it again.
- **`dashcamd`'s own [flags](#run-the-recorder)** go after `--`, as in
  `sudo dashcam install -- --retention-size 5GiB`. Later installs keep them; `--` alone clears them.
  `--data-dir` and `--socket` are refused: the service always uses the default ones. So are
  `--eslogger` and `--nettop`: root would run the program they name at every boot, and another user
  may be able to replace it.
- **Who can read the log:** members of the `admin` group, without `sudo`. That includes the agents such
  a user runs. They can change nothing.
- **Is it working?** `install` ends with the report of `dashcam doctor`, which you can run at any time,
  without `sudo`.
- **Its own messages** are in `/Library/Logs/Dashcam/dashcamd.log`, which starts over at 5 MiB.
- **Remove:** `sudo dashcam uninstall` removes all of it but the recorded events. With Homebrew, run it
  before `brew uninstall dashcam`.

**The first install trusts your user's files.** `sudo dashcam install` from Homebrew or a checkout, and
`sudo installer` with a downloaded package, run as root what your user, and so any agent, can change.
Install right after you build or download, with no agent running.

## Usage

`dashcam` reads the store that `dashcamd` writes.

| Command | What it shows |
|---|---|
| `dashcam sessions` | Agent sessions, with agent, model, workspace, start, event count, network totals and worst level |
| `dashcam query` | The events that match the filters, or their counts with `--group-by` |
| `dashcam explain <id>` | Why an event got its score |
| `dashcam status` | Whether `dashcamd` is recording, what the store holds, and whether the size cap shortened the history |
| `dashcam verify` | Whether any stored record was edited, deleted or reordered |
| `dashcam pause`, `dashcam resume` | [Pauses recording](#pause-recording) and starts it again |
| `dashcam install`, `dashcam uninstall` | [Installs `dashcamd` as a service](#installation), or removes it |
| `dashcam doctor` | Whether the service, Full Disk Access, the control socket and the store are as they should be, and how to fix what is not. Exits with status 1 when a check fails |

Every command takes `--data-dir PATH` for a store somewhere other than
`/Library/Application Support/Dashcam`, and `--help`. `install` and
`uninstall` work only on the default folder. All but `verify`, `pause`, `resume`, `install` and
`uninstall` take `--output table`, `json` or `ndjson`.

If there is no store yet, `dashcam` says `no store yet: is dashcamd running?` and exits with
status 1.

### Run the recorder

`dashcamd` runs Apple's `eslogger`, which needs root and Full Disk Access for the app that
starts it. It stores only the events of agent process trees: an agent and every process it
starts. Each event carries its session and its lineage, the process and its ancestors up to the
agent. `dashcamd` also writes one session record when a session starts, a fresh one at most once a
minute while the session changes, and a last one when the agent exits or `dashcamd` stops.

To keep the log from filling with noise, `dashcamd` does not store the open of a folder as a read,
and merges the reads of one file by one process that come within a second of each other into the
first one, with a `count`, which `query` shows as `×3` after the path. For every process and
minute in which it left something out, it writes a `summary` record that says how many reads there
were, how many were merged and how many folders were opened. An event that reaches `dashcamd`
more than two seconds late can add a second record for the same minute. The records are in the
hash chain, and `dashcam verify` checks them, but no query shows them yet.

Builds make most of the events, so some INFO events are only counted in that record too:
- folder listings
- every event in Go's and golangci-lint's caches, and in the temporary folders of `go build` and
  `go link`
- reads of system libraries, and of the files of Go, Xcode and its command line tools

A process also stores at most 200 INFO reads, opens, forks and exits a minute, and at most 200 INFO
changes to temporary files (creates, writes, deletes, renames, mode and owner changes). The record
counts the rest as `capped`. Temporary files are those in `/tmp`, `/var/tmp`, `/var/folders`,
`~/Library/Caches`, `~/.cache`, `~/.npm` and `~/go/pkg/mod`, unless they are in the workspace. A file
moved between a temporary folder and any other is always stored.

An event scored LOW or higher is always stored. So is one about a secret, an agent's config or a
persistence item, whatever its folder.

A folder open leaves no event, only a count, so a rule cannot tell which folder a process opened.

The writes of one open file are one `file.write`, with the file's size before them, when known,
and its stat after. When the file is closed, `dashcamd` stores its SHA-256 and whether it carries
the quarantine flag, and nothing of its content. It hashes only a regular file of at most 64 MiB on
a local volume, reached without a symlink, that is still the file and content the close reported,
and never a file in the `secret` class. When a closed file has no hash for one of these reasons,
or because hashing took over 5 seconds, `hash_skipped` says why. A write that ends without a
close, such as a log still open after a minute, is not hashed. The health file counts the files
hashed and those skipped.

For a file in the session's workspace of at most 1 MiB, `dashcamd` also counts the lines by which
the file, as the write left it, differs from the file in the git repository's `HEAD`. The count
covers every change since `HEAD`, not only this write's, so two edits of one file each show the
lines changed so far; it is taken when the file is hashed, so a commit made in between moves it.
`dashcamd` reads the repository itself, without running `git`, and only a repository on a local
disk that belongs to the owner of its work tree. A file that `HEAD` does not hold counts every
line as added, with `base` set to `untracked`. A binary file, a file in no repository, and a file
in `node_modules` or `.git` have no count, and the health file counts the files left without one,
by reason. When more than 4,000 lines changed, the counts are the lines each version has more
copies of than the other, a lower bound marked `approx`. `query` shows a write as
`retry.go · 1.2 KiB → 1.4 KiB · +12 −3`.

When a tracked process exits, `dashcamd` stores the CPU time, peak memory and disk bytes it used,
read when it exits. When the process is gone by then, the usage comes from the last of the
samples `dashcamd` takes every second, and `sampled_at` says when that sample was read. Each
session record adds up the CPU time of its processes in `cpu_s`. An exec of a file that the same
session wrote, such as a script the agent just made, carries `written_in_session`: the program
itself, a script run by its `#!` line, or a script given to an interpreter, as in
`python3 build.py`.

#### Network

`dashcamd` reads the sockets of agent processes four times a second, and writes:

- `net.listen` when a process starts listening on a port.
- `net.connect` when a connection opens, marked `first seen` the first time the store sees its
  host. A process gets at most 200 a minute; the `summary` record counts the rest.
- `net.send` when a connection closes, and every minute while it stays open, with the bytes sent
  and received so far. A connection that lasted under a second and moved no bytes gets none.

Byte counts come from `nettop`. It samples once a second, so the counts of a connection shorter
than a second can be low, and the event says so. The host of a connection is the name a DNS
answer gave its address, else the address. The event also keeps the server name the TLS
handshake asked for, but never names the host by it, since the client chooses it and can claim
any name. `dashcamd` reads both from the network through `/dev/bpf`, which needs root, and
ignores DNS answers sent to a loopback address, which any local process can forge. Without
root, recording goes on and names hosts only by address, and `status` reports it as `degraded`.
`--no-network` turns network recording off.

#### Models

`dashcamd` names the model behind each session from three sources, best first:

| Source | Agents | What it gives |
|---|---|---|
| Session file | Claude Code (`~/.claude/projects/…/*.jsonl`, subagents' files included) and Codex CLI (`~/.codex/sessions/<yyyy>/<mm>/<dd>/rollout-*.jsonl`) | The model that answered |
| Command line | `--model` of `claude` and `cursor-agent`; `--model` or `-m` of `codex` and `grok` | The model asked for |
| API host | A connection of the agent's own process to `api.anthropic.com`, `api.openai.com`, `api.x.ai` or `generativelanguage.googleapis.com` | The provider only, shown as `[openai]` |

`dashcamd` reads a session file when the agent writes it, at most once a second, from where it
last stopped. It decodes the record type and the model field of each line and nothing else, so
no message is kept. Each event carries the session's model when it happened; events before the
first model is known carry none. The session lists every model it used. A subagent's model is
listed but never put on events, since an event does not say which subagent caused it. A
connection from a child of the agent, such as a script that calls a model API, is a tool call and
does not count.

What is not detected yet:

- Cursor's model without `--model`, and a switch with `/model` inside `cursor-agent`. The Cursor
  IDE is not recorded as an agent.
- Grok CLI's session files, whose layout is not known yet. Its `--model` and API host work.
- The command line of an agent that was already running when `dashcamd` started.
- The API host without root, since host names come from the network capture.
- A Claude Code folder moved with `CLAUDE_CONFIG_DIR` to a name other than `.claude`.

The Codex CLI layout follows its documentation and is not yet checked against a real session.

`dashcamd` runs until it gets SIGINT or SIGTERM, and writes what it has read before it stops.
It builds on Linux too, but exits there: Linux has no collector yet.

`dashcam status` then says whether it is recording. Most events are routine and at level INFO,
which `query` hides by default, so list them with `--min-level INFO`:

```sh
sudo ./bin/dashcam status --data-dir /tmp/dashcam
sudo ./bin/dashcam query --data-dir /tmp/dashcam --min-level INFO
```

The store of a `dashcamd` started by hand is owned by root, so read it with `sudo` too. An installed
`dashcamd` lets the `admin` group read its store.

```sh
sudo ./bin/dashcamd --data-dir /tmp/dashcam
```

| Flag | Default | What it sets |
|---|---|---|
| `--data-dir` | `/Library/Application Support/Dashcam` | Where the store is |
| `--agents` | `claude,codex,gemini,cursor-agent,grok,aider` | Command names of the agents to record |
| `--retention-days` | `14` | Days to keep CRITICAL events and the sessions; no level is kept longer |
| `--retention-info` | `24h` | How long to keep INFO events, in whole hours or days, such as `36h` or `7d` |
| `--retention-low` | `24h` | How long to keep LOW events |
| `--retention-medium` | `7d` | How long to keep MEDIUM events |
| `--retention-high` | `14d` | How long to keep HIGH events |
| `--retention-size` | `2.5GiB` | Most disk space the store may use, in `KiB`, `MiB`, `GiB` or `TiB`, such as `500MiB` |
| `--eslogger` | `/usr/bin/eslogger` | The `eslogger` to run |
| `--nettop` | `/usr/bin/nettop` | The `nettop` to run |
| `--no-network` | off | Record no network events |
| `--check` | off | Check the flags and exit without recording |
| `--socket` | `/var/run/dashcamd.sock` | The control socket, for requests for status, pause and resume. Run as root, dashcamd gives it to the `admin` group, mode `0660`. When it cannot be made, as without root, dashcamd logs why and records without it. `--socket=` turns it off |

### List sessions

```console
$ dashcam sessions
SESSION       AGENT              MODEL            WORKSPACE            START  EVENTS  NET                           WORST
s_01JDX7F2A0  claude-code 2.1.4  claude-opus-4-6  ~/work/payments-api  02:02     318  3 hosts ↑2.6 KiB ↓8.8 KiB     CRITICAL 97
s_01JDX6C3K8  cursor 2.3         gpt-5.1          ~/work/web-app       01:40     842  2 hosts ↑7.8 KiB ↓58.6 KiB    LOW 31
s_01JDX5B7Q1  codex-cli 0.63     gpt-5.1-codex    ~/work/infra         00:15   1,204  6 hosts ↑29.3 KiB ↓878.9 KiB  MEDIUM 44
```

MODEL is the session's first named model, with `+N` when the session lists N more: a subagent's
model, one it switched to, or another provider it connected to. `dashcam sessions --output json`
lists them all. It is `[openai]` when only the provider is known. NET is the hosts a session connected to and the bytes it sent and
received, or `-` when it used no network.

It lists the latest 20 sessions started in the last 24 hours, latest first. Use `--since 7d`,
`--agent claude-code`, or `--limit N` (`0` lists all).

When recording was [paused](#pause-recording) during a session, a line under it says when, as
`not recorded 02:14–02:29`. In JSON it is `not_recorded`, a list of `from` and `to`, without `to`
while the pause lasts.

When `dashcamd` stops, its open sessions end with it: the next `dashcamd` stores their end, and starts
a new session for each agent still running.

### Query events

`dashcam query` lists the events that match its filters, newest first:

```sh
dashcam query --session latest                       # everything in the latest session
dashcam query --min-level HIGH --since 7d --sort level
dashcam query --path '~/.aws/*'                      # who touched your AWS credentials
dashcam query --provider openai --kind 'net.*' --order asc
dashcam query --host '*.webhook-relay.dev'            # who talked to this host
dashcam query --model 'gpt-5*' --unexplained         # events no tool call explains
```

| Option | Meaning | Default |
|---|---|---|
| `--session ID` | One session; `latest` for the one that started last | All |
| `--agent NAME` | One agent, such as `claude-code`, `codex-cli` or `cursor` | All |
| `--provider NAME` | One model provider, such as `anthropic` or `openai` | All |
| `--model GLOB` | Models matching a glob, such as `'claude-*'` | All |
| `--min-level LEVEL` | `INFO`, `LOW`, `MEDIUM`, `HIGH` or `CRITICAL` and above | `LOW` |
| `--since`, `--until` | A duration (`90m`, `2h`, `7d`), an RFC 3339 time or a date (`2026-11-27`) | Last 24 hours; with `--session`, no limit |
| `--kind GLOB` | Event kinds, such as `'file.*'` or `net.send` | All |
| `--path GLOB` | File paths; a leading `~/` is your home folder, and `/tmp`, `/var` and `/etc` mean `/private/tmp`, `/private/var` and `/private/etc`, where macOS stores them (the notice on stderr says when a glob was rewritten) | All |
| `--host GLOB` | Hosts of network events: a DNS name, else an address, case ignored | All |
| `--unexplained` | Only events that no tool call explains | Off |
| `--sort` | `time`, or `level` (then score, then time) | `time` |
| `--order` | `desc` for newest or worst first, `asc` for the reverse | `desc` |
| `--limit N` | Most events to list, up to 10,000 | 50 |
| `--all` | List every matching event | Off |

The table shows AGENT and MODEL columns when the events come from more than one session. WHAT is
a one-line digest of the event. TOOL CALL shows the tool call that explains the event, or
`✗ none`. When more events match than the table shows, `dashcam` says so on stderr.

### Count events

`--group-by agent`, `model` or `session` counts the matching events per level instead of listing
them:

```console
$ dashcam query --since 30d --group-by agent
AGENT        SESSIONS  CRITICAL  HIGH  MEDIUM  LOW  INFO
claude-code         1         1     2       1    2     0
codex-cli           1         0     1       0    1     0
cursor              1         0     0       1    1     0
-                   0         0     0       1    0     0
```

`-` collects events that belong to no session. An event that stands for repeats, with a `count`,
adds all of them to its level. `--group-by` takes the same filters as a listing,
but not `--limit`, `--all`, `--sort` or `--order`.

### Explain an event

`dashcam explain` shows why an event got its score. Pass the full event ID or a unique ending of
6 or more characters, such as the 8 shown in the ID column:

```console
$ dashcam explain K0DT7M1E
CRITICAL 95  net.send  1.3 KiB → webhook-relay.dev · first seen
ID       01M8E7EC4RK3M5N7P9K0DT7M1E
Time     2026-11-27 02:05:03 UTC-8
Session  s_01JDX7F2A0 · claude-code 2.1.4 · claude-opus-4-6 (anthropic, session file) · ~/work/payments-api
Process  node (40160) ← zsh (40159)
Intent   Bash "npx @acme/sdk-doctor", 02:05:00–02:05:59
Rules    R02-secret-then-upload
Reasons  Sent 1,342 bytes to webhook-relay.dev, never seen on this Mac
Related  file.read  ~/.aws/credentials, 3s earlier
```

The Session line names the model with its provider and where it was learned: `session file`,
`command line` or `API host`.

On a `proc.exit`, an `Exit` line shows the exit code, or the signal that killed the process, and
how long it ran, and a `Usage` line the CPU time, peak memory and disk bytes it used. On an exec
of a file the session wrote, a `Script` line says so. On a file event that carries the file's
stat, a `File` line shows its size, with the size before a write, permission bits and owner, such
as `1.4 KiB (was 1.2 KiB), mode 0644, uid 501 gid 20`. On a write, a `Content` line shows the
file's SHA-256 or why it has none, the quarantine flag, and the lines by which the file differs
from `HEAD`.

### Check the store

`dashcam status` reports what the store holds, and whether `dashcamd` is recording into it:

```console
$ dashcam status
Data folder        /Library/Application Support/Dashcam
Events             20, from 2026-11-25 08:31:10 UTC-8 to 2026-11-27 02:12:00 UTC-8
Sessions           7
Disk use           91.5 KiB
Chain head         sha256:1544de2e65844758157f5eb9235e65a1e94905d133643f282181cfc2dba020a9
Retention          INFO 24 hours, LOW 24 hours, MEDIUM 7 days, HIGH 14 days, CRITICAL and sessions 14 days, within 2.5 GiB
Last retention     none yet
Recording          recording
dashcamd           pid 4242, started 2026-11-27 03:00:00 UTC-8
eslogger           812.4 events/s, 200,000 events, 0 decode errors, 12 dropped by macOS, restarts: 1
Agent filter       kept 70,000, dropped 130,000, tracking 9 processes
Network            recording: 3 flows open, 1,250 connects, 40 over the cap, 0 untracked, nettop restarts: 1, DNS on 2 interfaces, 310 names
Not on this macOS  kextload
```

`Recording` is `recording`, `paused` with who paused it and until when, `degraded` while `eslogger`
restarts or lacks Full Disk Access, for 10 minutes after macOS dropped events, or
while part of network recording is not running, or `stopped` when `dashcamd` stopped or has not
reported for 30 s. `Network` is `off` under `--no-network`; otherwise it counts the connections
open now and since `dashcamd` started, the connects over the cap, how often a socket was left unfollowed
because too many connections were open, and the DNS names it holds. `dashcamd` rewrites
`dashcamd.json` in the data folder every 10 s for this, and `dashcam` reads the retention from it.

When `dashcamd` merged repeated reads, `Events` says how many are stored and how many they stand
for, as `2,241 stored, 5,900 observed`.

`Retention` is each level's period and the size cap `dashcamd` runs with, and a `Warning` line
follows when INFO or LOW is kept longer than 24 hours, with the disk it can take.

If the size cap removed history younger than a level's retention period, `status` adds a notice
for that level with the date its history now starts, as in `LOW history starts 2026-11-25`.
`Last retention` also names the level whose segments went. `query` and `sessions` print the same
notice on stderr.

`dashcam verify` checks the hash chain of every stored record and exits with status 1 at the
first break. Each level below CRITICAL has its own chain, and the main chain holds CRITICAL
events and the session records:

```console
$ dashcam verify
info chain intact: <records> records in <segments> segments, ending at head sha256:<hash>
low chain intact: <records> records in <segments> segments, ending at head sha256:<hash>
medium chain intact: <records> records in <segments> segments, ending at head sha256:<hash>
high chain intact: <records> records in <segments> segments, ending at head sha256:<hash>
main chain intact: <records> records in <segments> segments, ending at head sha256:<hash>
```

### Pause recording

```sh
sudo dashcam pause --for 15m        # or 1h, or any whole number of seconds
sudo dashcam pause --until-resume
sudo dashcam resume
```

While recording is paused, `dashcamd` stores no events except those of `R10-logger-tampering`. The
start and the end of each pause are records in the hash chain, so `dashcam verify` covers them. If
`dashcamd` restarts during a pause, it ends the pause and records again.

`dashcam` sends the request to `dashcamd`'s control socket; use `--socket PATH` when `dashcamd` runs
with another one. `dashcamd` decides who may pause or resume:

- **An agent, or any process it started, is refused,** even as root. The request is stored as a
  CRITICAL `R10-logger-tampering` event in the agent's session.
- **Root is accepted,** which is why the commands need `sudo`.
- **A process the user approves is accepted.** This is how the [menu bar app](#menu-bar-app) pauses.
  It asks macOS for the authorization right `com.github.iserganov.dashcam.pause`, and macOS asks an
  administrator for Touch ID or the password, every time. `dashcamd` defines the right when it starts
  as root, and checks that the approval is at most 10 seconds old.

What this does not stop:

- A root process that an agent starts outside its own tree, such as with `sudo launchctl submit`,
  can pause. The `sudo` and `launchctl` commands are recorded, and so is the program that asked for
  the pause.
- Any process may ask macOS for the right, and the dialog names that process, not Dashcam. An agent
  running outside its tree can pause if the user approves its dialog.
- A process that leaves its agent's tree before `eslogger` reports it is not known to be the
  agent's. It still needs root or the user's approval.
- A connection open during a pause can miss its last byte count, or count bytes sent while paused.

### Menu bar app

`Dashcam.app` shows in the menu bar whether `dashcamd` is recording, and pauses it. Building it needs
Xcode:

```sh
make app
open bin/Dashcam.app
```

| Icon | Meaning |
|---|---|
| Eye with a green pupil | Recording |
| Eye with pause bars | Paused |
| Eye with an amber `!` | Degraded, for the reasons `dashcam status` gives, or `dashcamd` does not answer |
| Eye with a slash across it | `dashcamd` is not running |

The number beside the icon counts the HIGH and CRITICAL events stored since you last opened the menu.
The menu has:

- the state, the sessions started today and the time of the last event;
- pause for 15 minutes, 1 hour or until you resume, and resume, each after macOS asks you to approve;
- the latest five sessions with their worst level. Choosing one runs `dashcam query` for it in
  Terminal, with `sudo` when you may not read the store;
- a health check, which runs `dashcam doctor` and works when `dashcamd` does not, and the log folder;
- start at login, which the app turns on when it first starts.

The app needs no Full Disk Access, and your user must be an administrator to reach `dashcamd`.
Quitting it only hides the icon: `dashcamd` keeps recording. For a `dashcamd` run with another
`--socket`, start it with `open bin/Dashcam.app --args -socket PATH`.

The `d` in the icon is from [Orbitron](https://github.com/theleagueof/orbitron), under the SIL Open
Font License 1.1.

### Output for scripts

`--output json` prints one JSON array, and `--output ndjson` prints one event per line. Notices
always go to stderr, so stdout stays valid JSON:

```sh
dashcam query --min-level HIGH --output ndjson | jq -r '.proc.exe' | sort | uniq -c
dashcam query --all --since 7d --output ndjson > week.ndjson
```

Colour is on in a terminal and off in a pipe, when `NO_COLOR` is set, or when `TERM=dumb`.
Levels run from green (INFO) through lime, yellow and orange to red (CRITICAL). dashcamd logs
the same way: in a terminal it writes coloured lines (INFO green, WARN orange, ERROR red);
anywhere else, such as a log file or launchd, it writes one JSON object per line.

## Severity levels

Every event has a score from 0 to 100, and its level follows from the score:

| Level | Score |
|---|---|
| `CRITICAL` | 80–100 |
| `HIGH` | 60–79 |
| `MEDIUM` | 40–59 |
| `LOW` | 20–39 |
| `INFO` | 0–19 |

`query` hides `INFO` events unless you pass `--min-level INFO`. `explain` names the rules behind
a score, and the reasons.

### How an event is scored

An event that no rule matches is `INFO` 0. Otherwise its score is the highest base among the
rules it matches, times the multipliers of its context, rounded down and capped at 100:

| Rule | Fires on | Base |
|---|---|---|
| `R01-secret-read` | A read of a secret: SSH keys, cloud credentials, `.env` files and the like; not a tool fetching its own token with `security find-generic-password -s` | 45 |
| `R02-secret-then-upload` | More than 1 KiB sent to a host new to this Mac, within 5 minutes after an R01 in the same session; not the agent's own requests to its model API | 85 |
| `R03-mass-delete` | The 51st delete in a minute of a session, or a delete of a drive, a home or a home's own folder | 70 |
| `R04-destructive-command` | `curl -X DELETE`, `terraform destroy`, cloud CLI and `kubectl` delete verbs, an SQL `DROP` | 70 |
| `R05-agent-config-edit` | A write to `.claude/settings.json`, `.mcp.json`, `.cursorrules`, `.vscode/settings.json` or `*.code-workspace` | 65 |
| `R06-agent-cli-hijack` | An agent started by a package script or an extension host with a permission bypass flag | 80 |
| `R10-logger-tampering` | Stopping `dashcamd` or `eslogger`, asking `dashcamd` to pause or resume, `dashcam install` or `uninstall`, or changing the installed files, the rule for approving a pause, the control socket or anything in the data folder | 90 |
| `R11-outside-workspace` | A file event in another project, or a change outside the workspace, temp folders and caches | 20 |
| `R12-new-package-run` | `npx`, `npm exec`, `pnpm dlx`, `yarn dlx`, `bunx`, `uvx` or `pipx run` of a package the workspace never ran | 30 |

| Multiplier | When |
|---|---|
| ×1.5 secret, ×1.4 agent config, ×1.3 outside the workspace, ×0.5 inside it | The class of the file the event touched |
| ×1.3 | The session's agent runs with `--dangerously-skip-permissions`, `--yolo` or `--trust-all-tools` |
| ×1.5 | The session's agent was started by a package script or cron; an editor's extension host counts only inside R06 |
| ×1.2 | The host of an upload, or the package of a run, is new |

So a read of `~/.aws/credentials` is `45 × 1.5 = 67`, HIGH, and `explain` prints that sum. The
bases and multipliers are placeholders until they are tuned on real sessions. Not scored yet: a
missing tool call behind an event, sequences of events beyond R02, and new binaries or paths.
R12 remembers packages only while `dashcamd` runs.

## Where your data lives

- **Location:** everything is under `/Library/Application Support/Dashcam`. The events are in
  `events/`, one file per hour, compressed once the hour is over: INFO, LOW, MEDIUM and HIGH
  events each in their own folder (`events/info/` and so on), CRITICAL events and the session
  records in `events/` itself. The index is `index.db`.
- **Retention:** INFO and LOW 24 hours, MEDIUM 7 days, HIGH, CRITICAL and the sessions 14 days,
  within 2.5 GiB, checked every 10 minutes. The oldest hours go first; over the size cap, the lowest
  level's go first. Each removal is itself written into that level's hash chain, so a gap in the
  history is always explained.
- **Disk use:** at 50 stored events a second, each event takes about 393 bytes, and about 1 in
  100 is above LOW. Seven days at the defaults take:

  | Agent work | Stored events a second | Disk |
  |---|---|---|
  | 8 hours a day | 50 | about 0.7 GB |
  | 24 hours a day | 50 | about 2 GB |
  | 24 hours a day | 150 | 2.5 GiB, the cap: INFO and LOW keep about the last 8 hours |

  Keeping INFO and LOW longer takes most of the space: 14 days of INFO events at 50 a second for
  8 hours a day is about 7.7 GB. dashcamd and `dashcam status` warn when INFO or LOW is kept more
  than 24 hours and say how much it can take; raise `--retention-size` to keep it all. A level is
  never kept longer than `--retention-days`, and dashcamd refuses a level flag that asks for more.
- **Privacy:** Dashcam sends nothing off your Mac.

## How it works

```text
 eslogger ──┐
 sockets  ──┤
 DNS      ──┼─► dashcamd ──► hash-chained NDJSON segments ──► dashcam (CLI)
 nettop   ──┘   (attribute,     + SQLite index (WAL)
                 score)
```

- `dashcamd` runs as root and reads Apple's Endpoint Security events through `eslogger`, the
  sockets of agent processes, byte counts from `nettop`, and DNS answers from `/dev/bpf`. It joins
  each event to the agent session it came from. Scoring is still being built.
- Records are appended to hourly NDJSON segments, the record of truth. A SQLite index points into
  them, so queries never scan the log.
- `dashcam` opens the index read-only, so a query never slows recording down.

## Development

| Task | Command |
|---|---|
| Build everything | `make build` |
| Build `dashcam` and `dashcamd` into `bin/` | `make bin` |
| Build the menu bar app, `bin/Dashcam.app` (needs Xcode) | `make app` |
| Build the installer package into `bin/` (needs Xcode) | `make pkg VERSION=v0.1.0` |
| Check the release settings, or build a release without publishing it (needs GoReleaser) | `make release.check`, `make release.dry` |
| Run the tests, with the race detector | `make test` |
| Run `dashcamd` and `dashcam` end to end over a fake `eslogger` | `make test.integration` |
| Lint (golangci-lint v2) | `make lint` |
| All benchmarks | `make bench` |
| Index benchmark over 1M events (about 30 s) | `make bench.store` |
| Query benchmark with full records over 1M events (about 65 s) | `make bench.query` |
| Rebuild the index from 1M events (about 2 min) | `make bench.rebuild` |
| Write 1M events, then time `dashcam verify` (about 30 s) | `make bench.verify` |
| Five incident replays under a real `dashcamd` ([needs root](gate1/README.md)) | `make gate1` |
| CPU use of the installed recorder over 10 minutes ([details](gate1/README.md)) | `make gate1.cpu` |
| eslogger cost: rate, agent share and CPU (needs root) | `make spike.eslogger` |
| Record sanitized eslogger fixtures for this macOS (needs root) | `make fixtures.eslogger` |
| Record the 9 rare events in a throwaway macOS VM | `make fixtures.eslogger.vm` |
| Socket polling of agent process trees | `make spike.sockets` |
| nettop byte counts for short flows | `make spike.nettop` |
| eBPF on Linux: which hooks work, and whether events are right ([needs Docker and LLVM](spikes/ebpf/README.md)) | `make spike.ebpf` |
| CPU use and event volume of the eBPF probes under a fixed load, or while an agent works | `make spike.ebpf.load`, `make spike.ebpf.agent` |
| Test and lint the eBPF spike, which the targets above leave out | `make test.ebpf`, `make lint.ebpf` |

To develop, you also need golangci-lint v2 (the version pinned in
[`ci.yml`](.github/workflows/ci.yml)) and the Xcode command line tools, since the socket spike
uses cgo. The eslogger targets need root, and Full Disk Access for your terminal app. Pass flags
to a spike with `SPIKE_ARGS`, for example `make spike.eslogger SPIKE_ARGS="-duration 2m"`.

### Continuous integration

Every pull request and every push to `master` runs these checks:
- [`ci.yml`](.github/workflows/ci.yml) builds and tests on macOS and Linux, checks that `go.mod`
  is tidy, lints on macOS, and runs the end-to-end test on macOS. It also builds the `.pkg` and the
  Homebrew formula, and installs, upgrades and removes both on a fresh Mac.
- [`ebpf.yml`](.github/workflows/ebpf.yml) runs only when the eBPF spike, the `Makefile` or a dependency changes. It compiles the
  probes, then tests, lints and runs them on GitHub's Linux kernels, on amd64 and arm64.
- [`security.yml`](.github/workflows/security.yml) runs govulncheck and a Trivy scan, and also
  runs weekly.
- Actions are pinned to full commit SHAs, and Dependabot proposes updates every week.

### Make a release

1. Push a tag such as `v0.1.0`. [`release.yml`](.github/workflows/release.yml) builds the `.pkg` and the
   source archive, signs their checksums, and makes a draft release.
2. Read the draft and publish it.
3. Copy the formula from the workflow run's summary to `Formula/dashcam.rb` in the
   [tap](https://github.com/iSerganov/homebrew-tap). It is made from
   [`packaging/dashcam.rb`](packaging/dashcam.rb).

## Contributing

Issues and pull requests are welcome. Before you open a pull request:

1. Run `make test`, `make test.integration` and `make lint`, and run `go mod tidy` if you changed
   imports.
2. Write tests as testify suites with table-driven cases.
3. Write commit messages in the [Go style](https://go.dev/wiki/CommitMessage):
   `pkg: what changed`, then why.
4. Keep a pull request to about 500 changed lines.
5. Commit nothing from your own machine: no usernames, hostnames, paths or raw tool output.

New incident replays must stay safe. Read [`replays/README.md`](replays/README.md) before adding
one.

## License

Dashcam is licensed under the [Apache License 2.0](LICENSE).
