# Plan: keep Codex content out of `summary` in minimal mode

Status: approved and implemented 2026-12-22 as D140. The owner took every recommendation under
"Decisions for the owner": option (c), a recorded exception with no `schema_version` bump, no digest for
error signatures, search queries and error messages included, basenames, labels and warning text kept,
existing history left as is, and caller envelopes left as sent. The sections below describe the code as it
was before the change.

Fixture gaps: no capture holds a failed hook command, `web_search_end` or `stream_error`. The failed
`exec_command` test replaces only `tool_response` in the captured `post_tool_use.json`, `stream_error` and
`turn_aborted` replace only `type` on the inline `error` line, and the `web_search_end` test is a synthetic
probe of the two fields the parser reads.

## Problem and goal

`privacy.Redact` (`internal/privacy/privacy.go`) digests payload values and path identities but never touches
`summary`. The two Codex adapters copy content into it, so `minimal` mode saves it in the spool, live stream and
export.

Goal: in `minimal` only, new events carry no prompt, reply or command text in `summary`. `balanced` and `full` stay
exactly as now.

## What leaks today

Content (to be fixed):

| Where | Summary today |
|---|---|
| `internal/adapters/codexhook/codexhook.go:99` | `prompt: "<80 runes>"` |
| `internal/adapters/codexhook/codexhook.go:180`, `:182` | `started/completed/failed: <command>` |
| `internal/adapters/codex/codex.go:312` | `prompt: "<80 runes>"` |
| `internal/adapters/codex/codex.go:318` | assistant reply, 120 runes |
| `internal/adapters/codex/codex.go:360` | `ran: <command>` |
| `internal/adapters/codex/codex.go:405` | `turn complete: <reply>` |
| `internal/adapters/codex/codex.go:419` | `web search: <query>` |
| `internal/adapters/codex/codex.go:434` | error message, 120 runes |

No local rollout inspected held `exec_command_end`, `web_search_end`, `error` or `stream_error`; the adapter still
parses them. The hook adapter is the live command leak that is certain.

Other text that reaches `summary` in minimal mode:

- Caller text: a valid envelope sent to `firehose ingest` or `POST /events` keeps its `summary`
  (`internal/adapters/generic/generic.go:20-25`, `internal/daemon/daemon.go:375`, `internal/cli/cli.go:178`).
- Go error text, which can include local paths: `internal/adapters/codex/durable.go:170`, `:192`, and the spool parse
  warning `internal/capture/internal/spool/spool.go:1019`. The contract (Spool format) keeps the adapter warning
  shapes.
- File basenames: `claudecode.go:270`, `antigravity.go:221`, `opencode.go:172`, `:181`, `:324`, `codexhook.go:187`,
  `codex.go:388` (all under `internal/adapters/`).
- Source-supplied labels: hook event name (`codexhook.go:151`), notification type (`claudecode.go:172`), error name
  and permission reply (`opencode.go:151`, `:167`), tool names.
- Claude's allowlisted verb suffix (D101), not a value.

No Claude, OpenCode, Antigravity, Claude OTel or procwatch summary carries prompt, reply or command text.

## Options

