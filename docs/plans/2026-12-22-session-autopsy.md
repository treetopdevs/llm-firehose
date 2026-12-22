# Session autopsy, slice one

Branch `feat/session-autopsy`, from `origin/main` (b302943). No LLM, no network beyond the
loopback daemon, no new dependency, no new persisted data.

## The question it answers

"This session is over (or stuck). Without reading hundreds of events: what was asked, what
happened in each turn, what files changed, which errors recurred, how did it end, and what
can Firehose not tell me?"

Every statement in the report comes from a Captured Event. Where evidence is missing, the
report says so. It never says succeeded, abandoned, fixed or retried.

## Shape

```
day files -> scan (spool order, exact-ID dedupe) -> autopsy fold -> Autopsy
                                                      |-> GET /sessions/{id}/autopsy (JSON)
                                                      |-> firehose autopsy (Markdown | --json)
                                                           daemon route first, else scan
```

The derivation is a fold: `add(event)`, `gap()`, `report()`. It keeps compact per-turn and
per-call state and drops `payload` and `raw` after each event. What it keeps still grows with
the session (event IDs for exact dedupe, one record per call, listed prompts, Error
Signatures; non-call steps are capped), measured at about 243 bytes per event (202,000
events made from the session fixture, 46 MB). `BuildAutopsy(sessionID, source, events)` is a
slice wrapper over the same fold.

## Files

| File | Change | About |
|---|---|---|
| `internal/capture/autopsy.go` | new: types, fold, `BuildAutopsy`, `(*Engine).Autopsy`, `AutopsyOnce` | 360 |
| `internal/capture/autopsy_test.go` | new | 450 |
| `internal/cli/autopsy.go` | new: flags, daemon-or-scan, Markdown renderer | 130 |
| `internal/cli/autopsy_test.go` | new | 90 |
| `internal/client/autopsy.go` | new: `Autopsy(ctx, id, source)` | 30 |
| `internal/daemon/autopsy.go` | new: handler | 35 |
| `internal/daemon/autopsy_test.go` | new | 60 |
| `internal/daemon/daemon.go` | one `mux.HandleFunc` line | 1 |
| `cmd/firehose/main.go` | `case "autopsy"` and one usage line | 6 |
| `docs/contracts.md` | new section appended at the END of the file | 15 |
| `README.md` | command and two sentences, away from the transcript branch's hunk | 5 |

About 1,200 lines, about half of it tests. That is well over the usual slice size; if it must
shrink, cut test duplication first, not behavior.

Not touched: `endpoints.go`, `api.ts`, `styles.css`, `ui/score/index.ts`, `history.go`, any
adapter, `event.schema.json`, `privacy`.

`feat/session-transcript` (dcd1a9e) adds `internal/capture/transcript.go` (`TranscriptLine`,
`Transcript`, `chatText`). Prefix every unexported helper here with `autopsy` so the two
merge without name collisions.

## Data shapes

```go
type Autopsy struct {
    SessionID string           `json:"session_id"`
    Sources   []string         `json:"sources"`
    Title     string           `json:"title,omitempty"`
    FirstTime time.Time        `json:"first_time"`
    LastTime  time.Time        `json:"last_time"`
    Events    int              `json:"events"`
    Grouping  string           `json:"grouping"`          // "turns" | "partial" | "none"
    Turns     []AutopsyTurn    `json:"turns"`             // order of first appearance
    Outside   *AutopsyTurn     `json:"unassigned,omitempty"`
    Files     []AutopsyFile    `json:"files"`
    Errors    []AutopsyError   `json:"errors"`            // Error Signatures, this session only
    End       AutopsyEnd       `json:"end"`
    Unknowns  []AutopsyUnknown `json:"unknowns"`
}
type AutopsyTurn struct {
    Index     int            `json:"index"`             // 1-based; 0 for unassigned
    ID        string         `json:"id,omitempty"`
    IDField   string         `json:"id_field,omitempty"` // "turn_id" | "prompt_id"
    State     string         `json:"state"`             // ended | failed | aborted | no_end_captured
    FirstTime time.Time      `json:"first_time"`
    LastTime  time.Time      `json:"last_time"`
    Events    int            `json:"events"`
    Bracketed int            `json:"bracketed_events,omitempty"`
    Asked     []AutopsyText  `json:"asked"`
    Reply     *AutopsyText   `json:"reply,omitempty"`   // last captured reply
    Tools     []AutopsyTool  `json:"tools"`             // {name, calls, failed, no_result}
    Steps     []AutopsyStep  `json:"steps"`             // {event_id, time, category, summary, outcome}
    Omitted   int            `json:"omitted_steps,omitempty"`
}
type AutopsyText struct {
    EventID string `json:"event_id"`
    Status  string `json:"status"` // captured | truncated | digested | not_captured
    Text    string `json:"text,omitempty"`
}
type AutopsyFile  struct{ Path string; Calls, Failed int; Turns []int }
type AutopsyError struct{ Key, Summary string; Count int; Recurred bool; Turns []int; EventIDs []string }
type AutopsyEnd   struct{ State, EventID, Name, Summary string; Time time.Time; OpenCalls int }
type AutopsyUnknown struct{ Code, Detail string; Count int }
```

