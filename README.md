# dashcam
Dashcam — a flight recorder for AI coding agents. Logs what agents actually do on your machine (processes, files, network, privileges), scores each event by severity, and lets you query it from the CLI.

## Status

Phase 0 (foundations) is in progress. See [doc/phase-0.md](doc/phase-0.md) for its plan, decisions and exit criteria.

## Development

Needs the Go version in `go.mod` and golangci-lint v2.

| Task | Command |
|---|---|
| Build | `make build` |
| Test | `make test` |
| Lint | `make lint` |
| Benchmarks | `make bench` |
| Store benchmark (1M events, about 30 s) | `make bench.store` |
