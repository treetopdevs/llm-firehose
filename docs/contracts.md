# Platform contract

This document freezes the compatibility boundary of Agent Firehose (migration
plan, Phase 0). Adapters, spool data, exports, and clients built against these
contracts must keep working as the UI evolves. Changing anything here requires
a version bump and a documented migration.

The five frozen surfaces:

1. **Event envelope schema** — [`event.schema.json`](event.schema.json)
2. **Privacy mode semantics** — below
3. **NDJSON spool format** — below
4. **Export format** — below
5. **Local API** — below

## Event envelope (`schema_version`)

Every captured event is normalized into the envelope defined in
[`event.schema.json`](event.schema.json). The current `schema_version` is
**1** (`event.CurrentSchemaVersion`).

Evolution rules:

- New optional fields may be added without bumping the version. Consumers
  MUST ignore unknown fields. (Examples: `trace_id` — optional, groups
  causally related events across sessions when a source supplies one — and
  `turn_id` — optional, groups events within a source-native turn — and
  `prompt_id` — optional, preserves the source-native prompt or interaction
  correlation id — and
  `call_id` — optional, the source-native tool/command correlation id;
  `upstream_event_id`, `message_id`, `parent_id`, and
  `request_id` — optional source-native correlation identifiers; `sequence`
  — an optional native ordering value within its documented source scope;
  `transport` and `source_version` — optional capture provenance;
  `source_time` / `capture_time` — the source clock and Firehose observation
  clock; `repo_id` / `worktree_id` — observable local Git identities; and
  `root_alias` — the workspace root as spelled through a symlinked `cwd` —
  were added additively within version 1.)
- Removing, renaming, or changing the meaning of a field requires a version
  bump and a reader that understands both versions.
- Spool lines written before versioning have no `schema_version` field;
  readers treat absent/`0` as version 1.

The original `time` field remains the adapter's compatible primary event
timestamp. `source_time` is present only when the source supplied a timestamp;
`capture_time` records when Firehose observed the event. For source-stamped
events such as Codex rollouts, `time` remains equal to `source_time`. For
capture-only hooks and process observations, `time` remains equal to
`capture_time`; Firehose does not invent a source clock.

When `cwd` resolves inside a local Git worktree, `repo_id` is the canonical
path to Git's common directory and `worktree_id` is the canonical worktree
root. Linked worktrees therefore share `repo_id` but have different
`worktree_id` values. The fields are absent when that identity cannot be
observed; path equality alone is never promoted to a repository claim.

## Privacy modes

Redaction happens **before persistence** — the spool never contains more than
the configured mode allows. The mode is applied at the engine boundary before
emitted, ingested, rollout, or process observations are appended. Daemon and
daemonless hosts use the same Admission path.

| Mode | `raw` | `payload` values | Metadata (source, category, name, source/capture times, ids, summary (see below)) | Path identity (`cwd`, `repo_id`, `worktree_id`) |
|---|---|---|---|---|
| `minimal` | dropped | replaced with `{"sha256": "...", "len": N}` digests | kept | replaced with sha256 hex digests |
| `balanced` (default) | dropped | strings at every nesting level truncated to 240 runes (with `…`) | kept | replaced with sha256 hex digests |
| `full` | kept | kept verbatim | kept | kept (canonical absolute paths) |

`root_alias` is the one path text outside `full` mode's guarantee. It is the
workspace root as spelled through `cwd`, recorded only when a symlink makes that
spelling differ from the canonical root (macOS `/tmp` and `/private/tmp`, or a
symlinked checkout). It lets the Activity Map place files captured through that
spelling, because agents report the unresolved path and `cwd` is only a digest
outside `full` mode.

| Mode | `root_alias` |
|---|---|
| `minimal` | dropped |
| `balanced` (default) | kept readable; dropped if over 240 runes, because a truncated prefix would match the wrong paths |
| `full` | kept |

This amended the table on 2026-11-05 (D134). It is a deliberate exception,
approved by the maintainer, to the rule that a privacy-semantics change needs a
`schema_version` bump: version 1 balanced history can now hold this readable path
text. Version 1 is kept because the field is optional, no existing field changed
meaning, and consumers ignore what they do not know, so a bump would give no
reader anything to handle differently. `cwd`, `repo_id` and `worktree_id` stay digests outside
`full` mode, so the alias does not reveal where a link points. Only a local
observation at Admission sets it: a caller-supplied value is discarded. Events
captured earlier have no alias and are not rewritten.
`minimal` persists the Claude
Code lifecycle verb suffix (`ran shell tool: git commit`). Decision D101
(2026-10-31, `docs/plans/2026-10-18-backlog-coordination.html`): keep this as
is. The suffix is a fixed category label from a six-phrase allowlist, never a
value, so it discloses nothing `minimal` is designed to digest. Blanking it
would be a privacy-semantics change needing a `schema_version` bump and a dual
reader.

In `minimal`, a source adapter that builds `summary` from prompt, reply, command,
search query or error message text supplies a content-free line, and Capture
stores that line instead. `balanced` and `full` keep the excerpt. Summaries are
otherwise not redacted: file basenames, source labels, capture warning text and
summaries supplied by an `ingest` or `POST /events` caller are stored as
received.

Decision D140 (2026-12-22, `docs/plans/2026-12-22-minimal-summaries.md`). A
deliberate exception, approved by the maintainer, to the rule that a
privacy-semantics change needs a `schema_version` bump, including where D101
says so: no field changes and retention only narrows. Earlier events are not
rewritten. Codex Error Signature keys built from command or error message text
change in `minimal` at the upgrade; a key that changes is not joined with the
older one.

