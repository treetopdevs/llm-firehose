# Plan 003: Read the active Capture Policy from the engine, not from daemon-local copies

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
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- internal/capture/engine.go internal/privacy/privacy.go internal/daemon/daemon.go internal/daemon/worktrees.go internal/daemon/workspace_graph.go internal/host/daemon.go internal/cli/cli.go`
> On any change, compare the "Current state" excerpts with live code; a mismatch is a STOP condition.

## Status

- **Priority**: P1
- **Effort**: S
- **Risk**: LOW
- **Depends on**: none. If plan 004 (config package) has already landed, `internal/cli/cli.go`'s `mode()` will have moved to `internal/config`; apply Step 2's change there instead.
- **Category**: tech-debt
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

`CONTEXT.md` defines the **Capture Policy** as "the active local privacy rule";
`docs/architecture/capture-engine.md` says "The Capture Engine owns the active
in-memory Capture Policy". In code, the engine can be *set* (`SetPolicy`) but not
*read*, so the daemon keeps its own copy in `s.cfg.PrivacyMode` and decides
mode-dependent output (worktree IDs, graph IDs, activity availability) from that
copy. The "parse the mode string, fall back to balanced" step is also written
four times. If a future change updates one copy and not the other, `/worktrees`,
`/workspace-graph/*` and activity responses would disagree with what Admission
actually applied. This plan adds `Engine.Policy()`, one parse helper, and makes
the daemon read the engine.

## Current state

- `internal/capture/engine.go:158-169`:
  ```go
  // SetPolicy atomically changes the active Capture Policy for later Admissions.
  func (e *Engine) SetPolicy(policy privacy.Mode) {
  	e.policyMu.Lock()
  	e.policy = policy
  	e.policyMu.Unlock()
  }

  func (e *Engine) activePolicy() privacy.Mode {
  	e.policyMu.RLock()
  	defer e.policyMu.RUnlock()
  	return e.policy
  }
  ```
- `internal/privacy/privacy.go:28-35` — `ParseMode(s string) (Mode, error)`; errors on unknown strings.
- Parse-or-balanced duplicates:
  - `internal/host/daemon.go:27-30` (`NewEngineWithSources`)
  - `internal/daemon/daemon.go:55-58` (`New`)
  - `internal/daemon/worktrees.go:92-98`:
    ```go
    func (s *Server) currentPrivacyMode() privacy.Mode {
    	mode, err := privacy.ParseMode(s.config().PrivacyMode)
    	if err != nil {
    		return privacy.ModeBalanced
    	}
    	return mode
    }
    ```
  - `internal/cli/cli.go:90-96` (`func (c Config) mode() privacy.Mode`)
- Daemon reads of its own copy: `currentPrivacyMode()` callers at
  `worktrees.go:276`, `worktrees.go:425`, `workspace_graph.go:281`; and a direct
  string compare at `internal/daemon/workspace_graph.go:574-576`:
  ```go
  s.mu.RLock()
  minimal := s.cfg.PrivacyMode == string(privacy.ModeMinimal)
  s.mu.RUnlock()
  ```
- `internal/daemon/daemon.go:279-285` (inside `handleConfigUpdate`, under `s.mu`):
  ```go
  s.cfg.PrivacyMode = merged.PrivacyMode
  if patch.PrivacyMode != "" {
  	mode, _ := privacy.ParseMode(patch.PrivacyMode)
  	s.setPolicy(mode)
  	s.graph.service.SetPrivacy(mode)
  }
  ```
  `s.setPolicy` is a field defaulting to `engine.SetPolicy`; one test replaces it:
  `internal/daemon/workspace_graph_test.go:194` (`s.setPolicy = func(privacy.Mode) { close(changed) }`) —
  that test only asserts ordering and labels, which are raw in every mode.
- `s.cfg.PrivacyMode` must **keep** being updated: `/config` returns it (`handleConfig`).

## Commands you will need

| Purpose | Command | Expected |
|---|---|---|
| Format | `gofmt -l .` | no output |
| Vet | `go vet ./...` | exit 0 |
| Capture tests | `go test ./internal/capture` | `ok` (~10 s) |
| Daemon tests | `go test ./internal/daemon` | `ok` (~75 s) |
| Full suite | `go test ./...` | all `ok` |

## Scope

**In scope**: `internal/capture/engine.go`, `internal/capture/capture_test.go` (it already holds `TestSetPolicyAppliesAtomicallyToLaterAdmissions` at line 90 — add the new test next to it and copy its engine construction), `internal/privacy/privacy.go`, `internal/privacy/privacy_test.go`, `internal/daemon/daemon.go`, `internal/daemon/worktrees.go`, `internal/daemon/workspace_graph.go`, `internal/host/daemon.go`, `internal/cli/cli.go`.

**Out of scope**:
- `handleConfigUpdate`'s validation (`privacy.ParseMode` at `daemon.go:249` must still reject bad input with 400 — do not replace it with the fallback helper).
- `internal/cli/privacy.go:29` (user-facing command must keep erroring on bad input).
- `capture.New`/`admission.go` validation (`engine.go:94`, `admission.go:56`) — they must keep rejecting bad modes.
- The `workspacegraph.Service`'s own mode copy (`SetPrivacy`) — keeping it in lockstep is unchanged here; see Maintenance notes.

## Git workflow

- Branch: `refactor/engine-policy-read` from `origin/main`.
- Commit style: `refactor(capture): expose the active policy and read it in the daemon`.
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: `Engine.Policy()` (test first)

Add `TestPolicyReflectsActiveCapturePolicy` to `internal/capture/capture_test.go`:
construct an engine the same way `TestSetPolicyAppliesAtomicallyToLaterAdmissions`
does (with `Policy: privacy.ModeBalanced`), assert
`e.Policy() == privacy.ModeBalanced`, call `e.SetPolicy(privacy.ModeFull)`,
assert `e.Policy() == privacy.ModeFull`.

Then rename `activePolicy` to exported `Policy` with doc comment
`// Policy returns the active Capture Policy.` and update its internal callers
(`grep -n activePolicy internal/capture/*.go`).

**Verify**: `go test ./internal/capture` → `ok`; `grep -rn activePolicy internal/` → no output.

### Step 2: One parse-with-default helper

In `internal/privacy/privacy.go` add:

```go
// ModeOrDefault parses s, returning ModeBalanced (the default mode) when s is
// empty or unknown. Use it where a stored config value must not stop a host;
// validate user input with ParseMode instead.
func ModeOrDefault(s string) Mode {
	if m, err := ParseMode(s); err == nil {
		return m
	}
	return ModeBalanced
}
```

Test in `privacy_test.go`: `ModeOrDefault("full") == ModeFull`, `("") == ModeBalanced`, `("bogus") == ModeBalanced`.

Replace the four duplicates with it: `host/daemon.go:27-30`, `daemon/daemon.go:55-58`,
`cli/cli.go` `mode()` body (keep the method, body becomes `return privacy.ModeOrDefault(c.PrivacyMode)`).

**Verify**: `go test ./internal/privacy ./internal/host ./internal/cli` → `ok`.

### Step 3: Daemon reads the engine

- `internal/daemon/worktrees.go`: change `currentPrivacyMode` body to `return s.engine.Policy()`.
- `internal/daemon/workspace_graph.go:574-576`: replace the three lines with
  `minimal := s.currentPrivacyMode() == privacy.ModeMinimal`.
- `internal/daemon/daemon.go` `New`: initialise the graph service from the engine:
  `graph: graphHost{service: workspacegraph.New(engine.Policy())}` and delete the
  now-unused local `mode` parse.
- Leave `handleConfigUpdate` as it is (it still writes `s.cfg.PrivacyMode`, then
  calls `s.setPolicy(mode)` and `s.graph.service.SetPrivacy(mode)` under `s.mu`).

**Verify**: `grep -n 'cfg.PrivacyMode' internal/daemon/*.go | grep -v _test` →
only the assignment in `handleConfigUpdate` (`s.cfg.PrivacyMode = merged.PrivacyMode`)
and reads of `patch.PrivacyMode`/`merged.PrivacyMode`, no comparisons;
`go test ./internal/daemon` → `ok`.

### Step 4: Full validation

**Verify**: `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`.

## Test plan

- New: engine `Policy()` reflects construction and `SetPolicy`.
- New: `ModeOrDefault` table test (3 cases).
- Regression net: existing daemon tests that run under several modes
  (`TestWorktreesMergeAcrossPrivacyModes` in `worktrees_test.go:364`,
  `TestPrivacyChangeWaitsForInFlightGraphResponse` in `workspace_graph_test.go:180`,
  activity tests in `activity_test.go` that set `cfg.PrivacyMode`). In those tests the
  engine is built from the same `cfg` (`testEngine(t, cfg)`), so engine and config agree.

## Done criteria

- [ ] `grep -rn 'activePolicy' internal/` → no output
- [ ] `grep -rn 'privacy.ParseMode' internal cmd | grep -v _test` lists only: `capture/engine.go`, `capture/admission.go`, `daemon/daemon.go` (the `handleConfigUpdate` validation and the `mode, _ :=` line after it), `cli/cli.go` `SaveConfig` validation, `cli/privacy.go`, and `privacy.go` itself
- [ ] `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`
- [ ] `git diff --name-only origin/main...HEAD` ⊆ in-scope list
- [ ] `plans/README.md` status row updated

## STOP conditions

- A daemon test fails because it constructs the engine with a different mode from
  `cfg` and relied on the daemon trusting `cfg` (report the test name; don't edit it).
- `TestPrivacyChangeWaitsForInFlightGraphResponse` fails — its stubbed `setPolicy`
  means the engine's mode no longer changes in that test; report rather than
  restructure the test.
- You find any non-test code outside the listed files that compares
  `PrivacyMode` strings to decide output.

## Maintenance notes

- After this, the engine is the single runtime truth for the policy; the
  `workspacegraph.Service` still keeps a copy (`SetPrivacy`, with an epoch that
  invalidates snapshots). A follow-up could have the daemon pass
  `engine.Policy()` per request instead, but `SetPrivacy`'s cache invalidation
  must be preserved — out of scope here.
- Reviewers: check no new code reads `s.cfg.PrivacyMode` to decide output.
