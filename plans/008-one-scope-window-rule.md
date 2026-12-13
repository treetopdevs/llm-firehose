# Plan 008: One Scope-window rule for the Sessions list and the Graph

> **Executor instructions**: Follow this plan step by step, test first. Run every
> verification command and confirm the expected result before moving on. If a
> STOP condition occurs, stop and report; do not improvise. `plans/` is untracked
> and must never be committed; report your status in your final message.
>
> **Base**: `origin/main` at `b064a9a` (after PRs #98–#100).
>
> **Drift check (run first)**: `git diff --stat b064a9a..HEAD -- apps/tauri-desktop/src/scope.ts apps/tauri-desktop/src/ui/sessions.ts apps/tauri-desktop/src/ui/graph/index.ts` → empty.

## Status

- **Priority**: P2 · **Effort**: S · **Risk**: LOW (two small, logged behavior changes)
- **Depends on**: none · **Category**: tech-debt / domain rule
- **Planned at**: `b064a9a`, 2026-11-26 (audit finding 8; decision A15 in `plans/decisions.html`)

## Why this matters

The shared Scope window (`src/scope.ts`) is one domain concept, but two views
turn it into a time range with their own code, and they disagree:

- `src/ui/sessions.ts:66` `overlapsRange`: plain Live → no range; Live with a
  chosen span → `{from: now - span, to: now}`; unreadable times → **kept**.
- `src/ui/graph/index.ts:255` `windowRange` + `:262` `inWindow`: plain Live →
  `{from: now - liveSpanOf(sc)}` (the 7-day default, open-ended); unreadable
  times → **dropped**.

## Decision (A15, binding)

1. **Span under plain Live stays per altitude, as the `scope.ts` header note
   already says**: Project-altitude views (the Graph) apply the default 7-day
   span; other views (the Sessions list, like Fleet Lanes) apply a span only
   when the user chose one. This is a parameter of one helper, not two rules.
2. **Live ranges are open-ended** (`to` undefined), so a fresh arrival or a
   slightly-ahead clock still counts. (Sessions changes: it used `to: now`.)
3. **Unreadable times are kept everywhere**: unknown is not out of range
   (MS-10 draws unknown as unknown). (Graph changes: it dropped them.)

## Steps

### Step 0: Baseline

`PATH=$HOME/.nvm/versions/node/v24.2.0/bin:$PATH pnpm -C apps/tauri-desktop install && pnpm -C apps/tauri-desktop test && pnpm -C apps/tauri-desktop build`
→ green (re-run a wall-clock timing failure once in isolation; never relax a threshold). Red baseline → STOP.

### Step 1: Helpers + tests (red first)

In `src/scope.ts`, next to `liveSpanOf`, add and export:

```ts
/** A time range in epoch ms; a missing bound is open. */
export interface TimeRange { readonly from?: number; readonly to?: number }

/**
 * The range a view applies under the shared window. A chosen range is closed.
 * Live is open-ended and looks back the chosen span; with no chosen span it looks
 * back the default span only when the view asks for it (Project altitude), else
 * it has no range at all (undefined: everything is in).
 */
export function scopeRange(sc: Pick<Scope, 'window' | 'liveSpanMs'>, now: number, opts: { defaultSpan: boolean }): TimeRange | undefined

/** Whether [first, last] touches the range. An unreadable (NaN) time is kept: unknown is not out of range. */
export function touchesRange(first: number, last: number, range: TimeRange | undefined): boolean
```

`scopeRange`: window object → `{from, to}`; `'live'` with `validSpan(liveSpanMs)` →
`{from: now - liveSpanMs}`; `'live'` without → `opts.defaultSpan ? {from: now - DEFAULT_LIVE_SPAN_MS} : undefined`.
`touchesRange`: `!range` → true; either time NaN → true; else
`(range.from === undefined || last >= range.from) && (range.to === undefined || first <= range.to)`.

Tests in `src/scope.test.ts` (`describe('scopeRange')`, `describe('touchesRange')`):
closed window; Live + span (open `to`); plain Live with and without `defaultSpan`;
an invalid `liveSpanMs` falls back like absent; overlap at both edges (inclusive);
entirely before / after; NaN first, NaN last → true; `undefined` range → true.

### Step 2: Route the two views

- `src/ui/sessions.ts`: delete `overlapsRange`; at its call site (~`:717`) use
  `touchesRange(Date.parse(s.first_time), Date.parse(s.last_time), scopeRange(sc, now, { defaultSpan: false }))`.
  Compute the range once outside the `.filter` if convenient.
- `src/ui/graph/index.ts`: `windowRange()` becomes
  `hosted ? scopeRange(store.get(), nowMs(), { defaultSpan: true }) : undefined`
  (keep its other callers at ~`:160`, `:332`, `:1119` working — same `{from?, to?}` shape);
  `inWindow(s, range)` parses the same time expression as today and returns `touchesRange(t, t, range)`.
- Update the `scope.ts` header note on `liveSpanMs` to name the Sessions list
  with Fleet Lanes ("only when set") and say both go through `scopeRange`.

### Step 3: Pin the two behavior changes

- Sessions test (`src/ui/sessions*.test.ts`, follow existing fixtures): under Live
  with a chosen span, a session whose `first_time` is slightly after `now` is listed.
- Graph test (`src/ui/graph/*.test.ts`, hosted mode, follow existing fixtures):
  an attention session with no readable last time is counted/kept, not dropped.
  If no existing graph test can reach `inWindow` without large new scaffolding,
  rely on the `touchesRange` NaN unit test and say so in notes.

**Verify**: `grep -n "overlapsRange" -r apps/tauri-desktop/src` → nothing;
`grep -n "liveSpanOf(sc)" apps/tauri-desktop/src/ui/graph/index.ts` → only the label line (~`:1126`);
full test + build green.

## Scope

In: `src/scope.ts`, `src/scope.test.ts`, `src/ui/sessions.ts`, `src/ui/graph/index.ts`, and their test files.
Out: `src/ui/session/context.ts` (session-local by design), Fleet Lanes, any Go code, CSS, copy.

## Done criteria

- [ ] One `scopeRange` + `touchesRange` in `scope.ts`, unit-tested
- [ ] Sessions and Graph use them; old helpers' logic gone
- [ ] Behavior changes 2 and 3 pinned by tests (or the documented fallback)
- [ ] `pnpm -C apps/tauri-desktop test` and `build` green

## STOP conditions

- A view not listed here turns `scope.window` into a *session or attention filter
  range* itself. Known, checked and **out of scope** (they are not that filter):
  `main.ts:419` and `transport.ts:48,157` (the range control's span and live flag),
  `sessions.ts:~431` (`scopeEvents` for a session's own events; window-only by design),
  `activity/index.ts:211,228,629` (cache key, live flag, key handling),
  `graph/index.ts:~1125` (the "Following live · last 7d" label; keep `liveSpanOf` there).
  Any other hit: report it; don't widen scope.
- An existing test asserts the old Sessions `to: now` or Graph drop-unknown behavior:
  report it with the test name before changing it.
