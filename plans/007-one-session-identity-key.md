# Plan 007: Build every desktop session-identity key with one `sessionRefKey` helper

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
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- apps/tauri-desktop/src/scope.ts apps/tauri-desktop/src/session-directory.ts apps/tauri-desktop/src/ui/sessions.ts apps/tauri-desktop/src/ui/attention.ts apps/tauri-desktop/src/ui/graph apps/tauri-desktop/src/ui/project/index.ts apps/tauri-desktop/src/ui/strata/index.ts apps/tauri-desktop/src/ui/airspace/shared-files.ts apps/tauri-desktop/src/ui/events/model.ts apps/tauri-desktop/src/ui/handoffs/index.ts`
> Then re-run the site inventory in Step 0; if it lists sites not in this plan, or misses listed ones, STOP.

## Status

- **Priority**: P2
- **Effort**: S
- **Risk**: LOW (string format must stay byte-identical)
- **Depends on**: none
- **Category**: tech-debt
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

A session is identified by **(source, native session id)**: two agents can
reuse the same native id. The daemon's frozen API keys associations as
"source + NUL + native session ID" (`docs/contracts.md`, *Graph snapshots add
`attention_associations`*). The desktop builds that key by hand with a template
literal at ~21 sites in 11 files, with small variations (`source ?? ""` in one
place, bare `source` elsewhere), and one site decodes it again by slicing at the
NUL (`src/ui/graph/index.ts:774`). A typo or a swapped order at any site silently
breaks a join between views. This plan adds one exported helper next to the
existing `SessionRef`/`sameSession` identity helpers in `src/scope.ts` and routes
those sites through it, without changing any produced string.

## Current state

- `apps/tauri-desktop/src/scope.ts:23-26, 94-98` — the identity type and equality:
  ```ts
  export interface SessionRef {
    readonly id: string;
    readonly source?: string;
  }
  /** Identity is (id, source); an absent source is distinct from an explicit one. */
  export function sameSession(a?: SessionRef, b?: SessionRef): boolean { ... }
  ```
  `scope.ts` has only type imports (`./api`, `./ui/workspace/model`), so importing it
  from other modules creates no runtime cycle.
- Sites that build the **session-identity** key `` `${source}\0${id}` `` (replace these):
  - `src/session-directory.ts:20` — `const keyOf = (source: string, id: string) => \`${source}\0${id}\`;`
  - `src/ui/sessions.ts:104` — `const sessionKey = (source: string | undefined, id: string): string => \`${source ?? ""}\0${id}\`;` (used ~14 times in that file)
  - `src/ui/sessions.ts:578` — the non-`wt` branch: `` `${n.getAttribute("data-source") ?? ""}\0${n.getAttribute("data-id") ?? ""}` ``
  - `src/ui/attention.ts:182` — `const keyOf = (s: AttentionSession) => \`${s.source}\0${s.id}\`;`
  - `src/ui/graph/model.ts:208` — `` `${e.source}\0${e.session_id}` === f.session ``
  - `src/ui/graph/inspector.ts:366` — `"data-session": \`${a.source}\0${a.id}\``
  - `src/ui/graph/index.ts:194, 202, 275, 304, 466, 762, 775`
  - `src/ui/project/index.ts:222` — `const memberKey = (source: string, id: string): string => \`${source}\0${id}\`;`
  - `src/ui/strata/index.ts:72`
  - `src/ui/airspace/shared-files.ts:58, 69`
  - `src/ui/events/model.ts:90` — `return e.session_id ? \`${e.source}\0${e.session_id}\` : "";` (keep the `""` branch)
  - `src/ui/handoffs/index.ts:22` (two occurrences), `:25`
- **Look-alike keys that are NOT session identity — do not touch:**
  `src/state.ts:41` (call key), `src/ui/sessions.ts:289, 302, 578` `wt\0…` worktree keys,
  `src/ui/workspace/model.ts:47, 79, 87` (cell keys), `src/ui/activity/*` (path/group keys),
  `src/ui/graph/inspector.ts:139`, `src/ui/lanes/model.ts:61`,
  `src/ui/project/index.ts:188, 478, 522`.
