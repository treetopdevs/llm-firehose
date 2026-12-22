# T3 thread links, slice one: look up the T3 thread for a Claude session

Status: built on 2026-12-22 (see Build record at the end). Branch `feat/t3-thread-links`, from
`origin/main`. Source of ported code: local branch
`explore/t3-integration-workflow` (read with `git show`; do not merge or rebase
it).

## Question answered

"This Claude session needs me. Which T3 thread do I go to?"

```
$ firehose t3 thread 22222222
thread 11111111-1111-4111-8111-111111111111
  claude-code session 22222222-2222-4222-8222-222222222222
  last opened 2026-12-22T14:03:11Z (resume)
  ~/.t3/bin/t3 thread show 11111111-1111-4111-8111-111111111111
```

(The home directory is printed expanded; `~` is only for this document.)

The user copies the session id (or its first 8 characters, which the TUI prints
as `session XXXXXXXX` in its event detail breadcrumb) and gets the thread id
plus the T3 command that opens its state. Firehose prints that command and never
runs it.

It covers every Claude thread whose `query.open` record is still in T3's
provider logs, including delegated and project threads.

## Measurements (this host, 2026-12-22, aggregates only)

T3 nightly `0.1.16-nightly.20261209` was the last desktop start recorded; the
installed `t3` CLI reports `0.1.18-nightly.20261222`.

- Provider logs: about 320 files, 507 MiB, numbered rotations, oldest mtime 5.9
  days (one observation, not a known retention rule). 305 thread log families:
  60 UUID-named, 245 slug-named (delegated and project threads).
- Every Claude `query.open` record carries the full thread id in its own
  `providerSessionId`:
  `provider-session:provider-instance:<instance>:thread:<percent-encoded thread id>:<uuid>`.
  606 of 606 opens had this shape. For UUID-named logs it equals the file name
  (442 of 442); for slug-named logs it agrees with the name's prefix (164 of
  164).
- Recovered that way: 218 sessions in 180 threads (73 sessions in UUID logs, 145
  in slug logs). All 180 decoded thread ids exist in T3's `statev2.sqlite`.
- `t3 thread show <delegated id> --messages 0` exits 0. `t3` was not on the
  login shell's `PATH`; the launcher is `~/.t3/bin/t3`.
- A scratch Go program reading every log and testing each line for
  `query.open` took 0.16 to 0.6 s, about 10 MB peak resident, at load average
  above 100. These were warm-cache runs (the files had just been read by another
  script); a cold read was not measured. Longest line of any kind in any thread
  log: 65290 bytes.
- From the first planning pass, not rerun: of 233 `claude-code` sessions with a
  `permission` row in the spool (290 daily files, far longer than the logs
  reach), only 9 appear in today's logs (8 UUID threads, 1 delegated). The logs
  cover days, so older sessions get no answer.

## Designs compared

| | A: envelope fields (the branch) | B: read provider logs at lookup time | C: read T3's database at lookup time | D: hook records `T3CODE_THREAD_ID` in a host-private file |
|---|---|---|---|---|
| Frozen surfaces | Adds `t3_thread_id`, `linked_session_id` to the envelope and schema, a `Validate` rule, link events in spool, stream and export, and a route. Additive by the wording of `docs/contracts.md`, **not approved by the owner** | None | None | None, if the file stays outside spool, stream and export |
| History after T3 rotation | Kept in the spool for links captured while an engine was running (24 h backfill on first sight) | Lost with the log. A live or resumed session writes a new `query.open` | Kept by T3: rows back to 2026-11-03 | Kept by Firehose, from install onwards |
| Privacy modes | Two ids persisted in every mode, including `minimal`; needs a privacy clause | Nothing persisted; same output in every mode | Nothing persisted; opens a database that also holds prompts and messages | Ids persisted outside the spool in every mode, including `minimal`; needs a stated rule |
| Daemonless use | Needs the TUI or daemon to have run the source | Yes | Yes | Yes (the hook writes the file itself) |
| Replay | Replays duplicate ids after rotation; projection dedupes, spool and export keep them | Same files, same answer | Current state only | Not replayable from any source |
| Other costs | Conflicts with main; watcher, cursor and config changes | Reads about 500 MiB per lookup; T3 log format is internal | No SQLite in the Go std lib (new dependency, or `/usr/bin/sqlite3`); unversioned schema that moved from `state.sqlite` to `statev2.sqlite` | Changes the capture path (must never break the agent); writes state; relies on an environment variable seen on this host but not documented to us |

