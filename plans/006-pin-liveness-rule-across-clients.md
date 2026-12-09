# Plan 006: Pin the session-liveness rule to one shared case table used by the Go TUI and the desktop app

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
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- internal/tui/derive.go internal/tui/tui.go apps/tauri-desktop/src/spark.ts apps/tauri-desktop/src/spark.test.ts`
> On any change, compare the excerpts below against live code; a mismatch is a STOP condition.

## Status

- **Priority**: P2
- **Effort**: S
- **Risk**: LOW (tests and one JSON fixture; no production code change)
- **Depends on**: none
- **Category**: tests
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

"Is this session still alive / still needs you?" is a domain rule
(`CONTEXT.md`: *Attention Airspace* — "quiet and stale observations never prove
process status"). The rule (needs-input trusted for 24 h, working for 30 min,
anything else for 10 min; the engine's `since` counts only for asserted states)
is implemented twice, once in Go for the TUI and once in TypeScript for the
desktop, kept in sync only by comments. They have already drifted in one edge
case (missing last-activity time on an idle session). The repo already has a
precedent for pinning a Go rule and its TS mirror to one shared fixture (Error
Signatures: `internal/capture/testdata/fixture.errsig.json` ⇄
`apps/tauri-desktop/src/ui/score/fixture.errsig.json`). This plan does the same
for liveness, and records the existing divergence explicitly instead of hiding it.
It does **not** change either implementation — deciding the divergent case is a
maintainer decision (see Maintenance notes).

## Current state

- Go, `internal/tui/derive.go:27-31` and `:274-303`:
  ```go
  needsStaleAfter   = 24 * time.Hour
  workingStaleAfter = laneMaxOpenSpan   // 30 * time.Minute (line 26)
  // bandWindow = 10 * time.Minute (line 20)

  func attentionFresh(state string, last, since, now time.Time) bool {
  	ref := last
  	if since.After(ref) && (state == stateNeedsInput || state == stateWorking) {
  		ref = since
  	}
  	return stateFresh(state, ref, now)
  }

  func stateFresh(state string, ref, now time.Time) bool {
  	if ref.IsZero() {
  		return false
  	}
  	age := now.Sub(ref)
  	switch state {
  	case stateNeedsInput:
  		return age <= needsStaleAfter
  	case stateWorking:
  		return age <= workingStaleAfter
  	default:
  		return age <= bandWindow
  	}
  }
  ```
  State constants: `stateNeedsInput = "needs_input"` (`tui.go:17`),
  `stateWorking = "working"`, `stateIdle = "idle"`, `stateDone = "done"` (`derive.go:43-45`).
  Test package is `package tui` (internal tests, e.g. `derive_test.go`).
- TypeScript, `apps/tauri-desktop/src/spark.ts:10-45`:
  ```ts
  export const LIVE_WINDOW_MS = 10 * 60_000;
  export const NEEDS_STALE_MS = 24 * 3_600_000;
  export const WORKING_STALE_MS = 30 * 60_000;

  export function stateFresh(state: string | undefined, lastAtMs: number, nowMs: number): boolean {
    if (!Number.isFinite(lastAtMs)) return false;
    const age = nowMs - lastAtMs;
    switch (state) {
      case "needs_input": return age <= NEEDS_STALE_MS;
      case "working":     return age <= WORKING_STALE_MS;
      default:            return age <= LIVE_WINDOW_MS;
    }
  }

  export function lastReported(lastAtMs: number, sinceMs: number, state: string | undefined): number {
    const asserted = state === "needs_input" || state === "working";
    if (!Number.isFinite(lastAtMs)) return sinceMs;
    if (!Number.isFinite(sinceMs) || !asserted) return lastAtMs;
    return Math.max(lastAtMs, sinceMs);
  }
  ```
  The TS equivalent of Go's `attentionFresh(state, last, since, now)` is
  `stateFresh(state, lastReported(lastMs, sinceMs, state), nowMs)` — this exact
  composition is used at `src/ui/workspace/model.ts:43-44` and `src/ui/lanes/model.ts:156`.
- **Known divergence**: with no last time and a `since` on an idle/done session,
  Go returns false (ref stays zero), TS returns `stateFresh(idle, since)` (often
  true). TS pins this on purpose in `src/spark.test.ts:97`:
  `expect(lastReported(NaN, 5000, "idle")).toBe(5000);`
- Precedent to copy: `internal/capture/testdata/README.md` (says the two errsig
  fixture copies are verbatim and must be kept in sync) and the TS side's
  `import errsigFixture from "./fixture.errsig.json";` in
  `src/ui/score/model.test.ts:30` (vitest imports JSON directly; `tsconfig.json`
  excludes `*.test.ts` from `tsc`, so no tsconfig change is needed).

## Commands you will need

| Purpose | Command | Expected |
|---|---|---|
| Go format/vet | `gofmt -l . && go vet ./...` | no output / exit 0 |
| Go test (new) | `go test -run TestLivenessCases -v ./internal/tui` | `--- PASS` lines |
| Go full | `go test ./...` | all `ok` |
| Desktop deps (once) | `pnpm -C apps/tauri-desktop install` | exit 0 |
| Desktop test (new) | `pnpm -C apps/tauri-desktop exec vitest run src/liveness.cases.test.ts` | all pass |
| Desktop full | `pnpm -C apps/tauri-desktop test` | all pass |
| Desktop build | `pnpm -C apps/tauri-desktop build` | exit 0 |

If `pnpm`/`node` misbehave in a non-interactive shell (an nvm shim can shadow
them), prefix commands with `PATH=$HOME/.nvm/versions/node/v24.2.0/bin:$PATH`
(or, per `CLAUDE.md`, `PATH=/opt/homebrew/opt/node/bin:$PATH`). Some vitest suites have
wall-clock thresholds that can fail under machine load; re-run once before treating a
timing failure as real, and never relax a threshold.

## Scope

**In scope** (create only):
- `internal/tui/testdata/liveness_cases.json`
- `apps/tauri-desktop/src/liveness.cases.json` (byte-identical copy)
- `internal/tui/liveness_cases_test.go`
- `apps/tauri-desktop/src/liveness.cases.test.ts`
- `internal/tui/testdata/README.md` (create, or append if it exists)

**Out of scope**:
- `internal/tui/derive.go`, `apps/tauri-desktop/src/spark.ts` and every other
  production file — no behavior change in this plan.
- `src/spark.test.ts` — leave the existing assertions.

## Git workflow

- Branch: `test/liveness-cases` from `origin/main`.
- Commit style: `test: pin the liveness rule in one case table for the TUI and desktop`.
- Do NOT push or open a PR unless instructed.

## Steps

### Step 0: Baseline

Run `pnpm -C apps/tauri-desktop install` then `pnpm -C apps/tauri-desktop test` and `pnpm -C apps/tauri-desktop build` on the untouched branch. If either is red (after one re-run for a wall-clock timing assertion — never relax a threshold), STOP and report; do not start on a red baseline.

### Step 1: Write the case table

Create `internal/tui/testdata/liveness_cases.json`. Format (all times RFC 3339 UTC;
`""` means "absent"):

```json
{
  "now": "2026-07-02T12:00:00Z",
  "cases": [
    {"name": "needs_input 2h ago", "state": "needs_input", "last": "2026-07-02T10:00:00Z", "since": "", "go": true, "ts": true},
    ...
  ]
}
```

Include exactly these cases (`now` = 2026-07-02T12:00:00Z). `go`/`ts` are the
expected results derived from the code above:

| name | state | last | since | go | ts | known_divergence |
|---|---|---|---|---|---|---|
| needs_input fresh | needs_input | 10:00:00 | — | true | true | |
| needs_input stale | needs_input | 2026-07-01T11:00:00Z (25 h) | — | false | false | |
| needs_input revived by since | needs_input | 2026-07-01T11:00:00Z | 11:00:00 | true | true | |
| needs_input exactly 24h | needs_input | 2026-07-01T12:00:00Z | — | true | true | |
| working fresh | working | 11:40:00 | — | true | true | |
| working stale | working | 11:29:00 | — | false | false | |
| working exactly 30m | working | 11:30:00 | — | true | true | |
| working revived by since | working | 11:20:00 | 11:55:00 | true | true | |
| idle fresh | idle | 11:55:00 | — | true | true | |
| idle since ignored | idle | 11:49:00 | 11:59:00 | false | false | |
| done fresh | done | 11:51:00 | — | true | true | |
| empty state uses band window | "" | 11:45:00 | — | false | false | |
| needs_input no last, since only | needs_input | — | 11:00:00 | true | true | |
| working no times | working | — | — | false | false | |
| idle no last, since only | idle | — | 11:59:00 | false | true | "Go ignores since for idle when last is missing; TS falls back to since (spark.test.ts:97)" |

(Times without a date are on 2026-07-02, written in full as `2026-07-02THH:MM:SSZ`.)
Add `"known_divergence": "<text>"` only on the last case; omit the key elsewhere.

Copy it byte-for-byte: `cp internal/tui/testdata/liveness_cases.json apps/tauri-desktop/src/liveness.cases.json`.

**Verify**: `cmp internal/tui/testdata/liveness_cases.json apps/tauri-desktop/src/liveness.cases.json && echo same` → `same`;
`python3 -m json.tool internal/tui/testdata/liveness_cases.json > /dev/null && echo valid` → `valid`.

### Step 2: Go test

Create `internal/tui/liveness_cases_test.go` (`package tui`) with:
- a struct mirroring the JSON; parse `""` as `time.Time{}`;
- `TestLivenessCases`: for each case, `got := attentionFresh(c.State, last, since, now)`;
  fail with the case name if `got != c.Go`;
- `TestLivenessCasesAgreeUnlessDeclared`: for each case, if `c.Go != c.TS` and
  `c.KnownDivergence == ""`, fail ("clients disagree; fix one client or declare the divergence");
- `TestLivenessCasesDesktopCopyIsIdentical`: read both files
  (`filepath.Join("testdata", "liveness_cases.json")` and
  `filepath.Join("..", "..", "apps", "tauri-desktop", "src", "liveness.cases.json")`)
  and `bytes.Equal` them.

**Verify**: `go test -run 'TestLivenessCases' -v ./internal/tui` → 3 `--- PASS`.

### Step 3: TypeScript test

Create `apps/tauri-desktop/src/liveness.cases.test.ts`:

```ts
import { describe, expect, test } from "vitest";
import table from "./liveness.cases.json";
import { lastReported, stateFresh } from "./spark";

