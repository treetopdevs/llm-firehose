# Adapter guide

Every capture path produces the same normalized envelope (`internal/event`):

```json
{
  "id": "…", "time": "…", "capture_time": "…",
  "source": "claude-code", "agent": "claude",
  "session_id": "…", "prompt_id": "…", "call_id": "…",
  "category": "shell", "name": "PostToolUse:Bash",
  "severity": "info", "summary": "Bash completed",
  "cwd": "/repo", "repo_id": "/repo/.git", "worktree_id": "/repo",
  "payload": {
    "tool_name": "Bash", "phase": "end", "status": "success",
    "duration_ms": 4652
  },
  "raw": "…"
}
```

Optional source-native correlation fields (`upstream_event_id`, `prompt_id`,
`message_id`, `parent_id`, `request_id`, and `sequence`) survive the spool,
export, API, and clients unchanged. `transport` records how the observation
arrived and `source_version` is present only when the source supplied or the
adapter actually observed it. See [adapter-capabilities.md](adapter-capabilities.md)
for fidelity and deliberate-filter coverage.

Categories: `session, prompt, message, tool, file, permission, shell, error, meta`.
Severities: `info, notice, warn, error`.

Every normalized Observation crosses Capture Admission before it reaches a
viewer: validate, enrich workspace identity, apply the active privacy policy,
append one canonical record, then update disposable Projections and bounded
Live Subscriptions. There are two host paths into that same sequence:

1. **Push Admission** — producers run `firehose emit --source <name>` with the
   raw payload on stdin. A reachable daemon parses and admits it. Transport
   failure or a daemon `5xx` persistence failure falls back to lightweight
   One-shot Admission; an authoritative parse/validation rejection (`4xx`)
   never causes a second local write.
2. **Engine Sources** — Codex durable files and the process watcher run as
   supervised Capture Engine Sources. Both the daemon host and daemonless TUI
   use the same source construction, and both persist their observations to
   the spool before Projection or live delivery. A crash-safe OS lock grants
   active Source ownership to only one host; concurrent viewers remain
   reconcile-only until the owner exits.

The spool remains the local history. Presentation queries deduplicate exact
stable IDs; physical replay records remain in spool export. A slow live client
is disconnected on queue overflow and brackets its replacement subscription
with durable history snapshots.

## Claude Code (deep)

`firehose install claude-code` merges hook entries into
`~/.claude/settings.json` (a `.bak` backup is written first; existing hooks
are preserved; reruns are idempotent, and rerunning from a different binary
path — e.g. a source build, then Homebrew — replaces the earlier Firehose
hooks instead of duplicating them). Each Firehose-owned command hook is
asynchronous and pipes its JSON payload to
`hook-forward --source claude-code`, which always returns neutral success,
never makes a policy decision, and records a best-effort warning when the
spool remains writable.

Firehose installs the event families `SessionStart`, `UserPromptSubmit`,
`PreToolUse`, `PostToolUse`, `PostToolUseFailure`, `StopFailure`,
`PreCompact`, `Notification`, `SubagentStop`, `Stop`, and `SessionEnd`. All
are fixture-proven except `PreCompact`, whose inherited metadata-only mapping
awaits a real capture. Tool-name matchers are added only to the three tool
hooks. Other documented hook families remain visible coverage gaps until a
genuine payload is captured. `WorktreeCreate` is filtered because merely
registering that hook replaces Claude's built-in worktree implementation and
requires a path result; `FileChanged` is filtered until a bounded filename
watch list is configured.

The safe payload is an explicit metadata allowlist: native
prompt/turn/message/tool/agent IDs, permission mode, effort, tool
name/phase/status/duration/interruption, notification type, file path for
file tools, and the hook's `session_title` (Claude Code's own short name for
the session, so local views can name it; never a prompt body). `StopFailure`
retains only Anthropic's documented bounded API error class, mapping future
unknown values to `unknown`. Prompt text, assistant text, tool
arguments/results, notification bodies, transcript paths, detailed error
text, and elicitation values remain only in
`raw`, so balanced/minimal persistence drops them. A successful `Bash`/`Shell`
summary additionally carries allowlisted lifecycle phrases (`ran shell tool: git
commit, git push`) and nothing else from the command; everything else stays in
`raw`. `Bash` tools map to
`shell`; file tools map to `file`; a single failing tool is `warn` severity,
while `StopFailure` maps to the `error` category as a session-level failure.