**Recommendation: B for slice one.** It needs no approval, is read-only,
persists nothing, ports proven parsing, and covers every thread type the logs
hold. C and D only add history older than the logs (C also titles); that is an
owner question (Q1). A is not buildable now.

## Scope

A new CLI command. No daemon route, no config key, no persisted state, no spool
access, no change to capture.

```
firehose t3 thread [--provider-dir DIR] [--json] SESSION
```

- `SESSION`: a native Claude session id, or a prefix of at least 8 characters.
  Required.
- Flags go before `SESSION` (std `flag` parsing).
- `--provider-dir` default: `$T3CODE_HOME/userdata/logs/provider`, else
  `$HOME/.t3/userdata/logs/provider`.
- Opt-in is the command itself. Nothing reads T3 logs unless the user types it.

## Files

| File | Change |
|---|---|
| `internal/t3links/t3links.go` (new) | Pure reader: directory to links. Standard library only, imports nothing from capture |
| `internal/t3links/t3links_test.go` (new) | Reader tests |
| `internal/t3links/testdata/` (new) | The branch's `claude-sessionId.txt` and `claude-resume.txt` byte for byte, plus two newly captured sanitized lines (see Fixtures) |
| `internal/cli/t3.go` (new) | `T3Thread(args []string, getenv func(string) string, home string, w io.Writer) error` |
| `internal/cli/t3_test.go` (new) | Command tests |
| `cmd/firehose/main.go` | `case "t3"` (only the `thread` subcommand) and one usage line. It sits after `config.Load`, which only reads |
| `docs/adapters.md` | Short "T3 Code thread lookup" section: not a capture source, what it reads, limits |
| `README.md` | One command line |

Estimate: about 400 changed lines excluding fixtures.

## Data shapes

```go
type Link struct {
    ThreadID   string    `json:"thread_id"`
    Source     string    `json:"source"`      // always "claude-code"
    SessionID  string    `json:"session_id"`
    Evidence   string    `json:"evidence"`    // "sessionId" or "resume", of the latest open
    ObservedAt time.Time `json:"observed_at"` // latest query.open for this pair
}

type Result struct {
    Links          []Link `json:"links"` // never null
    SkippedRecords int    `json:"skipped_records"`
}

func Read(dir string) Result
```

- One row per (thread, session) pair. A thread can hold several sessions; a
  session under several threads prints them all.
- Order: `observed_at` newest first, then thread id, then session id.
- `--json` prints the filtered `Result`. An object leaves room for fields later.
- Text output is the block shown above, one per link. No match prints
  `no T3 thread found for session X`, plus one line with the skipped-record
  count when it is above zero, so a T3 format change does not read as "not in
  T3".
- A prefix that matches several sessions prints every matching link, each with
  its full session id, and exits 0.
- The next-step line uses `<t3 home>/bin/t3` when that file exists, else `t3`,
  where `<t3 home>` is `$T3CODE_HOME`, else `$HOME/.t3`. `--provider-dir` never
  changes which program is suggested. The home the logs came from is passed as
  `--base-dir` unless it and `<t3 home>` are both `$HOME/.t3`. When the directory is not inside a T3 home, a note
  replaces the command (added after the PR review). The thread id needs no
  quoting (rule 6).

## Reading rules

Port the decode chain of the branch's `t3Parser.ParseLine` and the file-name
matching of `t3Thread` (including `.log.N` rotations) from
`internal/capture/t3.go`. Do not port `event.Event` construction, `sink.Admit`,
warning events, cursors or `event.ValidT3ID`.

