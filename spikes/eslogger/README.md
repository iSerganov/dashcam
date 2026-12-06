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

After the report, the spike prints how many events dashcamd would store after each trimming step:
events of agent trees, then without folder opens, then with repeated reads merged. It gives
events per second and megabytes per hour before compression, and how many summary records the
minutes that left reads out would add. It runs dashcamd's own tree, merger and summary tracker
over the stream, and prints counts only. The noise-prefix list and the per-process cap are not
measured: they need the path classifier of M8.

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
| `-vm` | off | Record the events no trigger causes, from every process, for `-duration` (see below) |

## Fixtures from a VM

Nine subscribed events have no fixture, because no safe script on your own Mac causes them, and
most come from system processes outside any script's tree: `su`, `authorization_judgement`,
`tcc_modify`, `btm_launch_item_add`, `kextload`, `get_task`, `trace`, `remote_thread_create` and
`screensharing_attach`. `-vm` records them in a throwaway macOS virtual machine:

```sh
make fixtures.eslogger.vm                     # 15 minutes
make fixtures.eslogger.vm VM_DURATION=30m
```

`-vm` keeps every event of those nine types, from any process, up to `-per-type` each, and
nothing else. That is safe only because the guest holds nothing of yours, so it refuses to run
unless `sysctl kern.hv_vmm_present` is 1. Every kept line still goes through the sanitizer. Read
every file before committing it.

### Set up the VM

Tart runs macOS guests on Apple's Virtualization framework.

1. `brew install cirruslabs/cli/tart`
2. Pick a macOS 26 image from [ghcr.io/cirruslabs](https://github.com/orgs/cirruslabs/packages),
   on the same macOS release as your Mac if one exists, then
   `tart clone ghcr.io/cirruslabs/<image>:latest dashcam-vm`. The image's page gives its login.
3. `tart run dashcam-vm --dir=dashcam:<your checkout>` shares your checkout with the guest, at
   `/Volumes/My Shared Files/dashcam`.

In the guest: install the Xcode command line tools (`xcode-select --install`) and Go, give
Terminal Full Disk Access, then, from a copy of the shared checkout inside the guest, start
`make fixtures.eslogger.vm`.

### Cause the events while it records

| Event | What to do in the guest |
|---|---|
| `su` | `su $USER -c true`, and type the password |
| `authorization_judgement` | Open a System Settings pane that asks for your password to unlock a change, such as Users & Groups |
| `tcc_modify` | Grant Terminal a permission in Privacy & Security, or run `tccutil reset Camera` |
| `btm_launch_item_add` | Write a LaunchAgent plist that runs `/usr/bin/true` to `~/Library/LaunchAgents/` and run `launchctl bootstrap gui/$(id -u) <plist>` |
| `get_task`, `trace` | `sleep 600 &`, then `lldb -p $!`, then `detach` and `quit` |
| `remote_thread_create` | In that `lldb` session, before `detach`: `process load /usr/lib/libz.dylib` |
| `kextload` | `sudo kmutil load -b com.apple.filesystems.smbfs` |
| `screensharing_attach` | Turn on Screen Sharing in General → Sharing, then from your Mac `open vnc://$(tart ip dashcam-vm)` |

These are not guaranteed. `kextload` may need Reduced Security, set from the guest's Recovery,
and a guest may not allow it. `remote_thread_create` may need SIP turned off in the guest. The
spike lists any event it did not see as "none: not triggered"; record that in the results doc,
with the reason.

### Afterwards

Copy the new `<event>.ndjson` files to the shared checkout's `testdata/eslogger/<version>/`, read
each one, then delete the VM: `tart delete dashcam-vm`. The decoder's fixture test then needs a
row for each new file.
