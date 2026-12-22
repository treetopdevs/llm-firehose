# Codex hook fixtures

These five payloads were captured on 2026-07-24 from Codex 0.144.5 on macOS
arm64 in a disposable `CODEX_HOME`: `SessionStart`, `UserPromptSubmit`,
`PreToolUse`, `PostToolUse`, and `Stop`. Transport: Codex lifecycle hook
commands (the JSON payloads Codex hands to its configured hook command, as
forwarded via `firehose hook-forward --source codex-hook`), captured before
passing through the adapter under test. Trigger: a short
purpose-authored task — "Use the shell tool to run pwd, then report the
path." — run to completion in the disposable session. Paths and session
identifiers were replaced consistently after capture; field names and
event-specific payload shapes are unchanged.

The prompt string in `user_prompt_submit.json` and the assistant message in
`stop.json` are retained verbatim as a deliberate, documented deviation from
the blanket prompt/response replacement step of the fixture protocol: both are
purpose-authored capture-run text written specifically for the disposable
session and contain no user content. Tests assert on that text.

The other documented lifecycle names do not fire deterministically in a short
disposable task. Their tests intentionally exercise only the common hook
envelope instead of claiming fabricated event-specific payloads as captures.

`post_tool_use_apply_patch.json` was added on 2026-12-22 from a `PostToolUse`
payload captured in November 2026 and stored by a `full`-mode spool. Ids, paths
and the patch body were replaced; field names, field order and the response
header are unchanged.

`post_tool_use_bash.json` was added on 2026-12-22 from a `PostToolUse` payload
in the same kind of spool. Ids, paths, the command and the output were replaced;
field names, field order and the bare-output form of the response are unchanged.

No capture has both an exit status header and `error:` in its output, so the
`Parse` tests for that case replace only `tool_response` in a captured payload.
The `failed` unit test cases are invented text on header lines that follow Codex
`exec_command` and `shell_command` records. They are not hook captures.

No failed command has been captured. The minimal-summary test for a failed
`exec_command` replaces only `tool_response` in `post_tool_use.json`; the failed
`Bash` case is `post_tool_use_bash.json` as it stands, which the `error:`
heuristic marks failed.
