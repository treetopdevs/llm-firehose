# Daemon / UI compatibility

The desktop shell, the TUI, the CLI, and the daemon ship separately-updatable
pieces held together by two versioned contracts (docs/contracts.md):

- **`schema_version`** — the event envelope. Currently **1**.
- **`export_version`** — the export format. Currently **1**.

## The rule

Every client probes `GET /health` before consuming events and compares
`schema_version` with the version it was built against:

- **Equal** → compatible. Proceed.
- **Different** → refuse to render events; tell the user to update the older
  side. The desktop shell shows a blocking banner (`src/compat.ts`); the Go
  client exposes `Health.SchemaVersion` for the same check.
- **Absent/0** → pre-versioning daemon; treated as version 1.

Minor version drift between app and daemon (`version` in `/health`) is fine
as long as `schema_version` matches — new optional envelope fields do not
bump the schema version, and consumers must ignore unknown fields.

## Matrix

| App (shell) | Bundled firehosed | schema_version | Works with daemon… |
|---|---|---|---|
| 0.1.x | 0.1.x | 1 | any daemon reporting schema 1 (or none) |
| 0.2.x | 0.2.x | 1 | any daemon reporting schema 1 (or none); the workspace graph needs 0.1.3+ (graph routes). Against a 0.1.3 daemon, graph names fall back to short digests and repositories are not remembered across restarts outside full mode |
| 0.3.x | 0.3.x | 1 | any daemon reporting schema 1 (or none). Both routes below are new in 0.3.0. `GET /errors` enriches Session Score error motifs with cross-session signature details; against a 0.2.x daemon the score still groups motifs from locally mirrored keys, and only that enrichment is unavailable. The Activity Map needs `GET /workspace-graph/activity` and is unavailable against a 0.2.x daemon. The rest of the app is unaffected |
| 0.4.x | 0.4.x | 1 | any daemon reporting schema 1 (or none). The desktop install flow's "keep existing collector and forward" / "replace existing telemetry" choices send options to `POST /install/claude-otel`, which a 0.3.x daemon ignores: it answers the same 409 conflict and nothing is changed. Forwarding itself runs in the daemon, so it needs a 0.4.x `firehosed` (restart the brew service after upgrading). The rest of the app is unaffected |
| 0.5.x | 0.5.x | 1 | any daemon reporting schema 1 (or none). `GET /worktrees` and `GET /worktrees/{id}` are new in 0.5.0 and feed the Fleet and Project views and the TUI Worktree rung. Against a 0.4.x daemon they answer 404: Fleet and Project show an "older daemon" notice instead of worktree lanes, and the rest of the app is unaffected. Restart the brew service after upgrading to get them |
| 0.6.x | 0.6.x | 1 | any daemon reporting schema 1 (or none). `project_id` and `project_label` on workspace-graph repositories and `primary` on workspaces are new in 0.6.0. Against a 0.5.x daemon they are absent: the desktop names each repository by its `label`, worktrees of a repository that does not scan can still show as separate unavailable rows, and a repository with tool-specific Git config (Tower, git-flow, GitHub Desktop) still fails to scan. Restart the brew service after upgrading to get the consolidated projects |
| 0.7.x | 0.7.x | 1 | any daemon reporting schema 1 (or none). `root_alias` on captured events is new in 0.7.0 (additive within schema 1): an older daemon does not record it, so files captured through a symlinked workspace root stay under `Outside known worktrees` in the Activity Map. The in-memory Activity Map index and coalesced workspace-graph scans also run in the daemon; restart the brew service after upgrading to get them |
| 0.8.x | 0.8.x | 1 | any daemon reporting schema 1 (or none). Conditional HTTP caching (`ETag` / `If-None-Match` / `304 Not Modified`) on snapshot read routes is new in 0.8.0: against a 0.7.x daemon those routes answer `200 OK` as before without ETag revalidation. Daemon resource optimizations (warm projection snapshot cache, WAL durable cursors, tiered seen index, native process watcher, and SSE-driven attention backoff) run in `firehosed`; restart the brew service after upgrading to get them |
| 0.9.x | 0.9.x | 1 | any daemon reporting schema 1 (or none). Transcripts and synchronized chat playback require the new `view=transcript` session API in 0.9.0. If you run the Homebrew service, upgrade and restart `firehose` as well as upgrading the desktop app. Codex prompts and progress text from completed items are captured going forward under the selected privacy mode. Older sessions can only replay text already saved. |
| 0.10.x | 0.10.x | 1 | Assignment outcomes use optional session report fields for paths, exit codes and repeated commands. Upgrade and restart the daemon to see these details. Review decisions and assignment links stay in the desktop app profile. |
| 0.11.0 | 0.11.0 | 1 | any daemon reporting schema 1 (or none). In 0.11.0, `/doctor` also reports `codex hooks` as failing when the hooks are configured but Codex is not running them; a 0.10.x daemon still reports them as configured. Restart the brew service after upgrading to get the check in the desktop app. `firehose who` reads existing routes and works with a 0.10.x daemon. |
| 0.11.1 | 0.11.1 | 1 | Same compatibility as 0.11.0. The T3 Code launch fix requires only a desktop update. |

Add a row per release (release runbook §0).

## Invariants updates must never break

- Updating the app must not touch `~/.agentfirehose/` (spool, config). The
  bundle contains no spool paths; all state lives in the user's home.
- The daemon restarts independently of the UI: killing either side never
  corrupts the other. Capture falls back to direct spool appends when the
  daemon is down (contracts.md client rules).
- Old spool files stay readable: envelope evolution is additive within a
  schema version; removals/renames require a version bump plus a reader
  that understands both versions.
