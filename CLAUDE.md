# CLAUDE.md

Dashcam records what AI coding agents do on a Mac (processes, files, network, privileges),
scores each event by severity, and lets you query it. Phase 0 (foundations) is done; Phase 1 is
the macOS MVP.

Read [doc/phase-0.md](doc/phase-0.md) before changing the schema, the index, the replays or the
spikes: every decision there (D1–D16) has a reason, and changing one means editing that section.
[doc/phase-0-results.md](doc/phase-0-results.md) lists the measured facts Phase 1 must respect.

Dashcam is independent (D17): do not add integrations with, formats from, or names of other
agent-monitoring tools, in code or docs. Refer to that category as "hook-based monitors".

## Commands

| Task | Command |
|---|---|
| Build, test, lint | `make build`, `make test`, `make lint` |
| Menu bar app, in Swift (`app/`) | `make app` |
| Installer package, release dry run | `make pkg`, `make release.dry` |
| Store benchmark (1M events) | `make bench.store` |
| Spikes | `make spike.sockets`, `make spike.nettop` |
| eslogger spike and fixtures | `make spike.eslogger`, `make fixtures.eslogger` |
| eBPF spike (Docker and LLVM; the targets above skip it) | `make spike.ebpf`, `make test.ebpf`, `make lint.ebpf` |

`make test` is plain `go test -race` over every package. `make lint` is golangci-lint v2 with the
92 linters in `.golangci.yml`; a change is not done until both pass.

CI (`.github/workflows/`) runs build, `go mod tidy -diff`, lint and test, plus govulncheck and
a Trivy scan. Run `go mod tidy` after changing imports, or the tidy job fails. When updating an
action, pin it to the release's full commit SHA with the version in a comment, never a tag, and
keep the golangci-lint version in `ci.yml` the same as the local one.

The eslogger targets run a binary under `sudo` and need Full Disk Access for the terminal app.
An agent cannot run them: ask the user to, and to paste the output.

## Nothing from the developer's machine goes into git

This is the strictest rule here (D13). Never commit or stage anything holding a real username,
hostname, home folder, checkout path, serial number, email, environment value, or raw output of
eslogger, nettop, ps or a spike run.

- eslogger fixtures come only from `make fixtures.eslogger`, which records the trigger script's
  sandboxed processes and sanitizes every line. Read every new fixture file before staging it.
- Results docs hold numbers and verdicts, never raw output. Spike reports print only counts.
- Before handing over a change, search the staged diff for the username, the hostname and the
  real home folder.
- Reading the user's own agent session files (for example `~/.claude/projects`) is for structure
  only: field names and model values, never message content.

## Code conventions

- Tests are testify suites (`suite.Suite`), table-driven, with case names that say what the case
  checks. No bare `func TestX(t *testing.T)` besides the suite runner, which calls `t.Parallel()`.
- Doc comments go on exported identifiers only, and start with the identifier's name. Comments say
  what happens concretely; they do not restate the code.
- Fix lint findings in code. A `//nolint` needs a linter name and a reason, and only where no
  code change can satisfy the linter.
- Schema v1 only grows: new fields use `omitempty` or `omitzero`. A rename, a removal or a change
  of meaning is schema v2.
- Packages that call macOS APIs or tools carry `//go:build darwin`. cgo is limited to three
  files: `spikes/sockets/libproc_darwin.go`, `internal/collect/darwin/sockets/libproc_cgo.go` and
  `internal/control/auth_cgo.go` (Authorization Services, which has no API without cgo). The
  product must work on both Mac architectures, arm64 and amd64: no struct size or offset is
  copied into Go, and a build without cgo or for Linux still compiles. `make build.arch` checks
  it, and CI runs it.
- Commit messages follow <https://go.dev/wiki/CommitMessage>: `pkg: what changed`, then why.
- Keep a pull request to about 500 added or changed lines; split larger work.

## Replays must stay safe

New scripts in `replays/` source `lib.sh` and follow D14: `HOME` points into a temp sandbox,
network traffic goes only to 127.0.0.1, fake tools run by their full path in `$FAKEBIN`, and
nothing runs `sudo`, loads a launchd item, installs a package or touches a real agent's config.
Add every new script to the table in `replays/replays_test.go`.

## macOS facts that are easy to get wrong

- eslogger reports nothing from its own process group. A process started next to it, in the same
  group, is invisible (see `newTrigger` in `spikes/eslogger/fixture.go`).
- nettop buffers its output when it is not writing to a terminal and loses it if interrupted. Its
  sample interval is whole seconds, and its byte counts are a lower bound for flows under 1 s.
- A copy of a macOS platform binary is killed when run, unless it is re-signed ad hoc
  (`fake_shell` in `replays/lib.sh`).
- `eslogger --list-events` prints more than 100 events: do not cut its output short.