All slices serialize as `[]`, never null. JSON tags are snake_case. `event_ids` is capped at
the first 20 (`count` stays exact). Asked and reply text is cut at 2000 runes.

## Derivation rules

1. **Scope.** Events with the exact `session_id`. Note what `source` really holds: Codex
   hooks and Codex rollout both write `codex`; Claude hooks and Claude OTel both write
   `claude-code`. So one agent's feeds are already one source. If two different sources
   share an ID, `source` must be named (the error lists them); `source` filters exactly.
2. **Turn key.** `turn_id`, else `prompt_id`. Nothing else: not `message_id`, not time gaps,
   not prompt boundaries.
3. **Codex rollout bracket.** Rollout `user_message` and `agent_message` carry no `turn_id`
   (see the real fixture), and stored rollout tool records sometimes lack one. For
   `source == "codex"` only, a record with no ID whose name is a rollout record name
   (`user_message`, `agent_message`, `function_call:*`, `custom_tool_call:*`,
   `tool_search_call:*`, `local_shell_call`, `*_output:*`) and that sits in scan order between
   `task_started` and the matching `task_complete` or `turn_aborted` joins that turn and is
   counted in `bracketed_events`. A newer `task_started` replaces an unclosed one. Hook
   records (PascalCase names, same `source`) are never bracketed. Do not key this on
   `payload.transport`, which is a digest in minimal mode.
4. **Grouping.** Only prompt, message, tool, shell, file, permission and error events are
   judged; `meta` and `session` events without an ID (OTel metrics, `SessionStart`) do not
   count against it. `turns`: every judged event has a turn. `partial`: some do not.
   `none`: no turn at all; `turns` is `[]` and everything goes to `unassigned`, which still
   lists prompts, tools, steps, files and errors.
5. **Calls.** Only `tool`, `shell` and `file` events. Events sharing a `call_id` are one
   call, assigned to the first turn any of them has. Without one, only terminal events
   count. Terminal is recognised from the envelope, not payload values:
   `PostToolUse*`, `function_call_output:*`, `custom_tool_call_output:*`,
   `tool_search_output:*`, `mcp_tool_call_end:*`, `*_end`, OpenCode `tool:*` (its adapter
   emits only terminal states), Claude OTel `tool_result`, and `payload.phase == "end"` as
   a fallback.
6. **Outcome.** `failed` if any event of the call has severity warn or error, or readable
   `status` of error or interrupted. `ended` if a terminal event was captured. Else
   `no_result`. `ended` does not mean the command succeeded.
7. **Duplicates.** Calls merge by `call_id` (hooks, rollout, OTel), only when the IDs match.
   For Codex they often may not: stored records show `call_...` ids on rollout tool calls
   and `exec-...` ids on `patch_apply_end` and some hook records (code mode nests one call
   inside another). No fixture holds a proven hook/rollout pair, so counts and relative vs
   absolute paths can overlap. The report says so (`codex_calls_may_overlap`: hook and
   rollout call records both present with unmatched ids) and does not guess a pairing.
   Prompt and reply entries in one turn: the same text (or the same digest) from two
   different event names is listed once. If any entry has text, textless ones are dropped
   (OTel `user_prompt` beside a hook prompt). Textless entries dedupe by `message_id`
   (OpenCode updates one message repeatedly).
8. **Steps.** One per call plus permission events, errors and compactions. Cap 40 per turn:
   failed ones are kept first, then the earliest; output stays in scan order.
