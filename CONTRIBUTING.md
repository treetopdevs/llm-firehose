# Contributing

Agent Firehose is a small, local-first Go project. Contributions that add
adapters, improve timeline readability, or harden capture paths are the most
valuable.

## Ground rules

- **TDD.** Every behavior change starts with a failing test. The test suite is
  fast (`go test ./...` runs in seconds) — keep it that way.
- **Local-first.** No network calls unless you join a room; no telemetry, no
  cloud dependencies. Only `internal/room` may contact another machine, and the
  capture engine and daemon never do. libp2p belongs to `internal/room/link` alone.
- **Power over privacy on your own machine.** Privacy modes decide what captured
  history (the spool, the live stream, exports) keeps. Local views and
  host-private state favor usefulness: the workspace graph shows readable names
  and paths, and repository roots persist, in every mode.
- **Structured over verbose.** Every event needs a category, a one-line human
  summary, and enough payload to understand it in the detail pane.
- **Never break the agent.** Capture paths (hooks, plugins) must fail silently
  rather than interrupt someone's coding session. Surface failures in the
  timeline instead (`meta`/`warn` events).

## Development

```sh
go test ./...          # full suite
go vet ./...
go build ./cmd/firehose
```

Package layout:

- `internal/event` — the normalized envelope (start here)
- `internal/privacy` — capture-mode redaction
- `internal/capture` — Admission, lifecycle, durable queries, and Live Subscriptions
- `internal/capture/internal/*` — sealed spool and disposable Projection implementations
- `internal/adapters/*` — one package per source
- `internal/store` — ring buffer, filters, coalescing
- `internal/tui` — Bubble Tea model/view
- `internal/cli` — testable subcommand implementations (status, emit, ingest, export, privacy, hook forwarding)
- `internal/install` — adapter hook/OTel installers, doctor checks, OTel forward targets
- `internal/config` — load/save of `~/.agentfirehose/config.json` and defaults
- `internal/daemon` — local HTTP adapter over an injected Capture Engine
- `internal/host` — shared daemon and daemonless composition
- `cmd/firehose` — flag parsing and wiring only

## Adding an adapter

See [docs/adapters.md](docs/adapters.md). Start from real captured payloads —
paste actual lines from the source into your parser tests as fixtures rather
than inventing shapes.

## Pull requests

Keep them focused. A PR that adds one adapter with tests and a doctor check is
ideal. Include a sample of the raw source payloads your parser handles.