- **Different-format session keys that stay as they are** (internal only, not
  compared with the above): `src/ui/session/context.ts` `export function sessionKey(ref)`
  returns `` `${ref.id}\u0000${ref.source ?? ""}` `` (id first; used by `src/ui/loops/index.ts`),
  and `src/ui/dwell/model.ts:95` `sessionKey` returns `JSON.stringify([s.source, s.id])`.
- Persisted keys: snoozes in `src/ui/attention-preferences.ts` are keyed by
  `episodeKey(...)`, not by these session keys — nothing here is stored in localStorage.
- Decoding site that depends on the source-first order:
  `src/ui/graph/index.ts:774` — `k.slice(k.indexOf("\0") + 1)` extracts the id.
- Tests: `src/scope.test.ts` (vitest, `describe(...)` blocks with `test(...)`).

## Commands you will need

| Purpose | Command | Expected |
|---|---|---|
| Install deps (once) | `pnpm -C apps/tauri-desktop install` | exit 0 |
| Unit test (scope) | `pnpm -C apps/tauri-desktop exec vitest run src/scope.test.ts` | all pass |
| Full tests | `pnpm -C apps/tauri-desktop test` | all pass |
| Typecheck + build | `pnpm -C apps/tauri-desktop build` | exit 0 |

If `pnpm`/`node` misbehave in a non-interactive shell (an nvm shim can shadow
them), prefix with `PATH=$HOME/.nvm/versions/node/v24.2.0/bin:$PATH` (or, per
`CLAUDE.md`, `PATH=/opt/homebrew/opt/node/bin:$PATH`). Some vitest suites have
wall-clock thresholds that can fail under machine load; if a timing assertion
fails, re-run once before treating it as real, and never relax a threshold.

## Scope

**In scope**: `src/scope.ts`, `src/scope.test.ts`, and the files in the
"replace these" list above (all under `apps/tauri-desktop/`).

**Out of scope**: everything in the two "do not touch / stay as they are" lists;
any Go code; any change to a produced key string, DOM attribute value or CSS.

## Git workflow

- Branch: `refactor/session-ref-key` from `origin/main`.
- Commit style (matches `git log`, e.g. `fix(desktop): …`): `refactor(desktop): build session identity keys with one helper`.
- Do NOT push or open a PR unless instructed.

## Steps

### Step 0a: Baseline

Run `pnpm -C apps/tauri-desktop install` then `pnpm -C apps/tauri-desktop test` and `pnpm -C apps/tauri-desktop build` on the untouched branch. If either is red (after one re-run for a wall-clock timing assertion — never relax a threshold), STOP and report; do not start on a red baseline.

### Step 0: Inventory

Run from `apps/tauri-desktop`:
`grep -rnE '\$\{[^}]*source[^}]*\}\\0\$\{' src --include='*.ts' | grep -v '\.test\.ts'`
and `grep -n 'data-source.*\\0' src/ui/sessions.ts`.
**Verify**: at `bee090a` the first grep prints exactly 21 lines: every "replace these"
site **except** `src/ui/graph/index.ts:466` (its variable is named `src`, so the
regex misses it — replace it anyway), **plus** two lines that must NOT be changed:
`src/ui/project/index.ts:478` (a three-part `data-key` bead key) and
`src/ui/events/model.ts:17` (a doc comment). If the output differs, STOP.

### Step 1: Helper + test

In `src/scope.ts`, right after `sameSession`, add:

```ts
/**
 * The string form of a session identity, `source NUL id`, as the daemon keys
 * associations (docs/contracts.md). An absent source becomes "".
 * Do not change the order: callers decode the id after the first NUL.
 */
export function sessionRefKey(source: string | undefined, id: string): string {
  return `${source ?? ""}\u0000${id}`;
}
```