const ms = (iso: string): number => (iso === "" ? NaN : Date.parse(iso));

describe("liveness case table shared with internal/tui", () => {
  const now = Date.parse(table.now);
  for (const c of table.cases) {
    test(c.name, () => {
      const state = c.state === "" ? undefined : c.state;
      expect(stateFresh(state, lastReported(ms(c.last), ms(c.since), state), now)).toBe(c.ts);
    });
  }
});
```

**Verify**: `pnpm -C apps/tauri-desktop exec vitest run src/liveness.cases.test.ts` → 15 passed.

### Step 4: Document the pair

In `internal/tui/testdata/README.md` add a short section: `liveness_cases.json`
is copied verbatim to `apps/tauri-desktop/src/liveness.cases.json`;
`TestLivenessCasesDesktopCopyIsIdentical` enforces it; edit the Go copy and `cp`
it; a case where `go` ≠ `ts` must carry `known_divergence`.

### Step 5: Full validation

**Verify**: `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`;
`pnpm -C apps/tauri-desktop test` all pass; `pnpm -C apps/tauri-desktop build` exit 0.

## Test plan

Covered by Steps 2–3: one table, 15 cases including both boundaries (exactly
24 h, exactly 30 min), `since` revival for asserted states, `since` ignored for
idle, empty/unknown state, missing times, and the one declared divergence. The
identical-copy test keeps the two files in step.

## Done criteria

- [ ] `go test -run TestLivenessCases -v ./internal/tui` → 3 `--- PASS`
- [ ] `pnpm -C apps/tauri-desktop exec vitest run src/liveness.cases.test.ts` → 15 passed
- [ ] `cmp` of the two JSON files succeeds
- [ ] `git diff --name-only origin/main...HEAD` ⊆ in-scope list
- [ ] full Go and desktop suites pass
- [ ] `plans/README.md` status row updated

## STOP conditions

- Any case **other than** "idle no last, since only" fails on either side — the
  live code differs from the excerpts; report the case and actual value. Do not
  edit the expected values to match, and do not edit `derive.go`/`spark.ts`.
- The declared divergent case does *not* diverge (both sides agree) — report it;
  someone already reconciled the clients.
- Vitest cannot import JSON from `src/` (unlike `src/ui/score/model.test.ts`).

## Maintenance notes

- **Decision for the maintainer** (deliberately not taken here): should an idle
  session with no last-activity time but a recent `since` count as fresh? Go
  says no (matching the TS comment on `lastReported`: "Idle and done are
  absences, not reports"); TS says yes (pinned by `spark.test.ts:97`). Whichever
  wins, change that client, flip its expected value in the table, remove
  `known_divergence`, and update `spark.test.ts:97` if TS changes.
- Changing a threshold now means editing the table (both copies) — that is the
  point. A later step could move the rule into the capture Projection as an
  additive API field; this table would then become that field's contract test.
