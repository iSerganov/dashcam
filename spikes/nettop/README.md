# spike-nettop

A Phase 0 spike for Gate 0 item G8 (see [doc/phase-0.md](../../doc/phase-0.md)). The macOS MVP
plans to take per-flow byte counts from the built-in `nettop` tool. This spike checks how far
those counts can be trusted, above all for flows shorter than nettop's one-second sample
interval.

It starts nettop on its own process's loopback TCP flows, then sends 256 KiB over local
connections lasting 0.1, 0.5, 1 and 5 seconds, `-repeat` times each, with a pause between
flows. Afterwards it prints, for each flow length, how many flows nettop saw, how many it
counted exactly, and the average share of bytes it captured. Nothing leaves the machine.

```sh
make spike.nettop                         # 3 flows of each length, about 30 s
make spike.nettop SPIKE_ARGS="-repeat 5"
```

No root is needed. nettop writes nothing until it exits when its output is not a terminal, so
the spike asks it for a fixed number of samples that outlasts every flow.

| Flag | Default | Meaning |
|---|---|---|
| `-repeat` | `3` | How many flows of each length to send |