1. Immediate children of `dir` only, regular files only (no symlinks). Read
   every `events.<key>.log[.N]` except `events._global.log`.
2. Read newline-terminated lines only; a partial last line belongs to a writer
   still writing. Use `bufio.Reader.ReadSlice`, not `bufio.Scanner`, whose
   64 KiB default stops at the first long line and silently drops every later
   link. Discard a line longer than 1 MiB (16 times the longest observed) and
   carry on, so memory stays bounded.
3. Skip lines without the bytes `query.open` before any JSON decode.
4. Accept only `provider=claudeAgent`, `protocol=claude-agent-sdk.query`,
   `kind=protocol`, `direction=outgoing`, `stage=decoded`,
   `payload.type=query.open`.
5. Session: exactly one of `options.sessionId` and `options.resume`, a UUID.
6. Thread: from `providerSessionId`, split on `:` into exactly
   `provider-session`, `provider-instance`, instance, `thread`, encoded id,
   uuid; percent-decode the encoded id once (that is T3's thread id, which may
   itself still contain `%3A`). The result must be 1 to 512 bytes of
   `[A-Za-z0-9:%._-]`, because it is printed to a terminal inside a command.
7. UUID-named file: the file name is the thread id (the branch's proven rule).
   A `providerSessionId` that is absent or fails rule 6 is ignored: the record
   links by file name and is not counted. If it passes rule 6 and names another
   thread, skip and count it. Slug-named file: rule 6 is the only source, and a
   failure is counted. Do not try to reproduce T3's file-name slug.
8. `SkippedRecords` counts an accepted `query.open` that yields no link (rule 5
   or 7), undecodable JSON, and a missing `[RFC3339Nano]` prefix.
9. Keep only thread id, session id, evidence and time. No other option or
   payload value leaves the parser.

Failure behavior: a missing or unreadable directory gives an empty result and
exit 0, with no warning. A file that vanishes during rotation or cannot be read
is skipped. Usage errors (short or missing prefix, unknown subcommand, extra
arguments) exit non-zero.

## Privacy behavior

| Mode | Behavior |
|---|---|
| `minimal` | Same output. Nothing is captured or persisted. `privacy.Redact` leaves `session_id` readable in every mode, so the id to look up is available |
| `balanced` | Same |
| `full` | Same. Raw T3 records are never stored or printed |

The output is a host-local derived view: it goes to the user's terminal, never to
the spool, stream or export. Delegated thread ids can contain agent-chosen task
labels, so real ids never go into committed files.

## Tests to write first (each red before its code)

Fixtures: the two branch log fixtures replaced the whole `providerSessionId`
with a placeholder, so they exercise only the UUID-file path. Capture two more
real lines, one delegated and one project thread, keeping every key, the
`providerSessionId` structure and its percent-encoding, replacing every id and
label with placeholders and omitting unrelated options as the branch did. Check
the result by eye before committing. No invented shapes. Negative cases mutate
copies.

`internal/t3links`:

- `TestReadClaudeStartAndResume`: each branch fixture in a UUID-named file
  yields one link with the right thread, session, evidence and time.
- `TestReadTakesThreadFromProviderSessionID`: the delegated and project lines in
  slug-named files yield the once-decoded thread id.
- `TestReadRejectsUnsafeOrDisagreeingThreadID`: in slug-named files, `%1b` or a
  space after decoding, wrong segment count and a placeholder id are counted and
  not linked. In a UUID-named file, a `providerSessionId` naming another thread
  is counted and not linked, while a wrong segment count links by file name and
  is not counted.
- `TestReadIgnoresOtherProvidersProtocolsAndStages` (from
  `TestT3DiscriminatesBeforeDecodingPayload`): no links, no skip count.
- `TestReadCountsAmbiguousSessionIdentifiers`: both keys present, neither, a
  path as id, a broken JSON line containing `query.open`.
- `TestReadFollowsRotations`: `.log.1` links; `.log.backup` and
  `events._global.log` are neither linked nor counted.
- `TestReadSkipsPartialLastLine`: no link until the newline is written.
- `TestReadContinuesPastVeryLongLines`: filler lines of 200 KiB and 2 MiB ahead
  of the fixture line; the link is still found.
- `TestReadKeepsLatestEvidenceAndManyToMany`.
- `TestReadMissingDirectoryIsEmpty`: non-nil empty `Links`, zero count.
- `TestReadSkipsSymlinks`.

`internal/cli`:

- `TestT3ThreadFindsSessionByPrefix`.
- `TestT3ThreadRejectsShortOrMissingPrefix`.
- `TestT3ThreadPrintsEveryAmbiguousPrefixMatch`.
- `TestT3ThreadIsQuietWhenT3Absent`: exit nil, no error text, `--json` gives
  `"links":[]`.
- `TestT3ThreadJSONKeys`: exactly the keys above.
- `TestT3ThreadPrintsLauncherPath`: `<t3 home>/bin/t3` when present, else `t3`.
- `TestT3ThreadNoMatchReportsSkippedRecords`: the count line appears only when
  the count is above zero.
- `TestT3ThreadProviderDirDefaults`: flag, then `T3CODE_HOME`, then home.

## Live check

No daemon is needed, so nothing touches port 4517 or `~/.agentfirehose`.

1. `go build -o <scratch>/firehose ./cmd/firehose`.
2. A script collects every session id that appears in an accepted `query.open`
   in the real logs, then runs the binary once per id with `HOME=<scratch>/home`
   and `--provider-dir` pointing at the real log directory, using `--json`.
3. The script compares the printed session-to-thread pairs with a read-only
   `/usr/bin/sqlite3 -readonly` query of `statev2.sqlite`
   (`orchestration_v2_projection_provider_threads`: `thread_id` and every
   `nativeThreadRef.nativeId` inside `payload_json`). Every pair whose session
   the database knows must agree. Report counts only, never ids. Planning run of
   the same join: 212 of 212 known pairs agreed, out of 218.
4. Time one lookup. Judge by user plus system CPU (expect well under 1 s);
   wall-clock on this loaded host is not a threshold.
5. The same command with an empty scratch `HOME` and no flag or `T3CODE_HOME`:
   exit 0, no error, and `HOME` is still empty afterward.
6. Run the printed command once by hand with `--messages 0` on one existing
   thread, discarding the output. It is a read; create and send nothing.

Then the gate:

```
<scratchpad>/gate.sh <worktree>
```

No `rust` argument: `src-tauri` is unchanged.

## Out of scope

- Any envelope, schema, spool or export change.
- A daemon route, a config key, TUI or desktop display, and a list-all mode. A
  `GET` route is the next step once a view wants the data; it would be an
  additive local API change.
- Reading T3's database (Q1).
- Deep links. The branch saw a `t3-thread://` form only as text returned by T3's
  own tools, and nothing shows the OS opens it.
- Codex and other providers.
- Dispatch, replies or any action into T3.

## Decisions

1. **Read at lookup time from provider logs.** No frozen change, nothing
   persisted.
2. **CLI command, not a route.** It works with no daemon, adds no frozen surface,
   and no view consumes a route yet.
3. **No config key.** Typing the command is the opt-in. A key would also appear
   in `GET /config`, and there is no background reader to switch on.
4. **No capture source.** Links are not events. This drops the branch's watcher,
   cursor, ownership-lock and config-update changes.
5. **New `internal/t3links` package**, outside Capture, that a later route can
   call unchanged.
6. **No cache and no early exit.** A full scan is fast enough, and stopping at
   the newest match would hide a second thread.
7. **Thread id from the record, not only the file name.** This is what covers
   delegated and project threads.
8. **Accept an 8-character prefix.** That is the short form the TUI prints.
9. **Print `t3 thread show <id>`** with the launcher path. It turns an opaque id
   into a next step without Firehose acting on T3.

## Owner questions

- Q1: Logs cover only days. Should a later slice reach older sessions? Options:
  read T3's `statev2.sqlite` (C: SQLite dependency or system `sqlite3`, internal
  schema); have the Claude hook record `T3CODE_THREAD_ID` in a host-private file
  (D: writes state from the capture path); or remember what B has looked up in
  a disposable host-private file (only helps sessions looked up before their
  log rotated).