### Claude local OpenTelemetry (supplemental)

`firehose install claude-otel` adds an opt-in Claude settings environment block
for OTLP `http/json` logs and metrics at the daemon's loopback
`POST /v1/logs` and `POST /v1/metrics` endpoints. It refuses to overwrite any
existing user, process, or managed exporter, endpoint, protocol, header,
certificate, or other OTel setting (values identical to Firehose's own block
are not conflicts, and a partial identical block is completed). The refusal
names the endpoints already in use. To switch deliberately, run
`firehose install claude-otel --replace` (or `POST /install/claude-otel` with
`{"replace": true}`, which the desktop app offers on a conflict): the user's
`~/.claude/settings.json` is first copied to a timestamped
`settings.json.pre-otel-*.bak`, then every telemetry key is replaced by the
Firehose block. Managed settings are never overridden. It never edits shell
profiles and does not enable content-bearing telemetry options.

To keep an existing collector instead of replacing it, run
`firehose install claude-otel --forward` (API: `{"forward": true}`). Claude can
export logs and metrics to only one endpoint each, so Firehose becomes that
endpoint and tees the untouched request bodies to the collector. Only
loopback `http/json` OTLP destinations are forwarded; settings that cannot be
preserved (headers, certificates, protobuf/grpc, non-`otlp` exporters, remote
hosts, Firehose's own address) are refused with the offending key named, and
`--replace` remains the explicit alternative. The user's settings are backed up,
their original telemetry keys are saved in the host-private
`~/.agentfirehose/otel-forward.json` (mode 0600, re-read live by the daemon),
and `firehose uninstall claude-otel` restores them. Forwarding is
best-effort and at-most-once: it never delays the exporter, a bounded
per-signal queue drops the oldest batch when the collector stalls, and the
first failure of an outage surfaces as a `meta`/`warn` `otel_forward_error`
event. While the daemon is down, forwarded telemetry is not delivered.

The receiver limits request size, record count, attribute count, and retained
string size. Malformed individual records return exporter success and create a
bounded warning instead of retry pressure. It allowlists correlation IDs,
model/request/tool/hook metadata, latency, byte counts, tokens, cost, and the
four locally observed usage metrics. All resource attributes, identities,
prompt/response/body fields, and raw OTLP are discarded in every privacy mode.
OTel enriches the hook stream only while the daemon is available.

## Codex (deep)

Codex has two complementary observational transports:

- The engine tails `~/.codex/sessions/**/rollout-*.jsonl` through the reusable
  `internal/durablejsonl` core. On first activation it baselines existing
  files without importing history. Per-file offsets and parser context are
  checkpointed only after successful Admission, so lines written while
  the daemon is down are recovered at least once after restart. Partial
  records wait for completion; truncation, replacement, and rotation reset
  only the affected cursor. A corrupt checkpoint is quarantined, safely
  re-baselined, and surfaced as a warning instead of disabling capture.
  Rollouts are authoritative for streaming assistant commentary.
  A rollout belongs to the session in its first `session_meta`. A subagent
  rollout then copies its parent's `session_meta`, which is skipped; the
  child's `session_meta` event carries the parent thread id in `parent_id`.
- `firehose install codex` merges all current lifecycle, permission,
  compaction, subagent, and tool hooks into user-wide `~/.codex/hooks.json`.
  It preserves existing hooks, writes `hooks.json.bak`, and is idempotent;
  Firehose hooks from a previous install path are replaced, not duplicated.
  Codex requires a separate trust review in `/hooks`. `firehose doctor` fails
  this check when Codex sessions started in the last 24 hours but no hook event
  arrived. Both `firehose` and
  bundled `firehosed` expose a fail-silent `hook-forward` command that always
  returns `{}` and falls back to One-shot Admission if the daemon is down.

Rollouts map prompts, assistant messages, turn lifecycle, commands, patches,
searches, MCP/functions/custom tools, outputs, and errors. They also surface
token/context usage and rate-limit/credit state, plus safe model, effort,
approval, permission, collaboration, and sandbox settings. Tool starts and
ends preserve `turn_id` and `call_id`. Output is normalized to a top-level
string before privacy filtering.

Newer rollouts can deliver chat via `item_completed`. These events retain
their existing meta category, item identifiers and metadata summary.
For `UserMessage` and `AgentMessage` only, text parts are joined with
newlines into `payload.message` before privacy filtering. The assistant
phase, when observed, distinguishes commentary from a final answer.
Existing spooled items without text stay unchanged.

Duplicate `response_item` messages, reasoning/encrypted reasoning, instruction
bodies, and complete world-state contents are skipped. World state emits only
changed section names and the full/update flag. Unknown meaningful record
types produce one adapter-drift warning per type.

Hook and rollout observations both remain in the spool. Live and session
presentation coalesce exact IDs and correlated observations within five
seconds while keeping start and completion phases separate.

Rollout events preserve the rollout timestamp as both `time` and
`source_time`, and separately stamp `capture_time`. If a daemon stops after a
spool append but before advancing its cursor, restart may replay the same
stable ID into the append-only spool; rebuilt/live Projections count that ID once
and still ingest later lines written while the daemon was down.

## OpenCode (deep)

`firehose install opencode` writes `~/.config/opencode/plugin/agent-firehose.js`.
The plugin subscribes to the OpenCode event bus and forwards each event through
the exact binary that installed it using
`hook-forward --source opencode`. The forwarder is fail-silent, and desktop
installs do not depend on a separate `firehose` binary being on `PATH`.

The generated plugin is driven by the same mapped/filtered manifest lists as
the Go parser. It drops `message.part.delta`, text/reasoning/step-start
parts, and nonterminal tool updates before spawning a process, forwards
mapped event families, and forwards at most one observation per unknown
native type per plugin run. The Go adapter turns that observation into a
bounded `adapter.unknown_event` warning.

The mapped shapes are proven against the sanitized real OpenCode 1.18.10 bus
captures in `internal/adapters/opencode/testdata/` (its README documents
provenance and the families still awaiting a real capture). Every event
carries the bus `id` as `upstream_event_id`, the plugin-injected `directory`
as `cwd`, and a `source_time` whenever the payload nests one
(`properties.time`, `info.time.created/completed/updated`).

Mapping highlights: `session.created`/`session.updated`/`session.status`/
`session.idle`/`session.diff`/`session.deleted` → session (`session.updated`
adds cumulative tokens and cost; errors → error), `message.updated` →
prompt/message by role with message/parent IDs and — once a finish reason
appears — tokens and cost, tool parts → shell/file/tool once they reach a
terminal state with the model's `callID`, duration, and exit code,
`step-finish` parts → message with per-step tokens/cost/snapshot, `patch`
parts → file with changed-file count and snapshot, `permission.*` →
permission, `file.edited` and `file.watcher.updated` → file. Tool arguments,
outputs, titles, prompt text, and session titles remain only in full-mode
raw input and are never copied into summaries or payloads; file paths are the
deliberate exception so the timeline can say which file changed.

## Antigravity (deep)

Antigravity CLI (`agy`, Gemini CLI's successor for individual accounts)
documents a five-event hook contract — `PreToolUse`, `PostToolUse`,
`PreInvocation`, `PostInvocation`, `Stop` — configured in the shared
`~/.gemini/config/hooks.json`. The parser maps all five families
(`internal/adapters/antigravity`, fixtures from a real agy 1.1.10 capture);
the installer wires only the three post-only events.

**Hook payloads carry no event-name field.** Pre/PostInvocation shapes are
byte-identical, so the event family is only knowable from which hook
registration fired. Each installed hook therefore tags its registration
explicitly: `hook-forward --source antigravity --event <name>`, carried to
the daemon through the additive `event` parameter on `POST /emit`. Payloads
arriving without an event name are rejected rather than guessed.

`firehose install antigravity` merges a single Firehose-owned
`"agent-firehose"` group into `hooks.json` (a `.bak` backup is written first;
every existing key — other tools' hook groups included — is preserved;
invalid JSON is refused; reruns are idempotent). Tool events use
matcher+hooks nesting while `PostInvocation`/`Stop` entries are flat hook
configs, matching the documented file shape. `PreToolUse` and `PreInvocation`
are deliberately never installed: Antigravity hooks run in-band, and
`PreToolUse` output is a permission *decision* (allow/deny/ask) — Firehose
never sits in a decision path. `Stop` is installed because the fixture
corpus records live proof that a neutral, no-`decision` response never
blocks termination, which is exactly what `hook-forward`'s `{}` returns.

The safe payload is a metadata allowlist: `conversationId` (session),
model name, tool name, step index, phase/status, invocation counters,
termination reason, and idle flag. `run_command` maps to `shell`;
`view_file` maps to `file` with its `AbsolutePath` arg as `file_path` (the
deliberate exception, following the Claude adapter); `list_dir` stays a
plain tool because its path routinely points into internal stores. Command
lines, tool summaries/actions, error text, and the
`artifactDirectoryPath`/`transcriptPath` pointers into Antigravity's
internal `brain/` store never enter summaries or payloads — they survive
only in full-mode `raw`. An error-populated `PostToolUse`/`Stop` has not
been observed in the wild (agy 1.1.10 left `error` empty even for a failing
command); those branches are proven by value-substituted real fixtures and
await genuine captures.

Coverage gaps versus the shelved classic Gemini CLI adapter (11 hooks):
Antigravity exposes no session start/end, notification, compression, or
tool-selection events, and no local OTel route exists (`enableTelemetry` is
Google-bound only). Unknown event names surface as bounded
`adapter.unknown_event` drift warnings.

## Process watcher (shallow)

The viewer polls `ps` every 2 s for known agent binaries (`claude`, `codex`,
`opencode`, `aider`, `agy`, `gemini`, `cursor-agent`, `copilot`, `goose`,
`amp`) and emits `agent-start` / `agent-stop` session events. Agents already
running when the viewer starts are baselined silently.

## Generic ingest — bring your own agent

Two options, no Go required:

```sh
# stream NDJSON (a full envelope per line passes through; any other JSON
# object is wrapped as a meta event; a line that is not JSON is skipped)
my-agent --log-json | firehose ingest

# or emit a single event
echo '{"source":"my-agent","category":"shell","summary":"ran make"}' \
  | firehose emit --source my-agent
```

If a serialized record exceeds 8 MiB after privacy filtering, `firehose ingest`
stores a warning, continues reading, then exits with status 1. It reports the
number of recorded events separately from oversized records and identifies the
first affected input line. Keep the original input. A warning cannot recover
the missing content, and retrying the entire stream can duplicate other events.
Normal privacy filtering and importing an existing warning both count as
successful imports.

Manual `firehose emit` also exits with status 1 if the event exceeds the
spool limit and only a warning was saved. This applies both through the
daemon and when writing locally. Installed `hook-forward` commands keep
returning a neutral decision so capture cannot interrupt the agent.

## T3 Code thread lookup

Not a capture source: it admits no events and nothing is added to the spool,
stream or export. `firehose t3 thread SESSION` answers which T3 Code thread ran
a Claude Code session, so you know where to go when that session needs you.

```sh
firehose t3 thread 22222222        # a session id, or its first 8+ characters
```

- Flags go before `SESSION`: `--provider-dir DIR` and `--json`.
- It reads `events.*.log[.N]` in `--provider-dir`, else
  `$T3CODE_HOME/userdata/logs/provider`, else `~/.t3/userdata/logs/provider`,
  and only when you run the command. It keeps the thread id, session id, start
  or resume evidence and time of each Claude `query.open` record, persists
  nothing, and behaves the same in every privacy mode.
- It prints the `t3 thread show` command and never runs it. The command names
  the T3 home the logs came from, unless only `~/.t3` is in use. For logs copied out
  of a T3 home it prints a note instead, because the install is unknown.
- Limits: only Claude sessions, and only while T3 still has the log, which
  covers days rather than the whole spool history. The log format is internal
  to T3; records it cannot read are counted and reported when nothing matches.

## Writing a deep adapter in Go

1. Create `internal/adapters/<name>` with a `Parse([]byte) (*event.Event, error)`
   (return `nil, nil` to skip noise) — write the failing tests first from real
   captured payloads.
2. Wire it into `Emit` in `internal/cli/cli.go` (push model) or add a watcher
   goroutine in `cmd/firehose/main.go` (tail model).
3. Add a `doctor` check in `internal/install/doctor.go` and, if setup is needed,
   an `install` step in `internal/install/install.go`.