9. **Files.** Calls of category `file`. If an event of the call has a readable `changes`
   map (rollout `patch_apply_end`), use its paths only, so a relative patch header and the
   absolute path of one file are not listed twice. Else the union of
   `projection.EventActivityPaths`. A failed call counts in `failed`. The list is
   what file tools touched and can include reads (Antigravity `view_file` is category
   `file`). OpenCode
   `file.edited` and `file.watcher.updated` are not calls (the watcher sees user edits).
10. **Errors.** `projection.ErrorObservationKey`, counted within this session: category
    `error` or severity `error`. That includes a failed Codex hook `PostToolUse` and a
    failed `patch_apply_end`. `recurred` means count of 2 or more. Sort by count, then key.
    Warn-level failures (Claude `PostToolUseFailure`, Codex rollout non-zero exit, OpenCode
    and Antigravity tool errors) are not Error Signatures; they stay in `tools[].failed`
    and the renderer lists them as "failures, not established as the same error".
11. **End.** Markers by name: session end is `SessionEnd` or `session.deleted`; turn end is
    `Stop`, `StopFailure`, `task_complete`, `turn_aborted` or `session.idle` (never
    `SubagentStop`). A marker counts only if no prompt or call not already seen follows
    it. `state` is `session_end_captured`, else `turn_end_captured`, else
    `no_end_captured`. It also reports the last non-meta event and the open call count.
    This works without turn IDs.
12. **Turn state.** `aborted` (`turn_aborted`), else `failed` (`StopFailure`), else `ended`
    (`Stop`, `task_complete`, `session.idle`), else `no_end_captured`.
13. **Unknowns** (codes): `no_turn_ids`, `unassigned_events`, `bracketed_turns`,
    `prompt_not_captured`, `prompt_truncated`, `prompt_digested`, `reply_not_captured`,
    `no_session_start`, `no_end_marker`, `unfinished_calls`, `paths_digested`,
    `codex_calls_may_overlap`,
    `call_outcome_unverified` (a Codex call whose only result is a rollout `*_output:*`
    record), `adapter_unknown_events` (`adapter.unknown_event`, `unmapped:*`),
    `unreadable_records` (unreadable lines mentioning the ID, counted only on days that hold
    at least one event of the session, so route and scan agree), and always `unobserved_changes` (user edits and files changed by
    shell commands are not seen).

## Privacy, per mode

The report is derived only from what the spool already holds. It never opens transcripts,
native rollout files or the working tree. The mode is not read from config (history can be
mixed); status comes from each event: a `{sha256,len}` object is `digested`; a string of
exactly 241 runes ending in `…` is `truncated`; no field is `not_captured`.

| | full | balanced (default) | minimal |
|---|---|---|---|
| Claude prompt and reply | from `raw` (`prompt`, `last_assistant_message`) | `not_captured`: the adapter keeps them only in `raw` | `not_captured` |
| Codex prompt and reply | payload (`message`, `output`) | payload, `truncated` when cut at 240 | `digested`; never substituted from the summary |
| Title | yes | when captured | existing `SessionTitle` behavior (may be a Codex summary excerpt, as in `/sessions`) |
| File paths | verbatim | as stored (240 cap) | none; `paths_digested` counts the calls |
| Outcomes, turn IDs, errors | full | full | from envelope name and severity |

A digest is never rendered. `raw` is read only for Claude `UserPromptSubmit` and `Stop`.
`cwd` and repo identities are not in the report.

Step and error summaries, and Error Signature keys built from them, are the stored
summaries, which no mode redacts. Codex summaries carry command text and message excerpts
even in minimal mode, exactly as the timeline shows them. The Markdown footer says so.

Captured text is untrusted: the renderer strips control characters (including ANSI escape
sequences) and keeps each value on one line so it cannot forge headings.

## Route

`GET /sessions/{id}/autopsy[?source=S]` returns `Autopsy`. 404 unknown session or source, 400
ambiguous source. Same loopback and origin restrictions, same cancellation behavior as
`/sessions/{id}`, no cache, never spooled. It takes the projection's day list and scans
those days itself (not `history()`, which discards read gaps). Additive, so no
`schema_version` bump. The contracts section states that `grouping`, `state`, `status`,
`outcome` and unknown `code` are open sets that may gain values.

## CLI

`firehose autopsy [--source S] [--json] SESSION_ID` (flags before the ID).

- **Daemon first.** With a loopback `daemon_addr` (the `daemonRouteAllowed` check), ask the
  route with a context deadline of 2 minutes, not the client's 3 s request timeout. A 400
  is reported. The route's own 404 (`no events for session`) is reported too, so a mistyped ID
  does not start a full scan (a one-shot write is reconciled within seconds; run again).
  A transport error, a redirect, any other 404 (older daemon) or 5xx falls back to the scan.