- Q2: Is running the command enough opt-in, given that it finds the default T3
  directory by itself, or should a config switch gate it?

## Challenged

- **The "known gap" was wrong.** The first plan said delegated and other
  non-UUID threads (145 of 216 sessions) could not be resolved, because only the
  log file name had been used. Each `query.open` record carries the full thread
  id in `providerSessionId`. Coverage goes from UUID threads only to every
  Claude thread in the logs; the unsupported-family counter, decision "UUID
  threads only", and most of the case for reading the database are gone. The
  earlier "UUID in the name is not a thread id" finding is true and irrelevant.
- The branch fixtures are not value-preserving for `providerSessionId`, so two
  new sanitized lines are required.
- Added design D (hook environment variable), which the first plan did not
  consider.
- Added a terminal-safety check on the thread id and a 1 MiB line cap (the first
  plan had no cap).
- Trimmed the list-all mode; the size estimate went from 500 to 400 lines.
- The old owner question about remembering links past rotation is folded into Q1.
- The printed command: `t3` is not on the login `PATH`, so print the launcher
  path. It was run once for a delegated thread and exited 0.
- Live check: replaced the 2 s wall-clock gate, and the "throwaway thread" step
  that would have created something in T3.

## Build record

Deviations from the plan above:

- The two new fixtures also replace the record timestamp with a placeholder.
- `TestReadIgnoresOtherProvidersProtocolsAndStages` mutates the branch fixture
  instead of porting the branch test's bodies: those do not contain
  `query.open`, so rule 3 would drop them before any discrimination ran.