In `src/scope.test.ts` add a `describe('sessionRefKey', …)` with:
- `sessionRefKey("codex", "s1") === "codex\u0000s1"`
- `sessionRefKey(undefined, "s1") === "\u0000s1"`
- `sessionRefKey("a", "b") !== sessionRefKey("b", "a")`
- the id after the first NUL round-trips: `k.slice(k.indexOf("\0") + 1) === "id\u0000x"` for `sessionRefKey("src", "id\u0000x")`.

**Verify**: `pnpm -C apps/tauri-desktop exec vitest run src/scope.test.ts` → all pass.

### Step 2: Replace the sites

Import `{ sessionRefKey }` from the right relative path (`./scope` from `src/`,
`../../scope` from `src/ui/<view>/`, `../scope` from `src/ui/*.ts`). Replace each
listed literal with `sessionRefKey(<source expr>, <id expr>)`, keeping the same
expressions (e.g. `sessionRefKey(e.source, e.session_id)`). For `sessions.ts`,
delete the local `sessionKey` and rename its uses to `sessionRefKey` (same
argument order). For `session-directory.ts`, `attention.ts`, `project/index.ts`,
you may keep the local name as a one-line wrapper or inline the call — prefer
inlining. In `sessions.ts:578` keep the `?? ""` on both attribute reads.

Every replaced site's source expression must be typed `string` (or `string |
undefined` only in `sessions.ts`). If `tsc` shows a site where `source` can be
`undefined` and the old code would have produced the text `"undefined"`, STOP.

**Verify**: Step 0's first grep → exactly 2 lines (`project/index.ts` data-key bead and the `events/model.ts` doc comment);
`grep -n 'session = `\${src}' src/ui/graph/index.ts` → no output;
`pnpm -C apps/tauri-desktop build` → exit 0;
`pnpm -C apps/tauri-desktop test` → all pass.

## Test plan

- New `sessionRefKey` unit tests in `src/scope.test.ts` (format, absent source,
  order sensitivity, NUL decoding).
- Regression net: existing view tests that compare keys and DOM attributes,
  especially `src/ui/sessions.test.ts`, `src/ui/sessions.worktrees.test.ts`
  (source-qualified joins with same native id), `src/ui/graph/*.test.ts`,
  `src/ui/handoffs/index.test.ts`, `src/ui/strata/index.test.ts`.

## Done criteria

- [ ] `grep -rnE '\$\{[^}]*source[^}]*\}\\0\$\{' apps/tauri-desktop/src --include='*.ts' | grep -v '\.test\.ts' | grep -v 'data-key' | grep -v 'the same form the timeline session filter uses'` → no output
- [ ] `grep -rn 'sessionRefKey' apps/tauri-desktop/src --include='*.ts' | grep -v test | wc -l` ≥ 12
- [ ] `pnpm -C apps/tauri-desktop build` exit 0; `pnpm -C apps/tauri-desktop test` all pass
- [ ] `git diff --name-only origin/main...HEAD` ⊆ in-scope list
- [ ] `plans/README.md` status row updated

## STOP conditions

- Step 0 finds session-identity literals not listed here (report them; don't widen scope silently), or a listed one is gone.
- Any existing test fails after Step 2 (a produced string changed).
- A replacement would change a site from bare `source` to `source ?? ""` where the
  value can be `undefined` at runtime.
- You are tempted to also unify `session/context.ts` or `dwell/model.ts` keys —
  don't; report instead (their formats differ and need their own review).

## Maintenance notes

- New code that needs a session map key must call `sessionRefKey`; reviewers
  should reject new `` `${…source…}\0${…}` `` literals.
- Follow-ups deliberately deferred: (a) unify `session/context.ts`'s id-first key
  and `dwell/model.ts`'s JSON key onto `sessionRefKey` (internal, but each needs
  its tests checked); (b) add `sessionRefKey` use to `vocabulary.test.ts`-style
  guard tests if the literal pattern reappears.
