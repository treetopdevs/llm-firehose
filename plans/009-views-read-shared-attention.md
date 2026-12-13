# Plan 009: Desktop views read the one shared `/attention` snapshot

> **Executor instructions**: Follow this plan step by step, test first. Run every
> verification command. If a STOP condition occurs, stop and report. `plans/` is
> untracked and never committed; report status in your final message.
>
> **Base**: `origin/main` at `b064a9a`. Runs after plan 008 in the same slice.
>
> **Drift check (run first)**: `git diff --stat b064a9a..HEAD -- apps/tauri-desktop/src/main.ts apps/tauri-desktop/src/ui/attention.ts apps/tauri-desktop/src/ui/ecosystem apps/tauri-desktop/src/ui/replay apps/tauri-desktop/src/ui/loom apps/tauri-desktop/src/ui/fleet/index.ts`
> → empty; `sessions.ts` and `graph/index.ts` may show plan 008's edits only.

## Status

- **Priority**: P2 · **Effort**: M · **Risk**: LOW–MED (data source swap, same payload)
- **Depends on**: plan 008 (same files; run after it) · **Category**: architecture
- **Planned at**: `b064a9a`, 2026-11-26 (backlog B2; decision A16)

## Why this matters

`createAttention` (`src/ui/attention.ts`) owns the Needs-you snapshot and exposes
`read(signal)`: "the next snapshot, from the one request every view shares". Only
Fleet uses it (`src/main.ts:241`, `attention: (signal) => attentionPanel.read(signal)`).
Six other call sites fetch `/attention` themselves, so views poll the daemon
independently (a busy spool answers `/attention` in tens of seconds,
`src/deadlines.ts`) and can disagree with the strip about who needs you:

- `src/ui/sessions.ts:~680` (inside its 5s poll, `attention(signal)`)
- `src/ui/graph/index.ts:~782` (resolver `refresh`), `~1443` (`loadSessions`), `~1451` (`refreshActivity`)
- `src/ui/ecosystem/index.ts:~106`, `src/ui/replay/index.ts:~130`, `src/ui/loom/index.ts:~113`

## Decision (A16, binding)

Inject the reader; do not import the attention panel into views. Each view takes an
optional `readAttention?: (signal?: AbortSignal) => Promise<AttentionSnapshot>`
dependency that **defaults to `api.attention`** (standalone use and existing tests
keep working); `main.ts` passes `(s) => attentionPanel.read(s)` everywhere, as it
already does for Fleet. Sessions keeps its own 5s poll for `/sessions` (out of scope);
only the `/attention` half moves.

**`read(signal)` must honour the signal.** Today, when the stream is connected,
`attentionPanel.read` queues a reader and ignores the signal, so a caller's deadline
(the Sessions poll's `REQUEST_DEADLINE_MS` = 15s, the views' `ctl.signal` aborts) no
longer bounds the wait — only the strip's own `READ_DEADLINE_MS` does. Step 1 of this
plan therefore changes `read` in `src/ui/attention.ts`: an already-aborted signal
rejects at once with an `AbortError`-named `DOMException`; an abort while queued
removes that reader and rejects it the same way; other readers are unaffected. Name
the injected dependency `readAttention` everywhere (a local `attention` would shadow
the API import).

## Steps

### Step 0: Baseline

Same as plan 008 Step 0 (after plan 008's changes): green, or STOP.

### Step 1a: `read` honours its signal (red first)

In the attention panel's tests (`src/ui/attention*.test.ts`), add: connected +
pre-aborted signal → rejects with name `AbortError`; connected + abort while queued →
that reader rejects, a second reader without a signal still resolves on the next
snapshot. Then implement in `read`.

### Step 1b: Tests first (one per view, red)

For each of sessions, graph, ecosystem, replay, loom: a vitest that constructs the
view with an injected `readAttention` spy (and `vi.mock("../api")`-style or existing
fixture setup, matching that view's current tests), triggers the path that fetched
`/attention`, and asserts the spy was called and the module-level `api.attention`
was not. For graph, cover the resolver `refresh` and `refreshActivity` paths.
Add the tests next to each view's existing test file (create `index.test.ts` only
if the view has none; keep it minimal).

### Step 2: Inject

- `src/ui/sessions.ts`: add `attention?` to `WorktreeOptions` (or reuse `inbox` by
  adding an optional `read?(signal?: AbortSignal): Promise<AttentionSnapshot>` to the
  `inbox` type — prefer this: `main.ts` already passes `inbox: attentionPanel`).
  Call `(options.inbox?.read ? (s) => options.inbox!.read!(s) : attention)(signal)` — keep
  `this` binding safe.
- `src/ui/graph/index.ts`: `createWorkspaceGraph`'s options object gains `readAttention?`;
  the three sites call it (`attention(signal)` keeps the signal where one exists).
- `ecosystem`, `replay`, `loom`: add a trailing optional `deps: { readAttention?: ... } = {}`
  parameter; the one site uses `(deps.readAttention ?? attention)(ctl.signal)`.
- `src/main.ts`: pass `(s) => attentionPanel.read(s)` to the graph (`:172`),
  ecosystem (`:228`), loom and replay (`:288-289`). `attentionPanel` is defined at `:142`,
  before all of them; confirm, else STOP.

### Step 3: Verify

`grep -rnE "\battention\((ctl\.)?signal\)|await attention\(\)" apps/tauri-desktop/src --include='*.ts' | grep -v '\.test\.'`
→ only `src/ui/attention.ts` (the owner) and the `?? attention` default fallbacks. Full `pnpm -C apps/tauri-desktop test` + `build` green.

## Scope

In: the six view files above, `src/main.ts`, `src/ui/attention.ts` (`read` honouring
its signal, Step 1a), and test files. Out: Fleet (already shared), the strip's own
refresh cadence, Sessions' `/sessions` poll, Go code, API shapes.

## Done criteria

- [ ] Every listed site reads through an injected reader defaulting to `api.attention`
- [ ] `main.ts` wires all of them to `attentionPanel.read`
- [ ] One injection test per view; full test + build green

## STOP conditions

- `attentionPanel.read` would be called before `attentionPanel` exists in `main.ts`.
- A view needs the snapshot synchronously (no Promise) — report, don't restructure.
- Existing tests rely on the view calling `api.attention` directly and can't be kept
  green by the default fallback.
