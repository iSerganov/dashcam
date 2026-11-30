# spike-eslogger

A Phase 0 spike for Gate 0 item G5 (see [doc/phase-0.md](../../doc/phase-0.md)). It answers one
question: can Dashcam afford to record through Apple's `eslogger`?

It runs `eslogger` on every event the roadmap subscribes to and decodes the JSON stream the way
the Phase 1 collector will. When it stops, it prints:

- events per second for each event type;
- how many came from an agent's process tree (the agents running when it starts, every process
  they fork, and any agent started later);
- events eslogger dropped, counted from gaps in `global_seq_num`;
- CPU used by eslogger and by the decoding, as a percentage of one core and of all cores;
- roadmap events this macOS's eslogger does not offer.

The report holds only event names, counts and percentages: no paths, process names or user
details. It is safe to paste into the results doc.

## Run

```sh
make spike.eslogger                            # 10 minutes, agents claude and codex
make spike.eslogger SPIKE_ARGS="-duration 2m"  # shorter run
```

The target builds the spike as you, then runs only the binary under `sudo`, which asks for your
password. Ctrl-C stops early and still prints the report.

| Flag | Default | Meaning |
|---|---|---|
| `-duration` | `10m` | How long to record |
| `-agents` | `claude,codex` | Comma-separated executable names that start an agent tree |
| `-events` | the roadmap's 23 events | Comma-separated eslogger events to subscribe to instead |

## Requirements

- macOS 26 or later, run as root.
- Full Disk Access for the app you run it from (Terminal, iTerm or VS Code): System Settings →
  Privacy & Security → Full Disk Access. Without it, eslogger exits with a permission error.

## The measurement for G5

Start a Claude Code session on a real repository, give it a task that takes about 10 minutes
(reading, editing, running tests), then run `make spike.eslogger` in another terminal. Gate 0
passes when "together" averages under 3% of all cores, the figure in brackets on the CPU line.

To see what a smaller subscription saves, pass the events to keep, for example without
`close` and `write`:

```sh
make spike.eslogger SPIKE_ARGS="-events exec,fork,exit,open,create,unlink,rename,setmode,setowner,readdir"
```

## Fixtures (G6)

```sh
make fixtures.eslogger    # writes testdata/eslogger/<macOS version>/
```

Fixture mode records eslogger output for the Phase 1 decoder's tests. It does not record what
the machine happens to be doing. It starts eslogger, runs [`trigger.sh`](trigger.sh) as you
(not as root), and keeps only events from that script's process tree. The script runs every
incident replay and a few extra safe triggers, all inside temp sandboxes. Then:

- each event type gets one `<event>.ndjson` file with up to `-per-type` (default 3) events.
  `create` and `rename` keep that many for each destination type, an existing file or a new
  name, so both shapes are recorded;
- `list-events.txt` saves what this eslogger offers, so a later macOS that drops an event shows
  up as a diff;
- every kept line is sanitized first: home and per-user temp folders, the username, hostname,
  UID and GID, and device and session numbers are replaced, and environment values are redacted.

It prints how many events it kept per type. Events no safe script can cause, such as `kextload`
or `screensharing_attach`, are listed as not triggered. Read the files before committing them.

| Flag | Default | Meaning |
|---|---|---|
| `-fixtures` | — | Folder to write fixtures to; switches the spike to fixture mode |
| `-per-type` | `3` | Events to keep per event type, and per destination type for `create` and `rename` |
