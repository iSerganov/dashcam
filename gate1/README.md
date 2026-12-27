# Gate 1 checks

Two scripts that check, on a real Mac, what tests cannot. They print rules, levels and numbers
only: no path, host or user name, so their output can be shared.

## `make gate1`

Runs five of the [incident replays](../replays/README.md) under a real `dashcamd` and says whether
each was flagged by its rule at its level. It fails unless all five were. It takes a minute or two.

- **Run it from a plain terminal, as yourself.** It asks for `sudo` to start `dashcamd`. From an
  agent, the replays would join that agent's session.
- **The terminal app needs Full Disk Access:** `eslogger` gets it from there.
- This `dashcamd` is a second one, with its own store, no control socket and no network recording.
  At the end it is stopped and its files are deleted.
- **An installed Dashcam sees some of the replays too.** Three of them start a fake `claude`, so
  they add CRITICAL events to your own store.
- The sandboxes are in `/Users/Shared`, not in a temp folder, where a burst of deletes scores half.

The replays use a home of their own, so the rules that need the real one (R02, R11 and most of R01)
are checked by the traces in `internal/score/testdata/replays/`, not here.

## `make gate1.cpu`

Measures the CPU time that the installed `dashcamd`, its `eslogger` and its `nettop` use, and fails
when together they reach 3% of the machine. Keep an agent working while it runs. It needs no root.

```sh
make gate1.cpu                # 10 minutes
make gate1.cpu DURATION=60    # a quick look
```
