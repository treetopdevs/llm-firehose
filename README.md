# Agent Firehose

A local-first developer tool that shows a live, structured timeline of what AI
coding agents are doing on your Mac. Like a Twitter firehose, but for agent
activity: fast, scrollable, information-dense, readable.

```
AGENT FIREHOSE  ● LIVE  1,204 events  NEEDS YOU · 1 · approve Run: rm -rf build
│ claude   ▂▄▆█▄▂ ▂▄         │         4s working   ran Edit on auth.go
│ opencode ▂▂  ▄▂     █▌     │         1m NEEDS YOU approve Run: rm -rf build

10:04:12 │ claude   ▸ prompt: "fix the login bug"                   …/dev/app
     :15 │ claude   $ ran: go test ./...
     :19 │ codex    ■ patched router.ex, health.ex                  …/dev/api
     :20 │ opencode ? permission requested: Run: rm -rf build
     :21 │ claude   ■ ran Edit on auth.go ×3                        …/dev/app
? help · n needs you · esc workspace · l lanes
```

Everything runs on-device. No backend, no accounts, no telemetry. Nothing is
shared unless you join a [room](#share-a-room-with-one-or-two-others).

## Install

**Before upgrading to 0.9.0**, check your Codex capture setting. As soon as
the updated engine runs, it saves new prompts, progress messages and replies
from completed items, even if you never open Transcripts. Balanced (the
default) saves up to 240 characters per message. Full saves the message when
the record fits within 8 MiB. Local history and exports can include this text.
To keep only digests of new message bodies, choose **Minimal** in Settings
or run `firehose privacy minimal` before upgrading. Changing modes or
downgrading leaves existing history and exported copies intact.

macOS / Linux via Homebrew (installs `firehose` and `firehosed`):

```sh
brew uninstall --cask firehose 2>/dev/null   # only if you installed the old cask (pre-0.1.3)
brew install treetopdevs/tap/firehose
brew services start firehose   # optional: run the capture daemon in the background, at login
```

Desktop app (macOS, Apple Silicon or Intel):

```sh
brew install --cask treetopdevs/tap/agent-firehose
```

Or from source: `git clone` this repo, then `go build ./cmd/firehose` and put the
binary on your `PATH`.

Then wire up the agents you use:

```sh
firehose install claude-code   # merges hooks into ~/.claude/settings.json (backs it up first)
firehose install claude-otel   # optional local-only Claude usage/diagnostic stream (--forward keeps an existing collector)
firehose install codex         # adds lifecycle/tool hooks; review trust in Codex /hooks
firehose install opencode      # writes a plugin into ~/.config/opencode/plugin/
firehose doctor                # verify everything is wired
firehose t3 thread 22222222    # which T3 Code thread ran this Claude session (see the adapter guide)
firehose                       # open the live view
```

Codex assistant messages need no hook: the engine durably tails
`~/.codex/sessions`. Installing Codex hooks adds lifecycle, permission, and
tool observations without replacing rollout message streaming.

## The daemon

The capture engine can run as a long-lived local daemon host that serves a
localhost API (default `127.0.0.1:4517`):

```sh
firehose daemon            # run the engine: watchers, spool writes, local API
firehosed                  # same engine as a dedicated binary (used as the desktop sidecar)
firehose status            # is it running? which version/schema?
```

When the daemon is running, `firehose emit` (and every installed adapter)
routes payloads through it, and the TUI consumes its live stream instead of
running the engine in process. When it isn't, push adapters use the same
One-shot Admission sequence and the TUI runs the same engine and Sources
locally, including durable Codex and process capture. Capture never depends
on the daemon being up. An OS lock grants Source ownership to exactly one
daemon or daemonless host per user; additional viewers reconcile the shared
spool without duplicating source observations and inherit ownership when it
is released. Live clients bracket replacement streams with durable history
snapshots when a bounded stream disconnects. The API surface
(events, live SSE stream, sessions, doctor, export) is documented in
[docs/contracts.md](docs/contracts.md).

## The desktop app

A Tauri shell in [apps/tauri-desktop](apps/tauri-desktop) wraps the engine
for non-terminal users with a native source-list sidebar, light and dark
appearance following the system, one kept time range across views, Back and
Forward history (`[` / `]` or toolbar buttons), and select-then-open rows with
an optional inspector. **All projects** is the landing view (expandable project
rows matching the sidebar with needs-you and working worktrees), alongside
**Needs you** (sessions waiting on you within the last 24 hours). Each project
opens with a segmented view switcher — **Lanes** (worktree lanes leaving and
rejoining the default branch, sessions as beads, commits as ticks), **Graph**
(read-only workspace ancestry), **Map** (file-activity treemap and scrubber),
**Events** (scoped timeline), and **Sessions** (worktree sessions and **Score**
detail, pairing a tool call's request and response) — while `Esc` clears a
selection before ascending. Secondary views (**Files**, **Doctor** with its
warning badge and one-click adapter install, **Settings**, and **More** lenses:
loops, strata, court, handoffs, loom, ecosystem, and replay) stay out of the
way until opened. The All projects and Project views need a daemon that serves
`GET /worktrees` and degrade to a notice against an older one. It bundles
`firehosed` as a sidecar and spawns it when no daemon is already running — a
daemon you run yourself always wins.

**Chat replay.** Choose **Transcripts** in the sidebar to read the selected
thread or the most recent one. Find threads by name, project or agent.
Step through messages or choose a reading pace and press **Play**. For
the original timing alongside tool activity, open **Score** and turn on
**Transcript**. Both views read saved text on demand.
Claude Code hooks provide prompts and final replies in full
mode. Codex can also provide progress messages. Balanced mode shortens
long Codex text and minimal mode keeps no message bodies. Saved text can
appear in exports. Changing privacy modes affects future capture only.
Older Codex sessions may have only final replies. Replay never imports
missing history.

**Actions.** Click a repository's **Actions** button, or right-click / press `.`
(also `ContextMenu` / `Shift+F10`) on a worktree, lane, bead or session in Fleet
or Project, to open one shared action menu: open in
Terminal or VS Code, reveal in Finder, copy a hardened `git diff` command, copy
a Claude Code or Codex resume command, register a repository root, and prune
stale worktree entries. Each action is your own click, runs a fixed command on a
validated path (macOS openers only; other platforms report unsupported), and
never steers an agent. The copied diff disables pagers, external diff, textconv
and submodule recursion. Prune shows the exact stale entries, requires
confirmation, and removes only the listed git administrative records under
`.git/worktrees` (never branches or working directories, never following
symlinks, never anything that changed since you confirmed). Worktrees on
removable volumes should be locked (`git worktree lock`) so they are not
treated as stale.

Under **workspace**, register a local Git or JJ root or select one observed by
the running capture engine. Graph edges represent actual revision parents;
workspace labels show current checkout positions. Select a workspace to inspect
its sessions, compare revision sets, or open its scoped Timeline. Timeline
supports source/session/category filters, older history, pause/resume, and
navigation back to the graph. Pausing the display never pauses capture.

Discovery stays inside repositories you register and repositories agents have
worked in; there is no disk crawl. Both are remembered across restarts in every
privacy mode. The graph shows readable repository and workspace names, branches,
commit messages and file paths in every mode (see [Privacy modes](#privacy-modes)).
A repository seen only in history captured under minimal or balanced mode before
this behavior existed has no recoverable path; register it once. Git and JJ must
be installed locally for their respective views
(JJ fixtures are verified with 0.45.1). JJ scans do not snapshot working copies:
the interface labels recorded state and warns about unsnapshotted changes.
Graph failures retain a visibly stale snapshot. No graph action merges,
rebases, deletes a workspace, fetches a remote, or approves an agent request.

```sh
scripts/build-sidecar.sh                    # compile firehosed into the sidecar slot
pnpm -C apps/tauri-desktop install
pnpm -C apps/tauri-desktop tauri dev        # develop
pnpm -C apps/tauri-desktop tauri build      # package (.app / .msi / AppImage)
```

Packaging for macOS, Windows, and Linux is validated in CI
([desktop workflow](.github/workflows/desktop.yml)); signing and the update
feed are documented in the [release runbook](docs/release-runbook.md).

See the [attention guide](docs/attention.md) for signal rules, capture limitations,
and notification behavior. All projects is the landing view; Needs you stays one
click away in the sidebar with its live count, and capture warnings move to the
Doctor badge.

## Supported sources

| Source | Depth | How it works |
|---|---|---|
| Claude Code | deep | asynchronous metadata-only hooks forward through a fail-silent local command |
| Claude Code OTel | supplemental | opt-in loopback request/usage metadata; identity and content are discarded |
| Codex | deep | crash-safe durable rollout tail plus optional lifecycle/tool hooks |
| OpenCode | deep | manifest-filtered plugin forwards high-signal bus events and bounded drift warnings |
| any process | shallow | process watcher emits start/stop for known agent binaries |
| anything else | generic | pipe NDJSON into `firehose ingest`, or call `firehose emit` |

## The viewer

- **live mode** pins to the bottom; `space` pauses and counts unread events
- a **session band** above the feed shows one line per live session: agent, a
  sparkline of events per 30s over the last 5m, time in its current state as a
  **dwell bar** against a hairline at 5m and full at 10m (a session waiting
  past the line is the one you forgot), the engine's state, and what it last
  did; sessions that need you come first, longest wait first
- rows print the clock and workspace only when they change, use one glyph per
  category (`?` shows the legend), and reserve color for warn, error, and
  needs-you; under the default privacy mode a workspace prints as the first
  eight digits of its digest
- `[` and `]` go back and forward through where you have been, restoring the
  view and the selected row; `n` opens the next session that needs you, longest
  wait first; `g` returns to all activity. Filters and the lane window stay as
  set across every move
- four **altitudes** (workspace › worktree › session › call), one glyph grammar: `esc` clears a selected row, then ascends to the **workspace**
  matrix (one row per workspace, one column per agent, each cell a sparkline,
  state glyph, and session count); `enter` on a cell descends into a session
  view scoped to it, with the scope kept in the header as a breadcrumb;
  `enter` on a row descends to the **call**
- `w` opens the **worktree** list from the session or workspace view: one row
  per worktree with columns REPO, PATH, BRANCH, SESS, LIVE, LAST and STATE, in
  a stable repo-then-path order; `enter` narrows the session view to that
  worktree's sessions among the **loaded** events (the recent history window,
  not the full spool); `esc` ascends one rung (session, worktree list,
  workspace). Without a daemon STATE shows `–` (ahead/behind/landed
  classification lives in the daemon); an older daemon without `/worktrees`
  shows an explicit unavailable line; BRANCH is not captured yet and shows `–`
- `l` switches the strip above the rows between the band and **lanes**: wall
  time across with now at the right edge, one lane per session, tool calls
  drawn as spans, and gaps left blank as the idle signal; `-` and `+` zoom the
  window between 1m and 1h
- `f` cycles category filter (session/prompt/message/tool/file/permission/shell/error/meta)
- `a` cycles source filter, `/` searches summaries
- the **call** view is a designed table, not a payload dump: start and end
  paired by call id with the duration, capture latency when the source
  supplies its own clock, ids, then the request and the response as key/value
  tables with privacy digests shown as a short hash and a length
- `t` hides the working directory column, `e` exports the current view to NDJSON
- bursty repeats coalesce into one row with a `×N` counter
- adapter failures and unparseable lines surface *in the timeline* as `meta/warn` events
- an engine state is only trusted while it is plausible: a needs-you state is
  kept for 24h and a working state for 30m past the session's last report;
  idle and done are judged on the last event alone, so a daemon restart that
  stamps every old session idle does not make them live

## Files changed in several worktrees

```sh
firehose room preview                # this repository; add a path for another
```

It lists files that two or more of your worktrees have each changed and not yet
merged, measured from where each branch left `origin/main`. "Changed separately"
does not mean a merge will conflict, and the comparison is only as fresh as your
last `git fetch`.

`preview` sends nothing.

## Share a room with one or two others

Two or three people working in the same repository can see which files they have
both changed, while each keeps their own agents and their own logins. One of you
hosts, and everyone needs [Tailscale](https://tailscale.com), or one of you runs
a [relay](#without-tailscale) instead.

```sh
# the host, in a terminal that stays open
firehose room host --addr "$(tailscale ip -4):4518"
# the host, once for each person, themselves included
firehose room invite sam

# everyone
firehose room join             # paste the invitation
firehose room share PATH       # shows what would be sent, then asks
firehose room run              # leave this running
firehose room status           # who else has changed what you have changed
```

- **What is shared:** the names of changed files, branch names, commit ids, and
  which agents were active in the last day and when. Never file contents, diffs,
  prompts, replies, commit messages or folder locations. `firehose room preview
  --json` prints exactly what is sent.
- **How it travels:** encrypted, to the host you were invited by. The invitation
  holds the host's public key. Without a relay, nothing is sent to any other machine.
- **Who sees it:** everyone in the room, and the host. An invitation is a key that
  works for whoever holds it, so send it privately, and make one for each machine.
- **Keeping names out:** list them in `.firehose-room-ignore` in the repository
  (gitignore style: `*`, `**`, a leading `/` and a trailing `/` only). If a rule
  cannot be understood, nothing in that repository is shared.
- **Which repositories:** ones with an `origin` that has a main branch, fetched in
  full. If another repository is later put at a shared path, it is not shared.
- **Stopping:** `unshare` and `leave` remove your data from the host. The host can
  `revoke NAME`. The host drops a repository 72 hours after its last
  update. If the host is asleep, `unshare` and `leave` say so, and its copy stays
  until it wakes or that time is up. Each
  member's machine also keeps the room as last seen, in
  `~/.agentfirehose/room/state.json`, so copies others already have cannot be
  taken back.
- **What it cannot tell you:** an overlap does not mean a merge will conflict, and
  no overlap is not proof of safety.
- **If others cannot connect,** the host should allow `firehose` through their
  firewall. `firehose room host` says so when it notices.

### Without Tailscale

A relay on a server with a public address can introduce you to each other. It uses
[libp2p](https://libp2p.io) and needs no accounts and no other service.

```sh
# on the server; it prints RELAY
firehose room relay --addr PUBLIC_IP:4001
# the host; it prints KEY, and invitations now go through the relay
firehose room host --relay RELAY
# on the server again: stop it with Ctrl-C, then start it letting that room in
firehose room relay --for KEY
```

Open port 4001 on the server for UDP and TCP. Everything else works as above.

- **Direct when possible.** The relay introduces two machines, and they then try to
  connect directly, which tells each the other's internet address. Some routers and
  mobile networks prevent it, and the relay then goes on carrying the connection. `firehose room run` says which it is.
- **What the relay can see:** the internet addresses of the people in the room, when
  they connect and how much they send. It cannot read names or files: that is
  encrypted between you and the host.
- **Who can use it:** only the rooms named with `--for`. Someone without an invitation
  is turned away before reaching the room.
- **No public network.** You are not listed anywhere, and your addresses on local
  networks are not passed on.
- **Corporate networks** may block it, directly and through the relay.

## Privacy modes

Firehose is a local, open-source tool whose capture engine and API are
loopback-only, so when privacy and
usefulness conflict on your own machine it favors usefulness. Privacy modes
control what **captured history** keeps: the event spool, the live event stream
and exports. Local views and host-private state are not redacted: the workspace
graph shows readable names and paths, and repository roots you register or that
agents work in are kept in `~/.agentfirehose/graph-roots.json` (mode 0600) in
every mode.

Show or change the mode with `firehose privacy` (applies live to a running daemon; the
desktop app has the same switch under Settings):

```sh
firehose privacy         # show the current mode
firehose privacy full    # minimal | balanced | full
```

Or set it in `~/.agentfirehose/config.json` (`{"privacy_mode": "balanced"}`):

- `minimal` — payload values stored as `{sha256, len}` digests only
- `balanced` (default) — payload strings truncated to 240 chars, raw payloads dropped
- `full` — everything, including raw source payloads and raw local paths
  (`cwd`, repository and worktree identities) in captured events

Captured events live in `~/.agentfirehose/spool/*.ndjson`. On Unix, new
spool directories and day files are private to the owner. Check permissions
on existing files, including the current day's file, on shared machines.
Deleting the directory removes your history but leaves exported copies.

## Export

```sh
firehose export -o events.ndjson    # everything captured
```

Or press `e` in the viewer to export exactly what you're looking at
(filters applied).

## Session autopsy

```sh
firehose autopsy SESSION_ID          # Markdown; --json for data, --source if two share the id
```

It reports what one session was asked, what happened in each turn, which files
file tools touched, which errors recurred, how it ended, and what was not
captured. It reads only captured events, so it never says a command worked, and
Claude prompts and replies appear only for events captured in full mode.

## Which session committed this line

```sh
firehose blame internal/tui/tui.go:120      # or :120-140, or no line for the whole file
```

It asks Git which commit last changed the line, then finds the captured session
that made the commit. Each answer says how it is known: the session printed the
commit, ran a commit with the same message, or (weakest, and labelled
"inferred") was running git at that moment. If several sessions fit, it lists
them and picks none.

The answer is about who committed the line, not who wrote it. Treat an inferred
session as a lead, not proof: a commit you make yourself while an agent is
running git can link to that agent. Most links need the command text that only
`full` mode keeps for Claude, and commits made through OpenCode, Antigravity or
the GitHub website are not linked.

## Docs

- [Platform contract](docs/contracts.md) — frozen surfaces: envelope schema, spool/export formats, privacy semantics, local API
- [Event schema](docs/event.schema.json) — JSON Schema for the normalized envelope
- [Adapter guide](docs/adapters.md) — how each adapter works and how to add one
- [Adapter capabilities](docs/adapter-capabilities.md) — transport fidelity, mapped/filtered coverage, and fixture status
- [Migration plan](docs/agent-firehose-migration-plan.md) — daemon → desktop shell → optional cloud (with status)
- [Compatibility](docs/compatibility.md) — daemon/UI schema-version rules
- [Release runbook](docs/release-runbook.md) — signing, packaging, updater feed
- [Pain review](docs/migration/pain-review.md) — Phase 4 engine decision framework
- [Cloud control plane](docs/architecture/cloud-control-plane.md) — Phase 5 design (deferred)
- [Contributing](CONTRIBUTING.md)

## License

MIT