**(a) Content-free summaries from the Codex adapters in every mode.** Adapters do not know the mode (redaction is the
engine's job). Smallest, but balanced and full lose readable history. Fails the requirement. Reject.

**(b) Admission blanks or replaces summaries in minimal.** Blanking all of them removes Claude's D101 suffix, which
drives worktree marks (`internal/capture/internal/projection/worktrees.go:167`), and leaves empty TUI rows
(`internal/tui/view.go:290` has no fallback). Selective replacement needs a table of source and event names inside
`privacy`, which silently misses new ones. Its one advantage: a table could also cover caller text. Reject.

**(c) The adapter supplies a content-free alternative; only minimal uses it.** Recommended.

- Add `MinimalSummary string` with tag `json:"-"` to `event.Event`. It is never serialized, so no envelope, schema or
  spool field appears (`internal/event/schema_doc_test.go` skips `-`).
- Codex adapters set it beside each content summary. In minimal, `privacy.Redact` stores it as `Summary`. A line is
  supplied rather than the summary dropped, because the TUI has no fallback.
- A daemon started before the upgrade parses `/emit` itself, so it keeps leaking until restarted.
- Safe in transit: push sources send raw payloads to `POST /emit` and are parsed in the admitting process. The durable
  watcher saves cursor and parser state, not events (`internal/durablejsonl/watcher.go:78`), so a replay parses again.
- Limit: an unmarked summary is kept. A new adapter must opt in, so each adapter that copies content needs a test.
  Caller envelopes stay as sent, like the contract's existing "forged summaries accepted" line.

## What minimal users lose (invented text)

| Before | After |
|---|---|
| `prompt: "Add retry to the invoice sync job"` | `user prompt` |
| `I added a three-attempt retry and a test.` | `assistant message` |
| `turn complete: Retry added; tests pass.` | `turn complete` |
| `started: go test ./billing/...` | `started shell tool` |
| `completed: go test ./billing/...` | `completed shell tool` |
| `failed: go test ./billing/...` | `failed shell tool` |
| `ran: git push origin main` | `ran shell tool` |
| `web search: exponential backoff jitter` | `web search` |
| `model overloaded while editing sync.go` | `error` (the record type) |

No worktree mark is invented: summary marks are read only from `claude-code` events
(`internal/capture/internal/projection/worktrees.go:148`).

Effects by consumer, for new minimal events only:

- **Session titles** are the largest loss. The payload prompt is a digest, so the title comes from the `prompt: `
  summary (`internal/capture/internal/projection/title.go:69`). New Codex sessions get no title and fall back to the
  usual unnamed label (sessions list, attention, autopsy).
- **Timeline** (TUI, desktop, Score, graph, replay) and **`last_summary`** show the generic lines. Repeated shell rows
  look alike; grouping does not use summaries (`store.go` and `state.ts` use session, turn, call, phase, tool).
- **Search** by prompt or command words stops matching: TUI filter (`internal/store/store.go:93`), desktop filter,
  graph timeline (`internal/capture/graph_history.go:100`).
- **Autopsy** prompt and reply text are already `digested`; step, error and last event lines lose their excerpts.
- **Attention inbox:** Codex permission summaries are already content-free.
- **Export and live stream** carry what was stored.

## Error signature keys

Key: `source|category|name|class`. With no `payload.error_class`, the class is the normalized summary
(`internal/capture/internal/projection/errsig.go:117-122`). Codex sets no `error_class`, so today `key`, `class` and
`sample` can hold command or message text.

- Failed hook shell tool: `codex|shell|PostToolUse|failed: go test ./billing/...` becomes
  `codex|shell|PostToolUse|failed shell tool`. In minimal mode, failed Codex shell events that carried a command collapse
  into one signature per hook event name. Counts and recurrence then mean "a shell tool failed", not "this command failed again".
- Rollout error: `codex|error|stream_error|<message>` becomes `codex|error|stream_error|stream_error`.
- `patch failed` and all balanced and full keys do not change.
- `internal/capture` autopsy and `apps/tauri-desktop/src/ui/score/model.ts:65-73` use the same rule; neither needs a
  change.

The new key is stable across rebuilds. To keep failures apart, `Redact` could set `payload.error_class` to a digest of
the dropped summary when the event is an error and has none. That adds a payload value, so it is decision 3. It must
not be done in the adapter, which would change balanced and full keys.

## Old and new history

Leave existing history as is. The spool is append-only and canonical, and a mode change has never rewritten it. So:

- Old minimal events still hold content in the spool, exports, titles and samples.
- Signatures built from command or message text stay separate from new ones; recurrence is not joined across the change.
- A session spanning the change keeps the title from its old prompt.
- Keep the `prompt: ` title fallback for old history.

The release note should say this plainly. A user who wants old text gone deletes those day files; Firehose offers no
scrub.

## `schema_version`: bump or recorded exception?

**For a bump.** The contract table says `summary` is "kept", and privacy semantics are frozen. D101 says blanking the
Claude suffix "would be a privacy-semantics change needing a `schema_version` bump and a dual reader". Treating this
change differently weakens that rule.

**For an exception.** No field is added, removed, renamed or retyped, and `summary` still means a human-readable line.
A version 2 reader would have nothing to do differently, while clients would report an incompatibility. Retention only
gets narrower; D134 was excepted while widening it, and the `Host` rule was excepted too. D101 weighed a fixed label
that disclosed nothing; here the text is the content `minimal` is meant to digest.

**Recommendation:** recorded exception, owner-approved, with a new decision number assigned at approval. It must say
that it departs from the D101 sentence.

## Contract text to add

In the Privacy modes table, change `summary` in the Metadata column header to `summary (see below)`. Replace the
sentence "`summary` is not redacted in any mode, so `minimal` also persists ..." with "`minimal` persists the Claude
Code lifecycle verb suffix (`ran shell tool: git commit`)." and keep the rest of D101. Then add:

> In `minimal`, a source adapter that builds `summary` from prompt, reply, command, search query or error message text
> supplies a content-free line, and Capture stores that line instead. `balanced` and `full` keep the excerpt.
> Summaries are otherwise not redacted: file basenames, source labels, capture warning text and summaries supplied by
> an `ingest` or `POST /events` caller are stored as received.
>
> Decision number and date (assigned at approval). A deliberate exception, approved by the maintainer, to the rule that a privacy-semantics
> change needs a `schema_version` bump, including where D101 says so: no field changes and retention only narrows.
> Earlier events are not rewritten. Codex Error Signature keys built from command or error message text change in
> `minimal` at the upgrade; a key that changes is not joined with the older one.

Add to the Source adapter contract: "An adapter that copies content into `summary` must supply the minimal-mode line."

## Tests (write first, see them fail)

1. `privacy`: minimal swaps in `MinimalSummary`; balanced and full keep `Summary`; an empty alternative keeps
   `Summary`; the input event is not mutated.
2. `codexhook`: with the real `user_prompt_submit`, `pre_tool_use` and `post_tool_use` fixtures, parse then redact in
   minimal; no prompt or command text remains. Balanced summary is byte-identical to today's.
3. `codex`: the same for every row of the leak table. The sanitized rollout covers only `user_message`,
   `agent_message`, `task_complete`. `codex_test.go` has short `exec_command_end` and `error` lines (171, 471) with no
   stated provenance, and none with a `web_search_end` or `stream_error` payload was seen.
4. Failed hook command: needs a captured failure payload (decision 6).
5. `capture`: admit in minimal, then check the spool bytes, the live subscription and export for a sentinel; check no
   `MinimalSummary` key is written.
6. Durable watcher: a replay after a failed sink still stores the safe line.
7. Projection: no title from a new minimal Codex prompt; an old `prompt: ` event still titles; the collapsed signature
   key; balanced keys unchanged.

## Size

Small, one PR. About 30 lines of production code (`event.go`, `privacy.go`, the two Codex adapters), about 150 lines
of tests, and the contract text. No desktop change and no dependency.

## Decisions for the owner

1. **Approach.** Recommend (c), the adapter-supplied minimal line.
2. **Version.** Recommend the recorded exception, not a bump.
3. **Distinct error signatures in minimal.** Recommend no digest: smaller, adds no stored value, and failure text is
   what was asked to go. Choose the digest if minimal-mode recurrence counts matter to you.
4. **Search queries and error messages.** Not in the stated goal. Recommend including them; both are free text.
5. **File basenames, source labels and warning text.** Recommend keeping them, for parity across adapters, and saying
   so in the contract. Removing basenames would be a separate change to every adapter.
6. **Fixtures.** Records for a failed hook command, `exec_command_end`, `web_search_end` and `error` should be
   real captures (see test 3). Recommend capturing them in a disposable `CODEX_HOME`. Where current Codex no longer emits one, check for
   an existing captured record with provenance, else test only the hook path and record the gap.
7. **Existing history.** Recommend leaving it, with a release note.
8. **Caller envelopes.** Recommend leaving them as sent.