These modes govern **captured history**: the event spool, the live event stream
and exports. They do not redact the local workspace-graph views or the
host-private repository list, which are readable in every mode (see
[Workspace graph](#workspace-graph-and-scoped-timeline-additive)). That change
touches only the graph routes and the `graph-roots.json` host file: the event
envelope, the spool format, the export format, the mode semantics in the table
above and every non-graph route are unchanged, so there is no `schema_version`
bump.

## Spool format

- Location: `spool_dir` (default `~/.agentfirehose/spool`).
- On Unix, newly created spool directories and day files request owner-only
  permissions (0700 and 0600). Existing permissions are unchanged.
- One file per UTC day, named `YYYY-MM-DD.ndjson`; files sort chronologically.
- Each line is one JSON event envelope; writers append whole lines with
  `O_APPEND` so concurrent producers never interleave.
- The reader and writer limit is 8 MiB per serialized line including the
  newline. If a record exceeds it after privacy filtering, capture stores a
  readable `meta` warning in its place. For a completed Codex chat item,
  capture first tries to keep the item metadata and omit just the message.
  Both warning forms use a separate event ID so a corrected event can be
  imported with its original ID. For inputs with a stable ID, the warning ID
  is `oversized-` followed by the SHA-256 digest of that ID. Repeat warnings
  therefore collapse in history. The fallback `capture.oversized_record`
  warning keeps source, session and turn identifiers, using a SHA-256 digest
  for any over 256 KiB.
- The spool is the canonical, append-only source of truth. Derived stores
  (Projections, caches) must be rebuildable from it.
- Capture is at-least-once across a crash window: the spool may contain the
  same stable event `id` more than once after replay. Derived Projections and
  presentation deduplicate exact IDs; the append-only spool and export retain
  the observations as written.
- Readers skip unparseable lines; the tailer surfaces them as `meta`/`warn`
  events instead of failing.
- Capture Engine source-supervision and hook-capture Warning summaries contain
  bounded source/status metadata only. Their potentially sensitive error detail
  remains in `payload`, where the active privacy mode hashes, truncates, or
  retains it according to this contract. Existing adapter capture- and
  parse-warning summaries keep their established shapes.

## Export format (`export_version`)

`export_version` **1** (`capture.ExportVersion`) is NDJSON of schema-versioned
event envelopes, one per line, oldest first — the spool format, concatenated
across days. Produced by `firehose export` and `POST /export` (which sets
`X-Firehose-Export-Version: 1`).

## Source adapter contract

An adapter maps a source's native payloads to canonical envelopes. Rules:

- Set `source` to the agent family and preserve the source's own session
  identifier in `session_id` whenever one exists.
- Preserve source-native prompt and tool correlation identifiers in
  `prompt_id` and `call_id` whenever the source supplies them.
- Preserve a supplied clock in `source_time`, assign `capture_time` at
  observation, and leave `source_time` absent when the source has no clock.
- Attach `repo_id` and `worktree_id` only when `cwd` makes local Git identity
  observable.
- Map activity onto canonical categories: `session`, `prompt`, `message`,
  `tool`, `file`, `permission`, `shell`, `error`, `meta`.
- Put structured details in `payload`; never pre-truncate — privacy redaction
  is the engine's job.
- An adapter that copies content into `summary` must supply the minimal-mode
  line.
- Content-bearing source fields may be deliberately excluded from the safe
  payload. In particular, an adapter may retain correlation/outcome metadata
  while omitting prompt/message bodies and sensitive tool inputs/outputs.
- An adapter may deliberately skip payloads that carry no signal; a skip is
  not an error.
- Deep adapters publish a capability manifest declaring source schema,
  transport, fidelity, mapped native events, and deliberately filtered
  events. Unknown native types surface as bounded `adapter.unknown_event`
  warnings rather than disappearing silently.

Current mappings (details in [adapters.md](adapters.md)):

| Source | Transport | Notes |
|---|---|---|
| `claude-code` | hooks → fail-silent `hook-forward --source claude-code` | lifecycle hooks per event |
| `codex` | durable rollout tail + observational `codex-hook` forwarding | rollout messages plus installable lifecycle/tool hooks |
| `opencode` | plugin → fail-silent `hook-forward --source opencode` | bus events |
| `antigravity` | hooks → fail-silent `hook-forward --source antigravity --event <name>` | post-only lifecycle/tool hooks; payloads carry no event-name field, so the forwarder tags each registration |
| `generic` | `firehose ingest` / `emit --source generic` | envelope passthrough or meta-wrap |
| `procwatch` | engine polls `ps` | agent process lifecycle |

## Local API

The daemon (`firehose daemon`) serves a localhost-only HTTP API, default
`127.0.0.1:4517` (`daemon_addr` in config). Trust model: localhost, tokenless
(single-user machine); harden before ever binding beyond loopback.

| Endpoint | Meaning |
|---|---|
| `GET /health` | `{status, version, schema_version}` — reachability + compatibility probe |
| `GET /config` | effective engine configuration |
| `POST /config` | persist a partial config update; `privacy_mode` applies live, other fields are echoed in `restart_required` |
| `GET /events?limit=N` | recent events, oldest first (default 500) |
| `GET /events/stream` | live feed, Server-Sent Events (`data: <envelope JSON>`) |
| `POST /events` | Ingest NDJSON envelopes. Success returns `{ingested: n}`. If a record exceeds 8 MiB after privacy filtering, the daemon continues processing the batch and returns 413 with `{ingested, substituted, substituted_lines, error}`. `ingested` counts successfully imported events. `substituted` counts records replaced with warnings. `substituted_lines` lists their one-based input line numbers, counting blank and invalid lines when numbering. Other valid records are already committed. Correct and retry only the listed lines, keeping any original event IDs. |
| `POST /emit?source=S` | normalize one raw source payload; 204 on success. If the serialized record exceeds 8 MiB and capture stores a warning instead, the daemon returns 413 with `Firehose-Substituted: 1`. The client must not retry this as a transport failure. Additive optional `event=<name>` parameter (schema v1): the native event name for sources whose payloads carry none (antigravity); other sources ignore it. Additive optional `id=<32 lowercase hex>` parameter (schema v1): a random id the client draws per hook call and reuses in its local fallback, so a daemon write that outlives the client timeout shares it and derived views show one event; the spool and export keep both records. It replaces only an adapter-generated random id (an envelope keeps its own, as does the daily unknown-event warning). A missing or malformed value is ignored, never a 4xx, which the client would treat as final and lose the capture |
| `POST /v1/logs` | opt-in loopback OTLP/HTTP JSON logs; `{}` on accepted batch |
| `POST /v1/metrics` | opt-in loopback OTLP/HTTP JSON metrics; `{}` on accepted batch |
| `GET /attention` | source + native-session scoped attention snapshot `{sessions, warnings, gaps}`; pending captured evidence, uncertainty and last observations; see [attention semantics](attention.md) |
| `GET /attention/event?id={id}` | exact captured envelope by stable ID, or 404; additive evidence lookup |
| `GET /sessions` | session summaries (derived Projection), most recent first; additive attention fields `state`, `state_since`, `state_reason`, `has_error`, `last_summary`, `last_category`; additive `title` (the source's own session title when captured, latest wins, else an excerpt of the first prompt; absent when nothing names the session). `/attention` sessions carry the same `title` |
| `GET /sessions/{id}[?view=timeline\|correlation]` | all events for one session, oldest first. Additive optional `view` parameter: `full` (default, unchanged) or `timeline`, which returns the same events in the same order and after the same stable-id dedupe, each reduced to a strict subset of its envelope: `schema_version id time source agent session_id turn_id call_id category name severity summary` plus `payload` limited to `phase state tool_name error_class duration_ms status item_type` (values as stored, digests included; `payload` omitted when empty). Same JSON tags, so a timeline event decodes as an envelope; it adds nothing, changes no privacy meaning, is never spooled and is not a substitute envelope for re-emit or export. Additive `view=correlation` starts with the timeline representation and also retains `source_time capture_time trace_id prompt_id message_id parent_id upstream_event_id request_id sequence transport source_version`. Identifiers remain in their native namespaces; no relationships are inferred. Arbitrary payload bodies, raw content and filesystem identity fields remain omitted; existing timeline payload values, including privacy digests, are unchanged. Both views retain full-view order and deduplication. The endpoint remains native-session-ID scoped, so clients must filter exact source/session before deriving relationships. Read cost and total response size remain unbounded per session; metadata reduction does not bound the history scan. Request cancellation cooperatively stops session scans at existing scanner checkpoints; it does not preempt blocked filesystem operations. Unknown `view` is 400 |
| `GET /sessions/{id}?view=transcript&source={source}` | Additive, oldest-first array of `{id, time, role, text}` for the exact source and session. The source is required (400 if empty). Each ID and timestamp come from the original timeline event. Roles are `user`, `assistant` and assistant `commentary`. Only stored Claude hook prompts and final messages and Codex chat text are eligible. Adjacent matching Codex echoes across event families are folded unless turn IDs disagree. A completed Codex chat item with an explicit size warning has `omitted: "size_limit"` and empty `text` so playback can mark the gap. Other missing or digested text is skipped. Returns `[]` for no readable messages or gap markers, 404 for an unknown session ID. Same scan and cancellation behavior as the timeline. |
| `GET /errors[?session={id}]` | derived Error Signature summaries `[{key, source, category, name, class, sample, count, sessions, first_time, last_time, paths, members}]`, most recently seen first; `[]` when none. With `session`, only signatures that include that session are listed, but `count` and `sessions` stay global (not re-scoped), and each signature additionally carries `members`: that session's qualifying event ids in (time, id) order, capped at the 500 earliest (`len == 500` means truncated). Without `session`, `members` is omitted. Host-local derived state, never spooled; additive |
| `GET /errors/sessions?key={key}[&offset=0&limit=50]` | additive session history for one exact Error Signature key: `{key,total,offset,limit,sessions:[{session_id,source,count,first_time,last_time,sample_event_id}]}`. Required nonempty `key`; nonnegative integer `offset` (default 0), `limit` 1–100 (default 50); pagination accepts ASCII decimal digits only (leading zeros allowed), with no signs; duplicate `key`/`offset`/`limit` parameters or malformed query encoding/values → 400, unknown key → 404 with a fixed error message. Exact deduplicated per-session counts and time bounds, independent of the 500-member sample cap; earliest `(time,id)` event is the sample. Nonempty session IDs only; `total` is distinct sessions before pagination. Sort `last_time` descending then `session_id` ascending; empty page `[]`. Each page is a fresh projection snapshot, so arrivals can move rows. Same local host/origin restrictions; host-local derived state only, never spooled. Existing `/errors` responses remain unchanged. |
| `GET /traces/{id}` | all events sharing one `trace_id`, oldest first |
| `GET /artifacts/files` | touched-file summaries `[{path, events, sources, first_time, last_time}]`, most recently touched first |
| `GET /artifacts/file-sessions` | exact recorded workspace/path/source/session summaries; see [GET /artifacts/file-sessions (additive)](#get-artifactsfile-sessions-additive) below |
| `GET /worktrees` | derived worktree lifetimes joined with the last reconcile-loop observation; see [GET /worktrees (additive)](#get-worktrees-additive) below |
| `GET /worktrees/{id}` | one worktree (URL-escaped id, any alias) with a `commits` array; unknown id → 404 `worktree not found`; see [GET /worktrees (additive)](#get-worktrees-additive) |
| `GET /doctor` | adapter wiring checks `[{name, ok, detail}]`; adapter entries add `transport`, `fidelity`, `supported_events`, and `filtered_events`. `codex hooks` is also not `ok` when the hooks are configured but Codex sessions started in the last 24 hours and no hook event arrived; `detail` says so |
| `POST /install/{adapter}` | wire an adapter (claude-code \| claude-otel \| codex \| opencode \| antigravity); `{ok, detail}`; `claude-otel` also accepts an optional `{"replace": true}` or `{"forward": true}` body (mutually exclusive; 409 names the conflicting endpoints) |
| `POST /export` | NDJSON export stream; `X-Firehose-Export-Version` header |

Session, trace, and file queries are served from an in-memory Projection derived
from the spool (rebuilt at startup, updated from the tail); the spool stays
the source of truth and the Projection is always disposable. Attention `state` is
derived only — never written to the spool. Stream-only `source=firehose`
/`name=state.transition` frames on `/events/stream` announce transitions for
live clients; they are never persisted or exported.

Live streams are bounded presentation channels, not durable history. Queue
overflow closes only the affected stream; clients close the failed transport,
reload up to 10,000 durable events, open a replacement, and take a second
durable snapshot before consuming it. Exact-ID deduplication merges both
snapshots with buffered live frames without a history/live race. Browser
EventSource clients disable implicit reconnect because it does not perform
that history reconciliation.

CORS: browser origins are allowlisted to the desktop shell
(`tauri://localhost`, `http(s)://tauri.localhost`, `http://localhost:1420`).
Requests carrying any other browser origin are rejected with `403` — a random
website must not read or write the local event feed. Non-browser clients are
unaffected. The daemon refuses to bind a non-loopback listen address.
Requests must also address the daemon as `localhost` or a loopback IP, with any
port: every route answers any other `Host` with `403`, whatever the `Origin`.

The `Host` rule was added on 2026-12-22 and narrows what the API accepts. It is
a deliberate exception to the version-bump rule above: `schema_version` describes
the event envelope, which is unchanged, so a bump would make clients report an
incompatibility that does not exist. The browser-origin rule was added the same
way. Migration: a client that reached the daemon through another name must
address it as `localhost`, `127.0.0.1` or `[::1]`. A container that connects
through `host.docker.internal` can keep that connection address and send
`Host: localhost`.

On 2026-12-28 the `codex hooks` check in `GET /doctor` began to report `ok: false`
for hooks that are configured but silent, as the route table describes. Before
that, `ok` meant only that the hooks were configured. This is a deliberate
exception, approved by the maintainer, to the version-bump rule above, for the
same reason as the `Host` rule: the event envelope is unchanged. No field was
added, removed or renamed. Migration: a client must not read `ok: false` on this
check as "not installed"; `detail` says which case applies.

The OTLP endpoints reject every browser `Origin`, accept only bounded
`application/json` bodies, and never retain raw OTLP or resource attributes.

Compatibility rule for clients: see [compatibility.md](compatibility.md).

Client rules:

- Probe `GET /health` and compare `schema_version` before assuming
  compatibility.
- `firehose emit` (and therefore all push adapters) routes through the daemon
  when one is reachable and falls back to One-shot Admission on transport
  failure or a daemon `5xx` persistence failure — capture never depends on the
  daemon being up. An authoritative parse/validation rejection (`4xx`) is
  returned and never triggers a second write.
- The daemon writes emits locally; it never proxies them (no self-forwarding).

### Workspace graph and scoped timeline (additive)

The local daemon exposes read-only VCS inspection through the same loopback and
browser-origin restrictions as existing routes:

- `GET /workspace-graph/repos`: registered repository descriptors.
- `POST /workspace-graph/repos` with `{root, vcs}` registers an absolute local
  directory (`vcs` is `git`, `jj`, or empty for detection). This writes only host
  registration configuration, never VCS state. Scan roots persist in the private
  `~/.agentfirehose/graph-roots.json` host file (see below), which is not exposed
  by the API.
  Graph `id` fields (`Repository.id`, `Workspace.id`, `repo_id`) follow the
  privacy mode: canonical paths in `full`, SHA-256 digests in `minimal` and
  `balanced`, exactly the identities Capture stamps on events, so a captured
  session keeps associating with its workspace. Every graph **display** value is
  readable and untruncated in every mode (see below).
- `GET /workspace-graph?repo_id=...&cursor=...&refresh=true`: disposable topology
  snapshot with actual parent edges, every discovered workspace, explicit
  boundaries, warnings, stale state, and an optional continuation cursor.
- `GET /workspace-graph/compare?repo_id=...&revision=...&target=...`: revision-set
  differences, merge bases, and committed changed files (plus optional per-file
  `changes`, see below); checkout dirty state is separate workspace metadata. No
  operation modifies a repository or fetches.
- `GET /workspace-graph/timeline`: durable event page, newest compatible `time`
  first, then descending exact ID for deterministic ties. Optional `repo_id`,
  `workspace_id`, `source`, `session_id`, `category`, `search`, `cursor`, and
  `limit` (default 200, maximum 1000) scope the original captured association.
  `session_id` requires `source`. Response fields are `events`, `next_cursor`,
  `has_more`, `order: "newest_first"`, and `capture_gap`. Exact-ID duplicates
  are removed. Cursor paging never infers cross-provider causality; clients
  reconcile the newest page after reconnect/resume to include late arrivals.
  The query never reads the whole spool. The Projection keeps a disposable
  index from each repository/workspace identity value (Git and JJ, including
  the aliases the graph resolves) to the UTC day files that hold it; a request
  reads only the intersection of those day files, newest first, and stops once
  `limit`+1 matching events older than the cursor are in hand (every event in an
  older day file sorts after every event in a newer one). Cost is bounded by the
  days a page needs, not by spool size. The scan stops promptly when the client
  abandons the request. `capture_gap` is true if the Projection saw an
  unreadable spool record at rebuild or from the live tailer, or a record read
  for this page was unreadable. The index is rebuilt from the spool with the
  rest of the Projection and updated on every Admission and reconciliation.
- `GET /workspace-graph/activity`: per-path, per-time-bucket Heat for one
  repository identity over a bounded window (see "Activity heat" below).

Existing event/session/attention routes retain their representations. Graph
scans run independently of capture. Debounced metadata polling detects repository
changes; full reconciliation every 30 seconds catches missed signals and checkout
content changes. Explicit/focus refresh is also supported. Observed roots are
learned before privacy processing only in a running capture engine, with no
filesystem crawl; a root that does not scan (not a repository, VCS unavailable)
is never remembered.

Identities in captured history are never discovery hints, in any mode: an
ingested event can claim any `repo_id`, so only a root observed from a live
`cwd`, or registered explicitly, is ever inspected.

Roots are consolidated into projects before anything is listed, by reading
local VCS metadata files only (no VCS command):

- Any directory inside a repository resolves to that repository. A Git
  repository is identified by its common dir, a JJ repository by its shared
  repo dir, so every worktree of one repository is one registration, and scans
  run from the main checkout (the git dir of a bare repository), so the
  registration no longer depends on the checkout that led to it still existing.
  `Repository.label` keeps its meaning, the root of the checkout or workspace
  that registered the repository (which may be a linked worktree); the main
  checkout is the additive `project_label`.
- A colocated JJ + Git repository is one project with two registrations. With
  `vcs` empty both are registered, whichever side was observed; they share
  `project_id` and `project_label` (see the additive fields below). Naming a `vcs` in `POST /workspace-graph/repos` remains an
  explicit choice for that root and replaces its other registration.
- A Git worktree nested inside a JJ workspace's directory resolves to Git; a
  root where both VCSs sit at the same level resolves to JJ.
- A repository that cannot be scanned is listed once, as one `unavailable` row
  named after its main checkout, however many of its checkouts were observed.
- Observed activity outside any repository is not listed.

Git scans never load the repository's own config. Every VCS command runs
without any inherited `GIT_*` environment variable, and every Git command of a
scan or comparison runs against a private git dir that shares the repository's
objects, refs and worktree records but whose config the daemon writes from
validated tokens, so config-defined programs (filters, fsmonitor, pagers, diff
drivers, hooks paths) cannot run, and tool-specific keys (Tower, git-flow,
GitHub Desktop, beads) cannot make a repository unreadable. Only a repository
that private dir cannot mirror (no symlink support, or a ref backend other than
`files`) is read live, and then only after its local config passes the
fail-closed allowlist; such a repository with unknown config keys is the
`unavailable` case above. A privacy-mode transition invalidates graph caches, because
`id` fields change with the mode.

Repository roots are persisted in `~/.agentfirehose/graph-roots.json` (0600,
written atomically) in **every** privacy mode, so the repository list survives a
daemon restart. A root is added when it is registered explicitly or when a root
learned from observed agent activity scans successfully; the file is loaded at
startup in every mode (entries that are not absolute paths or name an unknown VCS
are ignored) and is never deleted or rewritten because the privacy mode changed.
What is stored for a repository is its main checkout (for a Git worktree of a
project whose main checkout is a JJ workspace, the worktree itself). A stored
root is dropped at the next reconciliation only when it is confirmed not to be
a repository any more: the path does not exist, or it is a readable, non-empty
directory with no `.git` or `.jj` entry at or above it. Anything less certain
is kept and listed as `unavailable`: a permission error, VCS metadata that is
present but unreadable or broken, an empty directory (what an unmounted mount
point looks like), and any root under a removable or network mount point
(`/Volumes`, `/media`, `/mnt`, `/run/media`, an absent Windows drive).
The file holds raw absolute paths: it is host-private state, never part of the
event spool, the live stream, an export or any API response, and `0600` plus the
loopback-only, browser-origin-restricted daemon are its protection. This
replaces the earlier rule that kept raw roots on disk only in `full` mode, which
emptied the repository list after every restart in `minimal`/`balanced`.

Display values in graph responses are never hashed or truncated, in any mode:
`Repository.label` is the canonical root path, `project_label` the project's
main checkout, a Git workspace `label` is its
worktree path, a JJ workspace `label` is the workspace name, and branch or
bookmark names (`refs`, `default_target_ref`), revision descriptions,
`changed_files`, comparison `changed_files` and `FileChange.path` are the VCS's
own text. This replaces the earlier rule that hashed these values in `minimal`
and truncated them at 240 runes in `balanced`. The same applies to the
synthetic `unavailable` repository rows, whose `label` is the root path and
whose `id` is an opaque digest; their `project_id` is the Git repository
identity when the root is a Git repository (so captured sessions still belong
to the project), else the same opaque digest.

#### Per-file change statistics (additive)

Graph snapshots and comparisons carry optional structured file changes next to the
existing, unchanged `changed_files` string lists (`changed_files` keeps its raw
porcelain-entry meaning). Every field below is optional and
`omitempty`; consumers ignore what they do not know, and no `schema_version` bump
applies.

| Where | Field | Meaning |
|---|---|---|
| `GET /workspace-graph/repos`, snapshot `repository` | `project_id` | Shared by every registration of one project. For Git, and for JJ colocated with (or backed by) a Git repository outside its store, the Git repository identity: equal to the Git registration's `id` and to the `repo_id` Capture stamps on events, following the privacy mode the same way. For any other JJ repository, its own `id`. |
| `GET /workspace-graph/repos`, snapshot `repository` | `project_label` | The project's main checkout path, readable in every privacy mode. |
| `GET /workspace-graph` snapshot `workspaces[]` | `primary` | `true` on a Git repository's main checkout; omitted otherwise. A bare repository has no primary workspace. |
| `GET /workspace-graph` snapshot | `default_target_ref` | Name of the ref behind `default_target` (`main` or `master` for Git, the bookmark for JJ). Present exactly when `default_target` is. |
| `workspaces[]` | `changes` | Uncommitted checkout changes (a list of `FileChange`). |
| `workspaces[]` | `changes_truncated` | `true` only when the workspace has more than 200 changed files; `changes` then holds the first 200 in the VCS's stable path order. |
| `GET /workspace-graph/compare` | `changes` | Committed per-file changes from `target` to `selected` (a list of `FileChange`). |
| `GET /workspace-graph/compare` | `changes_truncated` | `true` only when more than 200 files differ. |

`FileChange`:

- `path` (string): repository-relative path (the new path for a rename). An
  untracked directory is listed as its individual files in `changes` (so the
  200-entry bound counts files), while the legacy `changed_files` keeps git's
  single `?? dir/` entry.
- `status` (string): one of `M` modified, `A` added, `D` deleted, `R` renamed,
  `C` copied, `T` type changed, `U` unmerged, `?` untracked. For a checkout where
  a file is staged and also edited, the working-tree letter wins over the index
  letter (a staged add edited again is `M`). Comparison statuses come from the
  committed difference and are never `U` or `?`. A rename is one entry for the new
  path; the old path is not listed.
- `additions`, `deletions` (integers, optional): added and removed line counts.
  Zero is a real value and is serialized (`"deletions": 0`); the fields are
  omitted when no counts exist: untracked (`?`) and unmerged (`U`) paths, binary
  files, a checkout whose HEAD is unborn, or when the VCS cannot supply them
  (JJ counts are best effort and are dropped for any file whose `--stat` bar was
  scaled; Git workspace counts are relative to HEAD, comparison counts to the
  target revision).
- `binary` (boolean, optional): `true` only for a binary change; counts are then
  omitted.

Privacy: `path` and `default_target_ref` are display values and are returned
verbatim in every mode, like `changed_files` and refs (see above). `status`,
`additions`, `deletions` and `binary` are structural metadata. Only `id` fields
follow the privacy mode, so a privacy transition still drops the snapshot cache.

Omission and bounds: `changes` is omitted for clean workspaces, for identical
revisions, and whenever details are unavailable (the legacy fields are still
returned); a failure to read statistics never fails the snapshot or comparison.
At most 200 entries are returned per list, then `changes_truncated` is set.
Statistics are collected only for dirty workspaces.

Read-only collection: Git statistics run in the same shadow git directory as
`git status` (an inert, config-sanitized git dir sharing the repository's
objects, refs and index), as `git diff --numstat -z HEAD` with
`--no-ext-diff --no-textconv --ignore-submodules=all` and
`diff.autoRefreshIndex=false`, so no configured driver or filter runs and the
real index is never rewritten. Comparisons run tree-to-tree
(`git diff --raw -z` and `--numstat -z` with the same flags). JJ uses
`jj diff --summary` (path and status, required) and `jj diff --stat` (counts)
through the existing `--ignore-working-copy` runner for the workspace's last
recorded working-copy commit, so scans never snapshot a working copy.

Optional `jj_repo_id` and `jj_workspace_id` identities use the separate `jj:`
namespace followed by canonical shared-repository/workspace paths in full mode;
minimal/balanced apply the same SHA-256 path protection as Git identities. Git
fields keep their existing meaning, including in colocated repositories. The
source-scoped attention session projection carries both optional JJ fields.
Timeline scope matching accepts the registered repository's exact canonical and
hashed identity aliases, preserving historical associations across privacy
changes without interpreting hashes as paths.

Graph snapshots add `attention_associations`, keyed by source + NUL + native
session ID, with `{repo_id, workspace_id, event_id}` values resolved from exact
observed identity aliases. The optional `event_id` identifies the attention
observation used for that association; clients must not apply a stale map entry
after newer session evidence arrives. Timeline pages similarly add `associations`, keyed by exact
event ID. An empty associated workspace ID means no currently available graph
workspace could be resolved; it does not relocate the captured event. These
maps support cross-view navigation across privacy transitions while preserving
original event envelopes. Session movement updates the current attachment only;
late observations cannot restore an older attachment.

#### Activity heat (additive)

`GET /workspace-graph/activity` returns Heat, the count of file-category
Captured Events touching one path within one time bucket, for one repository
identity. It is served through the same loopback/browser-origin restrictions and
privacy-transition gate as the other graph routes, with `Cache-Control: no-store`.
No `schema_version` bump applies; nothing existing changes meaning.

| Param | Required | Meaning |
|---|---|---|
| `repo_id` | yes | Graph repository id. `400` when missing, `422` when unknown. |
| `workspace_id` | no | Restrict to one worktree/workspace (`422` when unknown). Omitted merges every worktree by repository-relative path. |
| `from`, `to` | no | RFC 3339. Default `to` = now, `from` = `to` − 24h. `400` unless `from < to` and the window is at most 31 days. |
| `bucket` | no | Seconds, one of 60, 300, 900, 3600, 10800, 21600, 86400 (`400` otherwise). Default: the smallest step giving at most 240 buckets. `400` when the window holds more than 2000 buckets. |

`from` is floored to a multiple of `bucket` in UTC and the floored value is
returned, so a live refresh never shifts columns; the window is `[from, to)`.

Response fields: `repo_id`, `workspace_id`, `from`, `to`, `bucket_seconds`,
`buckets` (column count), `available`, `unavailable_reason`, `paths`, `groups`,
`file_events`, `unreadable_file_events`, `truncated`, `truncated_total`,
`capture_gap`.

- `paths[]`: `{path, group, total, heat}`. `heat` is sparse
  `[bucket_index, count]` pairs in ascending index order; `total` is their sum.
  Sorted by `group`, then `path` (byte order). An event naming N distinct paths
  adds 1 to each. At most 2000 paths: over the cap the 2000 highest `total` are kept (ties
  by group then path), `truncated` is `true` and `truncated_total` is the Heat
  of the dropped paths.
- Paths of an event: `file_path`, `path` or `file`, else the keys of a Codex
  `changes` map, else, for a payload with `tool_name: "apply_patch"`, the file
  headers of its patch text (`input`, as in the Codex rollout
  `custom_tool_call:apply_patch`, or `tool_input.command`, as in the Codex hook's
  `PreToolUse`/`PostToolUse`). The headers read are `*** Add File: `,
  `*** Update File: `, `*** Delete File: ` and `*** Move to: ` (a move names its
  source and its destination). Only newline-terminated header lines count, so a
  header cut by truncation is no path. Together with those headers, for an
  `apply_patch` payload with an `output` (the Codex rollout
  `custom_tool_call_output:apply_patch`, or the hook's `PostToolUse`), the
  files its `output` lists after a line `Success. Updated the following files:`
  at the start of the text or of a line: each following line `A <path>`,
  `M <path>` or `D <path>`, up to the first line of another form (an empty
  path is skipped). An `output`
  beginning with `{` is the older JSON wrapper `{"output":"…", …}` and its
  `output` string is read; a wrapper cut by truncation is read up to its last
  complete `\n` escape. Here too only newline-terminated lines count, and a
  failure output (`apply_patch verification failed: …`, a timeout) lists no
  files. A move is listed as `M <destination>`. A `PostToolUse` names the
  paths of its headers and of its `output` together, each once. Each event
  counts on its own: one Codex patch observed by both the rollout and the hook adds Heat once
  per event that names the path, as a Claude Code edit adds 1 for `PreToolUse`
  and 1 for `PostToolUse`. These rules are this route's only;
  `/artifacts/files` is unchanged.
- Resolution: a path under a root of the repository's current graph workspaces
  is repository-relative and slash-separated, with `group: ""`; the innermost
  containing root wins, so an edit in another (or a nested) worktree of the same
  repository merges with it. A relative captured path is taken relative to the
  event's own worktree root (rejected if it escapes the root). Any other path
  (a worktree no longer listed, or an edit outside the repository) keeps its raw
  captured text, with `group` set to the event's own worktree identity value
  (`worktree_id`, else `jj_workspace_id`, else `unknown`).
- `groups[]`: `{id, label, resolved}` for each `group` present, resolved first;
  unresolved groups carry the label `Outside known worktrees`.
- `file_events`: in-scope file-category events counted; `unreadable_file_events`
  is those whose payload yields no path (for example a record captured in
  minimal mode, an `apply_patch` call whose every header, and every file its
  `output` lists, was cut by truncation,
  or a Codex `custom_tool_call_output:apply_patch` that failed or whose every
  listed file was cut by truncation). They add no Heat.
- `capture_gap` has the Timeline meaning.

An absolute path under the event's own `root_alias` is first mapped onto that
event's canonical root, and the usual innermost-root rule then applies. This is
text comparison only: the daemon makes no filesystem calls on captured paths,
which are untrusted. Without an alias, including on events captured before the
field existed or with a symlink below the root, such a path stays under `Outside
known worktrees`.

Privacy: `path` values are display values, readable in `balanced` and `full`
like other graph labels; balanced-mode capture truncates long payload strings at
240 runes, so such a path arrives ending in `…` and is returned verbatim. The
same truncation applies to `apply_patch` text: in practice only the first file
header (rarely the second) survives, so a multi-file Codex patch's call text
heats its first file and not the rest. An `output` file list (the rollout's or
the hook `PostToolUse`'s) is cut the same way, usually after a few files. In
`full` mode every header and listed file is read. In `minimal` mode paths are
digests on disk, so the response is `available: false`, `unavailable_reason:
"minimal"`, with empty `paths` and `groups`, and no spool day is read. Group ids are identity values and follow the privacy mode.

Read bound: the Projection's identity-day index names the day files holding the
repository (and workspace) identity; only those UTC days overlapping
`[from, to)` are read, so cost is bounded by the window, not spool size. Exact-ID
duplicates keep their first record, as in Timeline. The scan stops promptly when
the client abandons the request.

#### File-linked Activity errors (additive)

Activity responses additionally carry `error_paths` (empty array when none) and
`omitted_error_paths`. These are independent of `paths`/Heat: a qualifying error
observation in any category with an explicit path can appear without contributing file Heat.
Each entry is `{path, group, total, signatures, omitted_signatures}`. Signatures
are `{key, total, counts}` where `key` is the existing canonical Error Signature
and `counts` contains ascending `[bucket_index, count]` pairs in the same window.
Only paths carried by the error event itself are attributed, including recognized
apply-patch input/output paths; no temporal or cross-event inference occurs.
Unlike Error Signature path summaries, the overlay reads these explicit fields
for qualifying errors in any category, including tool and shell. A stored path
may name a directory or attempted patch target; attribution is not proof of a
file mutation or defect. Non-error, non-file observations are excluded before
aggregation deduplication.
Source/category/name/class identity uses the existing error qualification and
normalization. Repository/workspace, half-open window and canonical-ID filters
match Heat. `total` includes omitted signatures; each retained signature's counts
are exact. Keep at most 2000 error paths by descending total then group/path, and
20 signatures per path by descending total then key. Omission fields count
omitted paths/signatures in the full loaded window, not in a brushed subrange.
The original Heat fields, ordering/caps, minimal-mode unavailable gate and scan
day bounds are unchanged. Aggregation memory still scales with matching history.
Older daemon responses omit these fields; clients must show overlay unavailable,
not claim zero errors. Recurrence is at least 2 observations of the same signature
on the same resolved group/path in the selected buckets; it is not retries,
root cause, or evidence that the file is defective.

### GET /artifacts/file-sessions (additive)

Returns an array of derived file-observation summaries, never null. Fields:
`workspace_kind`, `workspace`, `path`, `source`, `session_id`, `events`,
`first_time`, `last_time`, `last_event_id`. Workspace kind/value selects the first
nonempty `worktree_id`, `jj_workspace_id`, or `cwd`; otherwise `unknown` and empty.
Repository names and repository IDs never substitute for workspace scope.
Rows group exact kind/value/path/source/session strings across all indexed history.
They sort by latest event time descending then the full tuple ascending. Latest
receipt ID uses time then ID; missing IDs remain empty. Existing projection ID
deduplication applies; ID-less admissions each count.

Only file-category observations contribute. Extraction selects the first nonempty
string `file_path`, `path`, or `file`; otherwise it takes sorted keys of a `changes`
object, excluding exact `{sha256,len}` privacy digests. It never resolves paths or
reads disk. Supported write-tool starts, ends and failures all count as events,
not edits. `/artifacts/files` retains its existing behavior and shape.

Balanced privacy can yield opaque scope digests and ellipsis-truncated paths;
minimal capture often has no readable paths. Empty results do not prove absence
of activity. Equal recorded strings do not prove physical-file identity, conflict
or simultaneous activity. The Files client excludes unknown scopes, missing
sessions and ellipsis-ending paths from shared-path badges. Cross-kind and nested
CWD scopes are not comparable. A session can appear in multiple scopes.

This disposable projection is never spooled. Additional memory grows with unique
scope/path/source/session tuples; the full response and snapshot derivation are
unbounded by history size. Client paging uses one loaded snapshot for stability.
The route uses the standard local API origin guard. Exact receipt inspection uses
GET /attention/event?id= and can be unavailable for missing IDs or records.
### GET /worktrees (additive)

`GET /worktrees` returns 200 with `Cache-Control: no-store` and a JSON array,
never null, ordered by `last_time` descending, then `repo_id`, then
`worktree_id`. `GET /worktrees/{id}` returns the same object plus `commits`.
Other methods are 405 and a disallowed Origin is 403 (the standard local API
origin guard). Both handlers are read-only: they combine the Capture Engine
projection with the last observation made by the reconcile loop and run no git,
except the single bounded compare of the detail route (see Commits).

Fields (a key marked optional is absent when empty): `repo_id`, `worktree_id`
(both in the current privacy mode's form: the raw git common dir and worktree id
in `full`, sha256 hex otherwise; the id is the lookup key and the detail route
also accepts any alias, raw or digest), `label` (optional, readable worktree root
path when a registered workspace is known), `first_time`, `last_time`,
`sessions` `[{source, session_id, first_time, last_time, events}]` (latest 200 by
`last_time`, ascending by `first_time`), `sessions_total`, `paths` (lexically
smallest 500, ascending), `paths_total`, `paths_saturated` (optional, true when more than 20,000 distinct paths were seen: `paths_total` is then a lower bound and the list still holds the smallest 500), `signal_events`, `meta_events`, `marks`
`[{kind, session_id?, time, event_id}]` (latest 200, ascending), `marks_total`,
`marks_available`, `state`, `outcome` (optional), `state_reason` (optional),
`default_target_ref` (optional, `main` or `master`), `head` (optional full
commit id; last observed for gone worktrees), `ahead`, `behind`, `dirty`
(optional, absent when unknown), `last_observed` (optional). Arrays are never
null.

Signal versus meta (D95): `signal_events` counts the allowlist `file`, `tool`,
`shell`, `prompt`, `session`, `error`, `permission`. `meta_events` is counted
separately and never affects `first_time`, `last_time`, sessions or paths;
`message` events are neither, so message-only history makes no row. `paths`
include files named by Codex `apply_patch` patch headers and result summaries.
Caps never hide size: each capped list has a `_total`. When one row merges
lifetimes recorded under several privacy modes and a contributing list was
capped, `sessions_total`, `paths_total` and `marks_total` can count an identity
once per mode: they are upper bounds, never below the retained distinct count.

Marks use the kinds `worktree_add`, `worktree_remove`, `commit`, `push`,
`pr_create`, `pr_merge`, from `git worktree add|remove`, `git commit`,
`git push` and `gh pr create|merge` shell commands. A mark attaches to the
worktree that issued the command, not to the one it names. Commands that carry
`--dry-run`, `--help`, `-h` or (for push) `-n`, and commands directly followed
or directly preceded by `||`, produce no mark; a mark records that the command ran, not that it
succeeded. Commands whose execution static analysis cannot establish (an
`if`/`for`/`while` body, a `case` arm, a function body, a quoted `$( )` region,
or a command joined by `&&`/`||` to an earlier one in a list that is not the
last) produce no mark.

- `full` mode: the exact command is in `raw`, with the full exclusions above.
  It is the sole source of verified self-merge and of commit/merge evidence.
- `balanced` and `minimal`: the Claude Code adapter appends allowlisted phrases
  to the summary of a successful (`PostToolUse`) Bash/Shell event, for example
  `ran shell tool: git commit, git push`. Phrases are in command order, deduped,
  carry no arguments and follow the same exclusions. `interrupted`, failed and
  `will run` summaries carry none (only a completed `ran` run does). When `raw` is absent the projection derives
  display-only marks from `PostToolUse` summaries (`shell tool: ` grammar);
  when `raw` is present it wins, so nothing is counted twice. Marks are command
  observations by the issuing session, not proof of a commit in that worktree:
  conditional successors, `git -C other` and commits that fail under `; true`
  are best effort. Summary-derived marks never feed `LastCommitMark`,
  `LastMergeMark` or `landed`/`never_diverged` classification; `pr_merge_mark`
  landing proof stays full-only. Forged summaries from `ingest` claiming source
  `claude-code` are accepted by design (local-first).
- History captured before this change has no suffix and reports no marks
  outside `full`. The change is additive to the summary text: no
  `schema_version` bump. Rollback: suffixed history stays in the spool and an
  older reader simply ignores the suffix.

The row is keyed by the worktree path, so `marks`, `sessions` and `paths` span
every lifetime of that path; classification uses only the current lifetime. `marks_available` is true when the current privacy mode is `full`
or the row already carries marks; it reflects the current mode, so in `full` mode
over history captured earlier in `balanced` it is true although no marks exist
for that period. Otherwise marks are not evidence of absence.

`state` is one of `open`, `landed`, `never_diverged`, `gone`, `unknown`. For
`gone`, `outcome` is `landed`, `abandoned`, `never_diverged` or `unknown`.
`state_reason` (optional) is one of `repo_unregistered`, `graph_unavailable`,
`graph_stale`, `no_default_target`, `unborn_head`, `compare_failed`,
`never_observed`, `primary_worktree`, `worktree_unavailable`, `pr_merge_mark`.
`worktree_unavailable`: git still lists the checkout but its state cannot be read
(permissions, corrupt index); it is never settled as gone until the path is
confirmed missing. `ahead`, `behind` are present only after a successful compare
and absent for the primary checkout, unborn heads and `no_default_target` /
`compare_failed` rows; `dirty` is absent while unavailable. The primary checkout is
`unknown`/`primary_worktree`.

Limitations, stated plainly:

- `landed` means reachable from the default branch. A squash or rebase merge
  leaves different commit ids and shows as `open`. Once such a worktree is gone,
  it is `landed` with reason `pr_merge_mark` only when the worktree's current
  lifetime ran a verified self-merge (full mode only; summary-derived marks never prove landing): a plain `gh pr merge` with no
  PR selector and no `--auto` as the last step of a command that exited 0.
  Other `gh pr merge` commands (a PR number, URL or branch, `--auto`) never
  prove landing; otherwise it reads `abandoned`.
- `never_diverged` means no divergence was observed by the daemon and no commit
  mark exists, so it depends on the daemon having run.
- A reset to main after divergence reads as `landed`.
- A head that was removed by gc or whose branch was deleted cannot be compared:
  the row is `gone` with outcome `unknown` and reason `compare_failed`.
- Historical rows from different privacy modes that resolve to the same
  registered workspace are merged into one row; rows that cannot be resolved stay
  separate and mode-segmented (ids in the form they were recorded).

Commits (detail route only): `commits` is always an array, never null, and is
non-empty only when `state` is `open`. Items are
`{commit_id, time?, subject?, session_id?, attribution}` for the commits ahead of
the default target, newest first, capped at 200, computed for that one worktree
under a 5 second bound. `session_id` is chosen by session time window plus a 10
minute trailing grace and is absent when no window covers the commit.
`attribution` is always `time_join`: a timing coincidence, not causality or
proof that the session made the commit. List items never contain `commits`.

Host-private state: the reconcile loop is the sole writer of
`~/.agentfirehose/worktree-states.json` (directory 0700, file 0600, atomic
writes, written in every privacy mode, raw absolute paths, at most 2000 records).
It is what lets a vanished worktree be classified as landed, abandoned or never
diverged. It sits beside `graph-roots.json` under the same rules: never part of
the spool, the live stream, an export or any API response. This route adds
optional fields and routes only; there is no `schema_version` bump and the event
envelope, spool, export and privacy semantics are unchanged.

### Cancellation of session and trace reads

Session and trace HTTP history reads use the request context during spool scans,
matching other cancellation-aware read endpoints. An abandoned request stops at
cooperative scanner checkpoints and does not emit partial history or an error
response to the disconnected client. Healthy response shapes, ordering,
deduplication, view allowlists, not-found 404 and genuine read-error 500 behavior
are unchanged. Cancellation does not preempt blocked filesystem operations or
bound complete-history memory; graceful daemon shutdown does not cancel these
request contexts. Capture admission is independent.

### Session autopsy

`GET /sessions/{id}/autopsy[?source=S]` is an additive route: a report of one
session derived per request from its Captured Events. Never cached or spooled, no
`schema_version` bump; event, spool, export and privacy semantics are unchanged.
Same loopback and origin restrictions and cancellation behavior as
`/sessions/{id}`. 404 (`no events for session`) for an unknown session or source;
400 when two sources share the id and `source` is not named (the body lists them).
Both answers come from the daemon's index, which follows other processes' spool
writes within about a second on the most recent days and within about 10 seconds
on older ones. Until then a new session can be 404, and late events, or a second
source that should cause the 400, can be missing from the report.

The body is `{session_id, sources, title?, first_time, last_time, events,
grouping, turns, unassigned?, files, errors, end, unknowns}`; arrays are never
null. A turn is `{index, id?, id_field?, state, first_time, last_time, events,
bracketed_events?, asked, reply?, tools, steps, omitted_steps?}` (turn key
`turn_id`, else `prompt_id`; `index` 0 is `unassigned`). `asked` and `reply` are
`{event_id, status, text?}`, text cut at 2000 runes. `tools` are `{name, calls,
failed, no_result}`; `steps` are `{event_id, time, category, summary, outcome?}`,
at most 40 per turn. `files` are `{path, calls, failed, turns}` (file-tool
activity, not a diff). `errors` are `{key, summary, count, recurred, turns,
event_ids}` for this session only, `event_ids` capped at 20. `end` is `{state,
event_id?, name?, summary?, time, open_calls}`. `unknowns` are `{code, detail,
count}`. `grouping`, `state`, `status`, `outcome` and unknown `code` are open sets
that may gain values. `outcome: ended` means a result was captured, not that the
command worked. A digest is never returned as text, but `title` and summaries are
stored summaries and show what the timeline shows. An error `key` is the Error
Signature key of `GET /errors`, so in minimal mode it can end in the first 16
characters of the `error_class` digest.