- **Scan.** Without a day index, `AutopsyOnce` reads every day file with the raw-byte ID
  prefilter. On a large spool this is slow (measured: a plain `grep` of one 404 MB day took
  31 s wall, 3 s CPU, at load 466), so it prints one line to stderr first.
- The session ID is required in this slice.

Markdown order: what could not be captured (first), asked, turns, files, errors, end.

## Tests to write first (each must fail before the code exists)

Fixtures are all existing. Native payloads go through the real adapters and
`capture.AdmitOnce` into a temp spool (the rollout fixture through one `FileParser`): Claude batch 1 (`session_start`,
`user_prompt_submit`, `pre_tool_use_bash`, `post_tool_use_bash`, `pre_tool_use_edit`,
`notification`, `subagent_stop`, `stop`, `session_end`), `post_tool_use_failure`,
`stop_failure`; Codex `rollout_current_sanitized.jsonl`; all five codexhook files; opencode
`tool_completed_bash`, `tool_completed_edit`, `message_updated_user`, `session_idle`; Claude
OTel `logs.json`. Stored-envelope fixtures are used as they are:
`internal/capture/testdata/activity_real_shapes.ndjson`, `activity_apply_patch_shapes.ndjson`
and `fixture.session.json`. `logs.json` already shares `session-fixture`,
`prompt-fixture` and `tool-fixture` with Claude batch 1. Where a second turn, a shared
session or a repeat is needed, tests rewrite ID values only, and a comment says so. No new
payload shapes.

`internal/capture/autopsy_test.go`
- `TestAutopsyGroupsClaudeByPromptID` (two turns, ordered, `id_field` prompt_id, states;
  `SubagentStop` alone does not end a turn)
- `TestAutopsyBracketsCodexRolloutPromptIntoItsTurn` (prompt and reply joined,
  `bracketed_events` > 0, one call per `call_id`, `call_outcome_unverified`)
- `TestAutopsyMergesCallsOnlyByCallID` (codexhook pre and post are one call; rewritten to
  share an id with a rollout call they stay one; with differing ids they are two and
  `codex_calls_may_overlap` is listed). This tests the rule, not that real ids match.
- `TestAutopsyMergesClaudeOTelWithHooks` (one source, no ambiguity error, one asked entry)
- `TestAutopsyOpenCodeCallsHaveOutcomes` (not `no_result`, in all three modes)
- `TestAutopsyWithoutTurnIDsDoesNotInventTurns` (opencode: `grouping: none`, `turns: []`,
  `no_turn_ids`, end `turn_end_captured`)
