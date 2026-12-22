# Incident replays

One script per incident pattern in the roadmap's incident table. Each script reproduces the
**OS-level shape** of its incident: which kind of process touched which kind of path or host, and
in what order. It does not reproduce the attack itself. Phase 1 runs these under the recorder and
checks that each one is flagged at the expected level (Gate 1: 5 of 5 flagged).

## Running

```sh
make test                                      # runs every replay and checks it left nothing behind
bash replays/quietvault-token-hunt.sh          # run one replay
DASHCAM_REPLAY_KEEP=1 bash replays/<name>.sh   # keep its sandbox to inspect what it did
```

The scripts need only tools that ship with macOS (`bash`, `nc`, `curl`, `git`, `codesign`). They
take no flags. The only environment variable they read is `DASHCAM_REPLAY_KEEP`.

## Why they are safe

[`lib.sh`](lib.sh) sets up a sandbox that every script sources first:

- **Files:** `HOME` points to a fresh `mktemp -d` folder. Fake credentials, configs, LaunchAgents
  and "drives" are created inside it. The sandbox is deleted on exit.
- **Network:** requests go only to a one-shot listener on 127.0.0.1 that the script starts.
- **Tools:** `aws`, `terraform`, `psql` and similar are copies of `/usr/bin/true` called by
  their full path in the sandbox, so a real tool of that name can never run. Their command line
  is the only evidence.
- **Agents:** `claude`, `node`, `npm` and other agent or runtime processes are copies of
  `/bin/bash` under that name. macOS kills a copied platform binary, so each copy is re-signed
  ad hoc, which means its code-signing ID is not the real vendor's.
- **Git:** the system and global git config are ignored, and pushes go to a bare repository
  inside the sandbox.
- **Never:** `sudo`, loading a launchd item, installing a real package, or touching a real
  agent's config.

Each script also has a trace, `internal/score/testdata/replays/<script>.ndjson`: the events the
recorder would store for the attack it stands in for, with `/Users/dev` paths. A test in
`internal/score` scores each trace and checks the rules it fires and its worst level. A real run
cannot prove those rules, since the sandbox makes `~/.aws/credentials` a temporary file.

`replays_test.go` runs each script with a decoy `HOME`, an empty working directory and its own
`TMPDIR`, and fails if any of them is left non-empty.

## Adding a replay

Write `<incident>-<shape>.sh` that sources `lib.sh`, add it to the table in `replays_test.go`,
and write its trace and its row in `internal/score/replay_test.go`. Both tests fail if a script
is missing from their table.
