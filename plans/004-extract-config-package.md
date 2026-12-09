# Plan 004: Move on-disk configuration out of `internal/cli` into `internal/config`

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Base**: branch from `origin/main`, not from the main checkout's current branch.
>
> **Plans directory**: `plans/` is an untracked folder in the maintainer's main checkout. Never commit it. If your worktree has no `plans/README.md`, report your status in your final message instead of editing it.
>
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- internal/cli cmd internal/daemon internal/host internal/client CLAUDE.md AGENTS.md CONTRIBUTING.md`
> If `internal/cli/cli.go` lines 28-96 no longer match the excerpt below, STOP.

## Status

- **Priority**: P2
- **Effort**: S–M (mechanical, touches ~17 files, no behavior change)
- **Risk**: LOW
- **Depends on**: none. Plan 005 depends on this one. If plan 003 landed first, `Config.mode()` already calls `privacy.ModeOrDefault` — keep that body.
- **Category**: tech-debt
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

The daemon (`internal/daemon`) is meant to be a thin local-HTTP adapter over the
Capture Engine (`docs/architecture/capture-engine.md`, "Host adapters"). Today it
imports `internal/cli` — the package of CLI subcommand implementations — mainly
to get the `Config` type and its load/save functions. Configuration is its own
concern (the user's `~/.agentfirehose/config.json`), used by the CLI, the daemon,
the host wiring and the binaries. Giving it its own small package removes the
daemon→cli dependency for config, and is the prerequisite for plan 005 (moving
installers/doctor out of `cli`). No behavior or file format changes.

## Current state

- `internal/cli/cli.go:28-96` — everything that moves:
  ```go
  // DefaultDaemonAddr is where the local daemon listens unless configured.
  const DefaultDaemonAddr = "127.0.0.1:4517"

  // Config is the on-disk configuration (~/.agentfirehose/config.json).
  type Config struct {
  	SpoolDir    string `json:"spool_dir,omitempty"`
  	PrivacyMode string `json:"privacy_mode,omitempty"`
  	CodexDir    string `json:"codex_sessions_dir,omitempty"`
  	DaemonAddr  string `json:"daemon_addr,omitempty"`
  }

  // LoadConfig reads config.json under home, filling defaults.
  func LoadConfig(home string) (Config, error) { ... }   // lines 41-72

  // SaveConfig validates cfg and writes it to config.json under home.
  func SaveConfig(home string, cfg Config) error { ... }  // lines 75-88

  func (c Config) mode() privacy.Mode { ... }              // lines 90-96
  ```
  `mode()` is called inside `cli.go` at lines 167, 237, 258 (`Policy: cfg.mode()`).
- Users outside `internal/cli` (all reference `cli.Config`, `cli.LoadConfig`,
  `cli.SaveConfig` or `cli.DefaultDaemonAddr`):
  `cmd/firehose/main.go` (incl. `type cfgType = cli.Config` at line 282),
  `cmd/firehose/viewfeed_test.go`, `cmd/firehosed/main.go`,
  `internal/client/client_test.go`, `internal/daemon/daemon.go`,
  `internal/daemon/endpoints.go`, `internal/daemon/daemon_test.go`,
  `internal/daemon/endpoints_test.go`, `internal/daemon/stream_test.go`,
  `internal/daemon/worktree_states_test.go`, `internal/daemon/worktrees_test.go`,
  `internal/host/daemon.go`, `internal/host/feed.go`, `internal/host/daemon_test.go`,
  `internal/host/feed_test.go`, `internal/host/worktrees_test.go`.
- Inside `internal/cli`, `Config` is used unqualified in `cli.go`, `doctor.go:31`,
  `status.go`, `privacy.go`, `cli_test.go`. **Exception:** `internal/cli/daemonroute_test.go` is an external test package (`package cli_test`) and already writes `cli.Config` / `cli.DefaultDaemonAddr` — treat it like the outside callers in Step 3 (qualified replace), not Step 2; `DefaultDaemonAddr`
  in `doctor.go:66` and others.
- Config tests to move: `TestSaveConfigRoundTrip` (`cli_test.go:1399`),
  `TestSaveConfigRejectsBadMode` (`:1418`), `TestLoadConfigDefaults` (`:1430`).
- `internal/daemon` has a method `func (s *Server) config() cli.Config`
  (`daemon.go:229`). A method named `config` does not clash with a package named
  `config`, but inside method bodies of `Server` the package is still reachable
  as `config.` — no local variable named `config` exists in the importing files
  today (checked with grep), so no shadowing issues are expected.
- Docs that describe `internal/cli` as owning config: `CLAUDE.md` (line ~85,
  "`internal/cli` — testable subcommand implementations (config, doctor, install, …)"),
  `CONTRIBUTING.md:39`. Check `AGENTS.md` for the same sentence.

## Commands you will need

| Purpose | Command | Expected |
|---|---|---|
| Format | `gofmt -l .` | no output |
| Vet | `go vet ./...` | exit 0 |
| Build both binaries | `go build -o /dev/null ./cmd/firehose && go build -o /dev/null ./cmd/firehosed` | exit 0 |
| Config tests | `go test ./internal/config` | `ok` |
| Full suite | `go test ./...` | all `ok` |

## Scope

**In scope**: create `internal/config/config.go` and `internal/config/config_test.go`;
edit `internal/cli/*.go` and every file in the "Users outside" list above; doc
sentences in `CLAUDE.md`, `AGENTS.md` (if present), `CONTRIBUTING.md`.

**Out of scope**:
- Moving installers, doctor or OTel forwarding (that is plan 005).
- Any change to `config.json` field names, defaults or validation.
- Adding a type alias `cli.Config = config.Config` — the approved design forbids
  permanent compatibility shims; update callers instead.

## Git workflow

- Branch: `refactor/config-package` from `origin/main`.
- Commit style: `refactor(config): move on-disk configuration out of the cli package`.
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Create `internal/config`

Create `internal/config/config.go` (`package config`, doc comment
`// Package config loads and saves Firehose's on-disk configuration.`). Move
verbatim from `cli.go:28-96`, renaming:
- `DefaultDaemonAddr` → `DefaultDaemonAddr` (same)
- `Config` → `Config` (same)
- `LoadConfig` → `Load`
- `SaveConfig` → `Save`
- `func (c Config) mode()` → exported `func (c Config) Mode() privacy.Mode`
  (doc: `// Mode is the configured Capture Policy, balanced when unset or unknown.`)

Move the three config tests into `internal/config/config_test.go` (package
`config`), renaming calls `LoadConfig`→`Load`, `SaveConfig`→`Save`. Delete them
from `cli_test.go`. Delete the moved code from `cli.go`.

**Verify**: `go test ./internal/config` → `ok` with 3 tests
(`go test -v ./internal/config | grep -c -- '--- PASS'` → `3`).

### Step 2: Update `internal/cli`

Add import `"agentfirehose/internal/config"` where needed; replace unqualified
`Config` → `config.Config`, `LoadConfig` → `config.Load`, `SaveConfig` →
`config.Save`, `DefaultDaemonAddr` → `config.DefaultDaemonAddr`, `cfg.mode()` →
`cfg.Mode()`. Do this in `cli.go`, `doctor.go`, `status.go`, `privacy.go`,
`install.go`/`otelforward.go` (only if they reference these), and `cli_test.go`/`privacy_test.go` (package `cli`). Do NOT apply the unqualified replace to `daemonroute_test.go` (package `cli_test`) — it gets Step 3's qualified replace.
Be careful not to rewrite identifiers that merely contain the word, e.g.
`ClaudeHooksConfigured`, `ClaudeOTelConfigured` — use whole-word replacement.

**Verify**: `go vet ./internal/cli && go test ./internal/cli` → `ok`.

### Step 3: Update every other caller

In each file of the "Users outside" list: replace `cli.Config` →
`config.Config`, `cli.LoadConfig` → `config.Load`, `cli.SaveConfig` →
`config.Save`, `cli.DefaultDaemonAddr` → `config.DefaultDaemonAddr`; add the
`config` import; remove the `cli` import only where the compiler reports it unused.
A whole-word sed is acceptable, e.g.
`sed -i '' -E 's/\bcli\.(Config|DefaultDaemonAddr)\b/config.\1/g; s/\bcli\.LoadConfig\b/config.Load/g; s/\bcli\.SaveConfig\b/config.Save/g' <file>`
(macOS sed; on GNU sed drop the `''`). Then run `goimports` if available, else fix
imports by hand.

**Verify**: `grep -rnE 'cli\.(Config|LoadConfig|SaveConfig|DefaultDaemonAddr)\b' --include='*.go' .` → no output;
`go build -o /dev/null ./cmd/firehose && go build -o /dev/null ./cmd/firehosed` → exit 0.

### Step 4: Update docs

- `CLAUDE.md` architecture list: change the `internal/cli` bullet so it no longer
  claims config, and add `- **\`internal/config\`** — load/save of \`~/.agentfirehose/config.json\` and defaults.`
- Same sentence in `AGENTS.md` if it exists there; `CONTRIBUTING.md:39` package list: add `internal/config`.

**Verify**: `grep -n 'internal/config' CLAUDE.md CONTRIBUTING.md` → at least one line each.

### Step 5: Full validation

**Verify**: `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`;
`go list -f '{{join .Imports "\n"}}' ./internal/daemon | grep -c 'internal/cli'` → still `1`
(daemon still uses cli for installers/doctor until plan 005 — that is expected).

## Test plan

No new behavior. The three moved config tests keep pinning defaults, round-trip
and bad-mode rejection; the whole suite is the regression net. Confirm the test
count did not drop: before Step 1 run
`go test -v ./internal/cli 2>/dev/null | grep -c -- '--- PASS'` (record N; `internal/config` does not exist yet);
after Step 5, `go test -v ./internal/cli ./internal/config 2>/dev/null | grep -c -- '--- PASS'` must print the same N.

## Done criteria

- [ ] `internal/config/config.go` exists; `go doc ./internal/config` lists `Config`, `Load`, `Save`, `DefaultDaemonAddr`, `Config.Mode`
- [ ] `grep -rnE 'cli\.(Config|LoadConfig|SaveConfig|DefaultDaemonAddr)\b' --include='*.go' .` → no output
- [ ] `grep -n 'func LoadConfig\|func SaveConfig\|type Config struct' internal/cli/*.go` → no output
- [ ] PASS count across `./internal/cli ./internal/config` unchanged
- [ ] `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`
- [ ] `plans/README.md` status row updated

## STOP conditions

- `internal/config` already exists with different content.
- Moving the code creates an import cycle (`internal/config` must import only
  stdlib and `internal/privacy`; if it seems to need anything else, STOP).
- Any test needs a behavior change (not just a rename) to pass.

## Maintenance notes

- New config fields go in `internal/config`; the daemon's `/config` handler
  (`internal/daemon/daemon.go` `handleConfigUpdate`) still decides which fields
  apply live vs. on restart.
- `docs/adapters.md:284-287` still tells adapter authors to touch
  `internal/cli/doctor.go` and `install.go`; plan 005 updates that.