- Rotations of the global log (`events._global.log.N`) are excluded too.
- `cmd/firehose/main.go` calls `cli.T3`, which checks the subcommand, so the
  usage error has a unit test.
- `docs/contracts.md` is unchanged: there is no new route or response field.

Live check (counts only):

- 218 sessions from the real logs, each looked up with the built binary: 218
  pairs in 180 threads, none without a link, `skipped_records` 0.
- Against `statev2.sqlite`: 212 of the 212 pairs whose session it knows agree.
- One lookup over 507 MiB: 0.30 to 0.32 s user plus system CPU, warm cache.
- Empty `HOME`: exit 0, "no T3 thread found", `HOME` still empty.
- A printed `thread show ... --messages 0` command exited 0, run once.

Review fixes (Codex review of 3af2a60; all nine findings held):

- An empty or null `resume` or `sessionId` counts as present, so a record with
  both keys is skipped and counted.
- A `providerSessionId` needs a non-empty instance and a trailing UUID, as
  rule 6 says.
- The launcher path is single-quoted when it is not a plain shell word.
- Text output reports write errors.
- A log is read only if the opened file is the regular file `Lstat` sees, so an
  entry swapped for a symlink after listing is not followed.
- Tests added or tightened for latest-open order in both directions, a long
  record that must be read, `--json` session filtering and command dispatch.

Live check rerun after these fixes (counts only; the logs had grown):

- 221 sessions, 221 pairs in 182 threads, none without a link,
  `skipped_records` 0.
- 214 of the 214 pairs whose session `statev2.sqlite` knows agree.
- One lookup: 0.22 to 0.25 s user plus system CPU, warm cache.
- Empty `HOME`: exit 0, `HOME` still empty.
- With a stub launcher under a `T3CODE_HOME` containing a space, the printed
  line ran through `sh -c`. A real printed command with `--messages 0` exited 0.