- `TestAutopsyPrivacyModes` (table over three modes, Claude and Codex: statuses above;
  marshalled balanced and minimal reports contain none of the Claude fixtures'
  `SECRET-*-MARKER` strings and no `sha256` object; in minimal mode no `asked` or `reply`
  entry has text, asserted against the Codex fixture's prompt and reply)
- `TestAutopsyFailedCallAndRecurringError` (`stop_failure` twice gives `recurred: true`;
  tool failure twice appears in `tools[].failed`, not in `errors`)
- `TestAutopsyFilesFromRealShapes` (apply_patch paths, `changes` preferred, minimal mode
  lists none and counts them)
- `TestAutopsyEndStates` (session end, turn end only, later prompt cancels a marker, open
  call)
- `TestAutopsyRequiresSourceWhenAmbiguous`
- `TestAutopsyOnceReportsUnreadableRecordAndIgnoresDuplicateIDs` (append a duplicate line
  and a broken line that contains the quoted session ID)
- `TestAutopsyStepCapKeepsFailures`
- `TestAutopsyRealSessionFixture` (`fixture.session.json`, 101 balanced Claude records: 3
  turns by `prompt_id`, 47 calls, under 100 KB of JSON, two builds byte-equal)

`internal/daemon/autopsy_test.go`
- `TestAutopsyRoute` (200 shape, `[]` not null, equals `AutopsyOnce` on the same spool),
  `TestAutopsyRouteNotFoundAndAmbiguous`
  (404 body is `no events for session`), `TestAutopsyRouteRejectsForeignOrigin`

`internal/cli/autopsy_test.go`
- `TestAutopsyCommandWorksWithoutDaemon` (`daemon_addr` empty), `--json` round trips
- `TestAutopsyCommandFallsBackOnlyWhenRouteIsMissing` (httptest server)
- `TestAutopsyMarkdownLeadsWithUnknownsAndStripsControlCharacters`

## Checks

```sh
go test ./internal/capture -run Autopsy
go test ./internal/cli ./internal/daemon -run Autopsy
go test ./internal/capture -run 'Sealed|WorkspaceGraph'
gofmt -l . && go vet ./... && go build ./cmd/firehose ./cmd/firehosed
<gate.sh> <worktree>     # no rust: src-tauri unchanged
```

## Live check

`HOME=$S`, with `S` a fresh directory under the session scratchpad. **First** write
`$S/.agentfirehose/config.json` with `"daemon_addr":"127.0.0.1:4599"`; without it `emit`
and `autopsy` target the live daemon on 4517.

1. Build both binaries into `$S/bin`. With no daemon, `firehose emit --source claude-code <
   <fixture>` in order (One-shot Admission), then `firehose autopsy` (scan path).
2. `mkdir -p $S/.codex/sessions` first (the Codex source is added only if the directory
   exists at startup). Start `firehosed -addr 127.0.0.1:4599` (4600 if taken, and update config). Then write the
   Codex rollout fixture to `$S/.codex/sessions/2026/07/24/rollout-fixture.jsonl`.
3. `curl 127.0.0.1:4599/sessions/{id}/autopsy` for both sessions; compare with
   `firehose autopsy --json {id}` with the daemon up and again after stopping it.
4. Repeat one capture each in `minimal` and `full` and read the Markdown for honesty.
5. Stop only the daemon started here.

## Out of scope

Desktop UI, TUI `a` key, bundle export (`autopsy.md` in a directory), `patches/`,
summarizers, outcome or retry inference, cross-session comparison, session listing or ID
prefix matching, defaulting to the latest session when no ID is given, subagent trees, transcript reading, a per-session spool index, adapter
changes (for example capturing Claude prompts in balanced mode).

Follow-up once `feat/session-transcript` merges: prompt and reply extraction should reuse
its `chatText`, which also covers newer Codex `item_completed` chat messages. Until then
such a session reports `prompt_not_captured`.

The design review's "autopsy render under 1 s" is not promised: both paths read whole day
files.

## Decisions

1. **Derivation lives in `internal/capture`.** It needs the sealed projection's Error
   Signature and path extraction; CLI and daemon may not import those directly.
2. **Turn key is `turn_id`, else `prompt_id`.** Claude hooks supply only `prompt_id`; both are
   source-native. Without this the best-captured source would have no turns.
3. **Bracketing for Codex rollout only, and counted.** The boundaries are native records and
   file order is admission order. Without it, Codex prompts never join a turn. It is the only
   positional grouping rule, and the report discloses it.
4. **No turn inference elsewhere.** A wrong grouping costs more trust than a flat list
   (design review, 2026-07-23).
5. **A new sub-route, not a `view=` value.** The response is not an event list, and it keeps
   clear of the line the transcript branch edits.
6. **The CLI prefers the daemon, and works without it.** Same order as `emit`. The daemon has
   a day index; a one-shot process does not, and a full scan of a multi-GB spool is too slow
   to be the normal path. Opening a Projection in the CLI was not chosen: cold, it reads the
   whole history, and warm, it depends on the daemon's private cache.
7. **Markdown is rendered in the CLI; the route returns JSON only.** No consumer needs
   server-side Markdown yet.
8. **Error recurrence keeps the existing Error Signature definition.** Widening it here would
   make two views disagree about "the same error".
9. **Status comes from the evidence, not from the configured mode.** The mode can change
   during a history.
10. **In minimal mode the `asked` and `reply` fields carry no body**, matching the sibling
    transcript view. This does not make the report text-free: `title`, `end.summary`, step
    and error summaries are stored summaries and can hold Codex prompt, reply and command
    excerpts.
11. **Files are reported as file-tool activity, not as final diffs.** Repo state is not
    observed.

## Questions for the owner (none block building)

- Minimal mode: the draft filled `asked`/`reply` from Codex summary excerpts (readable
  local views); this version leaves them digested, while title and summaries still show
  excerpts. Which way should a shareable report lean: show the excerpt labelled as one, or
  also drop summaries in favor of tool names?
- Is the counted Codex bracket (decision 3) acceptable against the review's "zero inference"?
- Claude prompts are not captured in balanced mode, the default, so "what was asked" is only
  the session title there. Changing that is an adapter and privacy decision, not part of this
  slice.

## Challenged

A second pass checked the first draft against the code and changed it:

- **Sources.** There is no `codex-hook` source in the spool (`codexhook` writes `codex`), so
  the "family" rule was removed. Claude OTel writes `claude-code`; merge rules for it added.
- **OpenCode calls** carry no `phase` and matched none of the end names, so every one would
  have read `no_result`. Terminal recognition fixed.
- **CLI latency.** "Always read the spool" meant scanning the whole spool (12 GB here) per
  report. Now daemon first, scan as fallback, with its cost stated. The client's 3 s timeout
  is called out.
- **Memory.** Building from a slice of full events became a fold, with caps on text and IDs.
- **Errors.** Codex hook failures are severity `error`, so they are Error Signatures; the
  draft implied all Codex failures were warn-level.
- **Minimal mode** no longer pulls prompt or reply text out of summaries. Which summaries
  still carry content is now stated, and control characters are stripped from Markdown.
- **Gaps** would have been lost by reusing `history()`.
- **Grouping** no longer turns `partial` because of metrics or `SessionStart`.
- **End detection** now covers OpenCode and works without turn IDs; open permission counts
  were cut because nothing defines when one closes. `process_only`,
  `codex_rollout_success_unverified` (now a defined `call_outcome_unverified`),
  `summary_excerpt`, the distinct-digest path count and the no-ID default were cut or
  deferred. The size estimate went up to about 1,200 lines.
- **Codex call merging** was assumed; stored records show differing id families, so the
  overlap is now disclosed. Relative and absolute paths of one file can still both appear.
- **Tests** now use the real stored-envelope fixtures and name the markers that must be
  absent; an empty determinism test was folded into a real-session one.

## Deviations while building

- **Textless prompts from two feeds.** Rule 7 would list a balanced-mode Claude hook
  prompt and its OTel `user_prompt` twice (neither has text or a shared `message_id`).
  Within a turn, two prompts that kept nothing, from different event names, are listed
  once. Unassigned prompts are never merged this way.
- **Open bracket.** A `task_started` with no end captured yet still takes rollout
  records, because the fold reads in one pass. An end without a `turn_id` closes it.
- **Origin test.** The origin guard is global, so a rejection-only test passed before the
  route existed. It also asserts that an allowed origin gets 200.
- **Cut text** (over 2000 runes) is 1,999 runes and the ellipsis, with status `truncated`.
- **Call steps** show one record of the call: a failure if any, else a result with its
  own summary (not `*_output:*` or `tool_result`), else the first. Steps keep the call's
  first position.
- **`unassigned`** is omitted when grouping is `turns` or `partial` and it holds only
  lifecycle or meta records.
- **`prompt_not_captured`** counts turns with no prompt record as well as textless
  prompts, so it can be 0 when a session has no prompt record at all.
- **CLI** reports any other non-200 daemon answer (for example 403) without scanning.
- **Turn key** is the ID field and its value, so a `turn_id` and a `prompt_id` with one
  value are two turns.
- **New prompts.** A listed prompt cancels an end marker, except a second feed in a turn
  where one side kept no text, or a changed text under a seen `message_id`.
- **Textless prompts** are dropped only beside a readable copy: the same `message_id`, or in
  a turn another event name. Unassigned digested prompts stay listed (mixed-mode history).
- **`unassigned`** is also listed whenever a judged event is in it.
- **Minimal-mode patch results:** a digested `output` on an `*_output:apply_patch` file
  record counts in `paths_digested`, including a failed patch, which may have named no file.
- **Error keys** can carry the first 16 characters of a digested `error_class`, as
  `/errors` does. No report text renders a digest.
- **Redirects** are not followed by the autopsy request; the CLI scans instead.
- **Size:** about 2,300 lines against about 1,200; `autopsy.go` is about 1,030 against 360.
- **Value rewrites in tests** (no new shapes): one `message` replaced by 300 runes, and
  JSON-escaped control characters in the Claude `prompt` and `session_title`.
- **`unreadable_records`** also counts oversized lines whatever their id, and every
  unreadable line on those days when the id cannot be matched in raw bytes. Its text says
  "may belong to it".
- **Red runs:** the first capture run panicked in `TestAutopsyPrivacyModes`, so the tests
  after it were not seen failing then. They were re-run one by one against a stubbed
  `report()`; all failed.
