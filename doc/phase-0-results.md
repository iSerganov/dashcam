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
