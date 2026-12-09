# Plan 005: Move adapter installers, doctor checks and OTel forwarding out of `internal/cli` into `internal/install`

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Base**: branch from `origin/main` **after plan 004 has merged** (or stack on
> plan 004's branch). Not from the main checkout's current branch.
>
> **Plans directory**: `plans/` is an untracked folder in the maintainer's main checkout. Never commit it. If your worktree has no `plans/README.md`, report your status in your final message instead of editing it.
>
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- internal/cli internal/daemon/endpoints.go internal/daemon/otel_forward.go cmd/firehose/main.go docs/adapters.md CLAUDE.md CONTRIBUTING.md`
> Expected drift: plan 004's rename of `cli.Config` → `config.Config` etc. Anything
> else in `install.go`, `doctor.go` or `otelforward.go` is a STOP.

## Status

- **Priority**: P2
- **Effort**: M (pure move of 3 source files + ~38 tests)
- **Risk**: LOW
- **Depends on**: plans/004-extract-config-package.md (the moved code needs `config.Config` and `config.DefaultDaemonAddr` without importing `cli`)
- **Category**: tech-debt
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

`internal/daemon` is the Capture Engine's local-HTTP adapter
(`docs/architecture/capture-engine.md`), but it depends on `internal/cli`, the
package of CLI subcommand implementations, for the adapter installers
(`/install/{adapter}`), doctor checks (`/doctor`) and OTel forwarding targets.
`cli` has become a catch-all: `install.go` alone is 917 lines. The code is
already cleanly separable: nothing in `cli.go`/`privacy.go`/`status.go` uses the
installer/doctor/forwarding code, and that code uses only `Config`,
`DefaultDaemonAddr` (moved to `internal/config` by plan 004) from the rest of `cli`.
After this plan the daemon no longer imports `internal/cli` at all.

## Current state

- Files that move as a unit (each `package cli` today):
  - `internal/cli/install.go` (917 lines) — `InstallClaudeCode`, `InstallClaudeOTel`,
    `InstallClaudeOTelWith`, `ClaudeOTelOptions`, `ErrClaudeOTelConflict`,
    `ClaudeOTelEnvironment`, `ClaudeOTelConfigured`, `ClaudeHookEvents`,
    `CodexHookEvents`, `InstallCodex`, `CodexHooksConfigured`, `InstallOpenCode`,
    `AntigravityHookEvents`, `InstallAntigravity`, `AntigravityHooksConfigured`,
    `ClaudeHooksConfigured`, plus unexported helpers (`quoteCommandPath`,
    `isFirehoseCommand`, `claudeForwardArgs`, `commandAvailable`, …).
  - `internal/cli/doctor.go` (178 lines) — `Check`, `Doctor(cfg Config, home string) []Check`.
  - `internal/cli/otelforward.go` (262 lines) — `OTelForwardTargets`,
    `OTelForwardPath`, `LoadOTelForward`, `ValidateOTelForwardTarget`, `UninstallClaudeOTel`.
- Verified at `bee090a`: the only identifiers these three files use from the rest
  of `cli` are `Config`, `DefaultDaemonAddr` and the `mode` method; nothing in
  `cli.go`, `privacy.go` or `status.go` uses identifiers from these three files.
- Callers outside `cli`:
  - `cmd/firehose/main.go:120-167` — `install`/`uninstall`/`doctor` subcommands
    (`cli.InstallClaudeCode`, `cli.InstallClaudeOTelWith`, `cli.ClaudeOTelOptions`,
    `cli.LoadOTelForward`, `cli.InstallOpenCode`, `cli.InstallCodex`,
    `cli.InstallAntigravity`, `cli.UninstallClaudeOTel`, `cli.Doctor`).
  - `internal/daemon/endpoints.go:90-160` — `/doctor` and `/install/{adapter}`.
  - `internal/daemon/otel_forward.go:43-88` — `cli.OTelForwardTargets`,
    `cli.OTelForwardPath`, `cli.LoadOTelForward`, `cli.ValidateOTelForwardTarget`.
  - `internal/daemon/endpoints_test.go`, `internal/daemon/otel_forward_test.go`.
  - `internal/daemon/endpoints.go:170` also uses `cli.ExportVersion` — see Step 4.
- Tests in `internal/cli/cli_test.go` that exercise only the moving code (move
  them; none of them also call CLI-side functions — verified):
  `TestInstallClaudeCode*` (5), `TestIsFirehoseCommandRecognisesOwnedForwardersOnly`,
  `TestClaudeHooksConfiguredRejectsPartialCoverage`, `TestInstallClaudeOTel*` (13),
  `TestUninstallClaudeOTel*` (2), `TestDoctor*` (5),
  `TestCommandPathQuotingIsPlatformAppropriate`, `TestInstallOpenCodeWritesPlugin`,
  `TestInstallCodex*` (4), `TestCommandAvailableAbsolutePathExecBit`,
  `TestInstallAntigravityHooks`, `TestAntigravityHooksConfiguredRequiresAllThreeEventsAndLiveExecutable`.
  Helpers they use: `firehoseCommands`, `writeClaudeSettings`, `antigravityFixture`,
  `testConfig` — `testConfig` and `antigravityFixture` are also used by tests that
  stay; **copy** those two into the new test file, **move** the other two.
  The fixtures are read via `filepath.Join("..", "adapters", ...)`, which resolves
  identically from `internal/install`.
- Docs naming the old paths: `docs/adapters.md:284-287`, `CLAUDE.md` (the
  `internal/cli` bullet), `CONTRIBUTING.md:39`.

## Commands you will need

| Purpose | Command | Expected |
|---|---|---|
| Format | `gofmt -l .` | no output |
| Vet | `go vet ./...` | exit 0 |
| Build | `go build -o /dev/null ./cmd/firehose && go build -o /dev/null ./cmd/firehosed` | exit 0 |
| Moved tests | `go test ./internal/install` | `ok` |
| Full suite | `go test ./...` | all `ok` |
| Test count | `go test -v ./internal/cli ./internal/install 2>/dev/null \| grep -c -- '--- PASS'` | same number before and after |

## Scope

**In scope**: create `internal/install/` (`install.go`, `doctor.go`,
`otelforward.go`, `install_test.go`); edit `internal/cli/cli_test.go` (remove moved
tests), `internal/cli/*.go` (delete moved files), `cmd/firehose/main.go`,
`internal/daemon/endpoints.go`, `internal/daemon/otel_forward.go`,
`internal/daemon/endpoints_test.go`, `internal/daemon/otel_forward_test.go`,
`docs/adapters.md`, `CLAUDE.md`, `AGENTS.md` (if it has the same bullet), `CONTRIBUTING.md`.

**Out of scope**:
- Any logic change in the moved code — move verbatim except the `Config` /
  `DefaultDaemonAddr` / `mode()` qualifiers.
- The duplicated install-dispatch switch in `cmd/firehose/main.go:115-165` vs
  `internal/daemon/endpoints.go:100-160` (see Maintenance notes).
- Hook-forwarding code (`HookForward`, `RunHookForwardCommand`) — it stays in `cli`.

## Git workflow

- Branch: `refactor/install-package` (from `origin/main` after 004, or stacked on 004's branch).
- Commit style: `refactor(install): move installers, doctor and OTel forwarding out of cli`.
- Do NOT push or open a PR unless instructed.

## Steps

### Step 0: Record the baseline test count

**Verify**: `go test -v ./internal/cli 2>/dev/null | grep -c -- '--- PASS'` → record N.

### Step 1: Move the source files

`git mv internal/cli/install.go internal/install/install.go`, likewise
`doctor.go` and `otelforward.go`. In each, change `package cli` → `package install`
(add `// Package install writes and checks agent hook/OTel configuration and reports doctor checks.`
to `install.go`), then qualify: `Config` → `config.Config`, `DefaultDaemonAddr` →
`config.DefaultDaemonAddr`, `cfg.mode()` → `cfg.Mode()` (whole-word; do not touch
`…Configured` identifiers). Add import `agentfirehose/internal/config`.

**Verify**: `go build ./internal/install` → exit 0;
`go list -f '{{join .Imports "\n"}}' ./internal/install | grep -c 'internal/cli'` → `0`.

### Step 2: Move the tests

Create `internal/install/install_test.go` (`package install`) with the imports the
moved tests need. Cut the tests listed in "Current state" from
`internal/cli/cli_test.go` and paste them in; move `firehoseCommands` and
`writeClaudeSettings`; copy `testConfig` (returning `config.Config`) and
`antigravityFixture`. Remove imports that become unused in `cli_test.go`.

**Verify**: `go vet ./internal/cli ./internal/install` → exit 0;
`go test ./internal/cli ./internal/install` → both `ok`;
test count across both packages == N from Step 0.

### Step 3: Update callers

In `cmd/firehose/main.go`, `internal/daemon/endpoints.go`,
`internal/daemon/otel_forward.go` and the two daemon test files, replace `cli.X` → `install.X`
for every moved identifier (list in "Current state"). Add the `install` import;
remove `cli` where unused. Watch for a local variable named `install` that
would shadow the package (`grep -n '\binstall :=' <file>`); if one exists, import
the package as `firehoseinstall` in that file only.

**Verify**: `go build -o /dev/null ./cmd/firehose && go build -o /dev/null ./cmd/firehosed` → exit 0.

### Step 4: Remove the daemon's last `cli` dependency

`internal/daemon/endpoints.go:170` reads `cli.ExportVersion` (declared in
`internal/cli/cli.go:269` next to `cli.Export`). Check whether `internal/capture`
already declares an export version (`grep -rn 'ExportVersion' internal/capture`).
- If it does, use that in the daemon.
- If it does not, move the constant into `internal/capture` (next to
  `Engine.Export`, in `internal/capture/history.go`) as `ExportVersion`, and make
  `internal/cli/cli.go` reference `capture.ExportVersion` (cli already imports capture).

**Verify**: `go list -f '{{join .Imports "\n"}}' ./internal/daemon | grep -c 'internal/cli'` → `0`.

### Step 5: Docs

- `docs/adapters.md:284-287`: change `internal/cli/doctor.go` → `internal/install/doctor.go`
  and `internal/cli/install.go` → `internal/install/install.go` (keep the `Emit` /
  `internal/cli/cli.go` reference — that stays).
- `CLAUDE.md` / `AGENTS.md` / `CONTRIBUTING.md`: the `internal/cli` bullet becomes
  "testable subcommand implementations (status, emit, ingest, export, privacy, hook forwarding)";
  add `**internal/install** — adapter hook/OTel installers, doctor checks, OTel forward targets.`

**Verify**: `grep -rn 'internal/cli/\(install\|doctor\)\.go' docs CLAUDE.md AGENTS.md CONTRIBUTING.md` → no output.

### Step 6: Full validation

**Verify**: `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`.

## Test plan

No new behavior; the ~38 moved tests continue to pin installer, doctor and
forwarding behavior from their new package. The PASS-count equality check
(Step 0 vs Step 2) guarantees no test was dropped in the move.

## Done criteria

- [ ] `ls internal/cli/install.go internal/cli/doctor.go internal/cli/otelforward.go 2>&1 | grep -c 'No such file'` → `3`
- [ ] `go list -f '{{join .Imports "\n"}}' ./internal/daemon | grep -c 'internal/cli'` → `0`
- [ ] PASS count over `./internal/cli ./internal/install` equals the Step 0 count
- [ ] `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`
- [ ] `git diff --name-only origin/main...HEAD` ⊆ in-scope list (+ plan 004's files if stacked)
- [ ] `plans/README.md` status row updated

## STOP conditions

- Plan 004 has not landed (no `internal/config` package).
- Compiling `internal/install` needs any `cli` identifier other than `Config`,
  `DefaultDaemonAddr`, `mode` (the verified dependency set has changed).
- A test you are moving also calls CLI-side functions (`Emit*`, `Ingest`,
  `Export`, `Status`, `Privacy`, `HookForward`, `RunHookForwardCommand`) — leave
  it in `cli` and report.
- The test count changes.

## Maintenance notes

- `cmd/firehose/main.go` (install subcommand, ~lines 115-165) and
  `internal/daemon/endpoints.go` (`/install/{adapter}`, ~lines 100-160) contain two
  near-identical switches over adapter names. A follow-up could add
  `install.Adapter(name, home, bin, addr, opts)` used by both; deliberately out of
  scope here to keep this a pure move.
- New adapters: installer + doctor check go in `internal/install`; update
  `docs/adapters.md` accordingly.
