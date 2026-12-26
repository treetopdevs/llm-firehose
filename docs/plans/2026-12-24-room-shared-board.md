# Room, step 1: a shared board for 2 or 3 people in one repo

- **Date:** 2026-12-24
- **Status:** Slices A (`firehose room preview`), B (the room) and B2 (the room without Tailscale) built. Both B and B2 still
  need a check between two people on two networks. C is not started. [Decisions](#decisions) are signed off.
- **Base:** `origin/main` at `fe3d1ec` (0.9.0). Branch each slice from `main`.
- **Builds on:** [cloud control plane](../architecture/cloud-control-plane.md) (deferred design),
  [shared recorded files](2026-10-18-airspace-shared-files.md) (what an overlap may claim),
  [contracts](../contracts.md).

## Outcome

Two or three people work in the same Git repo, each with their own agents and their own Claude login. Without anyone
writing a status update, each person can see:

> **sam** · claude · `fix-login` · active 4 min ago
> Also changed by you: `internal/auth/auth.go` (you: uncommitted on `token-refresh`)

They see it in a terminal, and their own Claude can ask for it during a turn they started.

**Not in step 1:** prompts, replies, diffs, file contents, chat, cards, questions, transcripts, waking or steering anyone's
agent, phone app, accounts, JJ repos, a desktop panel.

## What the data says

Measured on 2026-12-24 across the real worktrees of four local repos. Paths came from Git, read-only. Each pair of
worktrees stands in for a pair of people.

| Repo | Local `main` behind `origin/main` | Pairs flagged: compare with local `main` | Pairs flagged: merge base with `origin/main` |
|---|---:|---:|---:|
| lattice | 354 commits | 741 of 741 | 9 of 45 |
| llm-firehose | 99 | 10 of 10 | 0 of 6 |
| a third repo | 290 | 2,211 of 2,211 | 134 of 1,326 |
| a fourth repo | 1,042 | 15 of 15 | 1 of 10 |

- **`GET /workspace-graph/compare` against `default_target` cannot be used as is.** It lists every difference from the local
  `main`, so a stale `main` makes everything overlap. (The API showed the same: 435 of 435 pairs in lattice.)
- **The merge base with the remote default branch works.** Pair totals are smaller there because worktrees with no unmerged
  work drop out.
- The remaining flags include shared paperwork such as `README.md`, `ci.yml` and `mix.exs`. Step 1 shows them, ranked last.
- One person's worktrees are only a proxy for several people. The [trial](#trial-and-stop-line) tests the real thing.

## The overlap rule

For each shared worktree:

`changed = uncommitted files (staged, unstaged, untracked and not ignored) + files changed from merge-base(HEAD, origin/<default>) to HEAD`

Two worktrees overlap on a file when both `changed` sets contain the same repo-relative path, counting only work the other
one does not already have.

- **Renames** count as both the old and the new path.
- **Submodules:** a pointer change counts once committed. Uncommitted ones are not read.
- **Shared commits don't count.** A branch stacked on another, or two branches built on the same unmerged one, overlap only
  where each side has its own later change. Between two people this needs the other head to be in the local clone; in slice
  B, when it isn't, every committed file counts.
- **No remote default branch, or a shallow clone without a merge base:** share uncommitted files only and say
  "committed changes unknown". Never fall back to the local `main`.
- **Order:** both uncommitted, then one uncommitted, then both committed. Within each, files that few people touch come first.
- **Wording:** "also changed by", never "conflict" or "editing right now". A missing overlap is not proof of safety, and the
  output says so when someone's data is old or partial. This keeps the promise made in the shared recorded files plan.
- The room never fetches from the remote. It shows how old the local `origin/<default>` is.

## Shape

```
your machine                                          host's machine (one of the 2 or 3)
firehosed (loopback, unchanged) --> firehose room run ==Tailscale==> firehose room host
        repo's Git data --------/          |                          (memory only)
                                           v
                          ~/.agentfirehose/room/state.json (0600)
                                /                    \
                  firehose room status          firehose mcp  <-- your own Claude Code
```

- **New `firehose` subcommands, separate processes.** `firehosed` opens no outside connection and serves nothing new. A test
  fails if `internal/daemon`, `internal/capture` or `cmd/firehosed` imports `internal/room`.
- **`firehose room run`** is the only part that talks to the host. It reads the local daemon (is an agent active, which one)
  and Git (what changed). If the daemon is off, activity is "unknown".
- **`firehose room host`** keeps each member's latest snapshot in memory. There is no history and no log of file names.
- **Standard library only,** except libp2p for [slice B2](#b2-the-room-without-tailscale), including the small stdio MCP server.

### What leaves the machine

A new struct built field by field. It must never embed or forward an event, session, worktree row or summary: event summaries
can hold prompt text, including in the default `balanced` mode.

| Field | Example | Limit |
|---|---|---|
| `schema_version` | `1` | |
| `project` | `lattice` | 64 characters, `[a-z0-9._-]` |
| `root_commit` | first commit of the remote default branch, to check it is the same repo | 64 hex |
| `last_fetch_at` | when the repo last fetched, from any remote | time |
| `partial` | worktrees were left out | 64 worktrees |
| `worktrees[].branch` | `fix-login` | 200 bytes |
| `worktrees[].head`, `base` | commit ids | 64 hex |
| `worktrees[].files[]` | `{path, status, uncommitted}` | 500 files, 1,024 bytes a path |
| `worktrees[].files_total`, `partial`, `committed_known`, `agents_known` | cap and gap reporting | |
| `worktrees[].agents[]` | `{source, last_activity}` | 8 |

The host adds the member's name, from their key, and the age of each snapshot. A name sent by the client is rejected.

**Never sent:** absolute paths, machine or user names, session ids or titles, remotes, commit messages, diffs, line counts.

Branch and file names can still reveal something ("acme-layoffs.md"). Sharing is therefore off by default, turned on per
repo, and previewable. A `.firehose-room-ignore` file (gitignore-style globs, own parser kept to `*`, `**` and trailing `/`)
removes paths before anything is sent. Their owner sees how many were hidden; others see only `partial`. A rule that can't be
understood is an error, so nothing is shared by mistake.

### Access

- **Network:** `host` requires an explicit `--addr` and accepts only loopback or Tailscale addresses (`100.64.0.0/10`,
  `fd7a:115c:a1e0::/48`). It refuses `0.0.0.0`. Everyone needs Tailscale, or the host shares that one
  machine with them. Traffic is TLS 1.3, and the invitation carries the host's public key, which the client checks before it
  sends anything. (First planned: plain HTTP inside Tailscale. But other networks use `100.64.0.0/10` too, so with Tailscale
  off the key could have gone out in clear.)
- **Keys:** `firehose room invite sam` prints an invitation holding a random 32-byte key, for one machine. It is pasted into
  `firehose room join` rather than given as an argument, so it stays out of shell history. The host stores its hash.
- **Changes made at the same time:** `host.json` and `member.json` are changed under a lock file. `run` holds the member lock
  while it uploads, so `unshare` and `leave` always reach the host after the last upload. The host refuses an upload that began before a
  deletion.
  `firehose room revoke sam` works at once and drops Sam's snapshot. What others already saw can't be taken back.
- **Requests:** key compared in constant time, any `Origin` header rejected, `Host` checked, 1 MiB body limit, 8 members,
  strict decoding with unknown fields refused. The caller's own address must be loopback or Tailscale too, and `Host` must be
  an address, so a web page can't reach the room through a hostname it controls.
- **Trust:** members trust the host. The host sees every snapshot and could alter one. That is acceptable for 2 or 3 people
  who know each other, and it is the reason Lattice is not in step 1.

### Freshness

Send on change, checked every 10 seconds, with a heartbeat every 60. Fetch the room every 5. A repository that is slow to read
is checked less often, so that reading it takes about a tenth of the time, but at least every four minutes. Keep the last snapshot when someone's laptop sleeps,
because their unmerged work still matters: show its age, drop it after 72 hours. A host restart clears the board until
members reconnect. Failures never touch capture or a coding session.

### Claude's side

`firehose mcp` is a local stdio server with one read-only tool.

`room_overlaps(paths?: string[])` returns, as JSON, who else has changed files in this repo, limited to your own changed files
unless `paths` is given. At most 50 rows, with a total and each member's data age.

- It runs only inside a turn its owner started. Nothing pushes into a session and no hook changes: hooks still answer `{}`.
- Names from other people are untrusted. Strip control characters, keep them in JSON fields, and say in the tool description
  that they are data, not instructions.
- It makes no model call and handles no Claude credentials.

## Slices

Each is one PR, tests first, and useful alone.

### A. Overlaps on your own machine (no network)

- `internal/workspacegraph`: `Unmerged(ctx, root)` returning the `changed` set, using the existing guarded Git runner and
  private Git dir so repo config can't run programs.
- `internal/room`: payload struct, limits, ignore file, overlap function (pure).
- `firehose room preview [PATH]`: overlaps among your own worktrees. `--json` prints exactly what would be shared.

**Tests:** stale local `main` produces no overlap (the 435-of-435 case); rename; stacked branches; staged plus edited;
untracked; no remote; shallow clone; over the caps; hostile file names; a golden test listing every JSON key allowed out; a
fixture whose event summaries contain a marker string that must never appear in the output.

**Done when:** `preview` on the four repos above flags no more pairs than the merge-base column, in under 2 seconds for
lattice.

**Carried to slice B:** `GET /worktrees` took 2 to 13 seconds on a real history (1,538 rows, 4 MB). Measured again on a quiet
machine it took under 0.1, so `room run` asks it once a minute.

### B. The room

- `firehose room host | invite | revoke | members | join | share | unshare | run | status | leave`.
- `join` shares nothing. `share PATH` shows the preview and asks before the first send.

**Matching:** two snapshots are about the same repository when their `root_commit` is equal, whatever each person calls it.
A repository whose first commit is unknown (no `origin`, or a shallow clone) can't be shared, and one that is replaced by
another at the same path is withdrawn, as is one whose `origin` URL changes: a private fork has the same first commit. (First planned: the host refuses a mismatch in names. That would have hidden people
who use different names from each other.)

**Tests:** wrong, missing and revoked keys; a member can't write as another; mismatched `root_commit`; bad bind address;
`Origin` and `Host` checks; oversized and unknown fields; sleep, 72-hour expiry and host restart; `unshare` and `leave`
remove data from the host; the import guard.

**Done when:** two machines on Tailscale see each other's change within 20 seconds, and a packet-level or recorded-request
check shows only the fields in the table. *So far:* separate processes on one machine, over loopback, 16 seconds. The
two-machine check is still to do.

### B2. The room without Tailscale

Added on 2026-12-25: the maintainer does not want rooms to depend on one company. A room can be reached through a relay that
one of its people runs. Tailscale is still the way with the fewest parts. Invitations already given keep working; while the
host has a relay, new ones go through it.

- `firehose room relay --addr PUBLIC_IP:PORT --for HOST_KEY`, and `firehose room host --relay RELAY`.
- **Same room, second way in.** TLS 1.3 with the pinned host key, bearer keys, requests and limits are those of slice B, run
  inside a libp2p stream. The relay carries what it cannot read. Correctness rests on the relayed path alone; a direct
  connection is only faster.
- **Invitation:** `p2p://IP:PORT/RELAY_KEY#KEY.HOST_KEY`. The host is known to libp2p by the same key its TLS uses.
- **Who gets near the room.** Tailscale used to keep strangers away. Here each invitation key yields a second key pair, which
  the host can work out when it invites, and both sides refuse every peer they do not expect once it has shown its key. The
  last 32 people revoked are still let as far as the room, which answers that they are revoked, so that they stop trying.
- **The relay** serves only the hosts it is given. It ends a connection after an hour or 1 GiB in either direction, and members open another.
  libp2p's defaults, 2 minutes and 128 KiB, are smaller than one large snapshot. One internet address may connect to a
  room 16 times at once and 30 times a minute after that, so that it cannot take every place. Someone who knows the host's key and has many addresses still could.
- **No discovery:** no public libp2p network, no DHT, no mDNS, no router port mapping. Neither side announces an address on a
  local or Tailscale network, or dials one it is told about.
- **What the relay learns:** public addresses, public keys, times and sizes.
- **Listening:** `host` and `run` open one UDP port on every IPv4 interface, needed for a direct connection. The relay listens on
  every interface. Without a relay, slice B's refusal of `0.0.0.0` stands.
- **Cost:** about 80 more Go modules and 14 MB in `firehose`, with 4 ms more at start. `firehosed` is byte for byte the same
  size, and a test fails if it ever links libp2p.
- **Less traffic, either way in:** members say which snapshots they have, and the host sends only the others. Ages are always
  sent, so someone asleep still looks old.
- **Who sends first:** a member waits 2 s before it answers a host that wants to connect directly, which gives the member
  1 s more to send its first packets before the host does. With the member on one mobile network, a direct connection formed 2 of 8 times without the wait
  and 8 of 8 with it. The logs of both sides and a capture at the host agree on why: every failure, and no success, had the
  host sending first, and the member then received nothing. A 0.2 s delay also worked 8 of 8 times, but word to start sometimes took 0.5 s to arrive.

**Tests:** all over a real relay on loopback, which can never become a direct connection: a megabyte through the relay;
a stranger, an unlisted host and an impostor relay refused; relay and host restarts; another TLS key at the end; revoked while
connected and when connecting again; `unshare` while `run` is up; no private address announced.

**Known limits:**
- Two people in one building usually go through the relay, unless their router can send their traffic back in.
- A corporate gateway let the connection open and passed none of it.

### C. The MCP tool

- `firehose mcp`, plus setup lines in the README for Claude Code and Codex.

**Tests:** protocol handshake and malformed input over real stdio; row cap; control characters; stale and empty room.

**Done when:** plain Claude Code, asked "is anyone else changing this file?", answers correctly in a turn the user started.
Check Codex and T3 Code separately and report each result; don't assume them.

A desktop panel waits for the trial. If wanted, `firehosed` can serve `state.json` on its loopback API without gaining a
network connection.

## Trial and stop line

Two weeks, 2 or 3 people, one shared repo, after slice C. Everyone notes each time the board changed what they did.

- **Go on to context cards** if it prevented at least two real collisions or duplicate efforts, and nobody turned it off.
- **Stop** if it did neither, or if most flags were ignored as noise. Slice A stays, since it helps one person with many
  worktrees.

## Decisions

All signed off by the maintainer on 2026-12-24, who also hosts the trial.

1. **Rule change** in `CLAUDE.md`, `AGENTS.md`, `CONTRIBUTING.md`, `PRODUCT.md` and the README: "no network calls" becomes
   "no network calls unless you join a room; the capture engine never makes any". Landed with slice B.
2. **Identity:** one revocable key per person, no accounts. The deferred design requires explicit sign-off here.
3. **Early start:** that design also waits for real multi-user demand. This trial is that demand.
4. **Who hosts:** the maintainer. Everyone installs Tailscale.
5. **libp2p** (2026-12-25), for slice B2: an exception to "dependencies stay minimal", limited to `internal/room/link`. The
   rule "only to the host of a room" becomes "only to the host of a room, or the relay its invitation names".

## Gates for every slice

`gofmt -l .` prints nothing, then `go vet ./...` and `go test ./...`. Merges to `main` are human-approved.
