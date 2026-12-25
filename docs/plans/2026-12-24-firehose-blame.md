# `firehose blame`

Status: built on `t3/explore-repo-directions`, from `origin/main` at fe3d1ec. The gate changed
the link rules. This document describes the rules as built; see [Results](#results).

## The question it answers

"Which agent session committed this line, and what was it asked to do?"

```
$ firehose blame internal/capture/engine.go:120

0000000000  2026-01-01 14:03Z  perf(capture): example subject
  lines    120
  link     strong: the session ran a commit with this message at or just before that time
  session  codex 01a2...
  asked    "make the daemon stop rebuilding on start" (prompt before the commit)
  file     no file tool call on this file was captured before the commit
  more     firehose autopsy --source codex 01a2...
```

(Invented example, including the SHA.)

It says **committed by**, never **written by**. The session that commits a line is often, but
not always, the one that wrote it. Git gives line → commit exactly. Firehose adds
commit → session, and labels how it knows.

## What the captured data supported before building

Measured on 2026-12-24 with read-only scripts, over the last 45 day files (5.9 GB, `full`
mode) and the 177 non-merge commits on `main` from the last 43 days. One repo, one user.

| Way to link a commit to a session | Commits linked |
|---|---|
| Commit made while a captured git call was running | **157 (89%)** |
| Short SHA printed in captured output | 11 (6%) |
| Every file in the commit has a captured edit in the 24 h before | 10 (6%) |

- **The time link is not chance.** Shifting commit times by 20 s to 3 min leaves 8 to 40
  matches. Small shifts partly hit neighbouring commits, so this overstates chance, but some
  of the 157 may still be wrong.
- **There is no independent proof yet.** 10 of the 11 printed SHAs came from calls that also
  matched on time, but a call that prints a SHA was necessarily running at the commit. That
  overlap is expected and says little about the other links. The gate has to supply the proof.
- **The sample is lumpy.** 140 of the 177 commits fall on two days (11-22 and 12-22), and I did
  not count how many different sessions the links name.
- **It is usually unambiguous.** 150 commits had one candidate session and 7 had two.
- **Edit events cannot carry the feature.** Only 90 of 971 commit and file pairs had one.
  Agents mostly edit through shell commands and scripts, which name no path we extract.
- **Compare repositories, not worktrees.** 112 of 172 Claude edit events here named a path
  outside the worktree recorded on the event. Some are scratch files, so this does not show how
  often sessions work in another checkout, but a worktree mismatch must not reject a link.

This reverses the obvious design, which would start from file edits. Start from commits.

Not measured: `balanced` and `minimal` capture, other repos, and squash merges.

**How the probe matched.** It took records containing the text `llm-firehose`, and searched the
whole stored line, including `raw`, with
`\bgit\b[^\n;&|]*?\b(commit|cherry-pick|rebase|merge|am|revert)\b`. Records sharing a
`call_id` formed one call, from first to last time. 147 of the 157 links came from calls whose
payload does not hold the verb, so the command was mostly in `raw`. The pattern also matches
`git merge-base` and prose. Expect a stricter rule to link fewer commits.

## Link rules

A **candidate call** is a shell or tool call, paired by source, session and `call_id`, that:

- has the blamed repository's `repo_id` (raw, or its digest outside `full` mode). Calls without
  one are ignored;
- has a result, and ran at most 10 minutes. A lone result counts if it carries a duration;
- ran a command that creates a commit with a new author time: `git commit` without
  `--no-edit`, `git revert` for a "Revert " subject, or `git merge` for a "Merge " subject.
  `rebase`, `cherry-pick` and `am` keep the old author time, so they cannot vouch for a commit.

Only command fields are read, never output or descriptions: `tool_input.command` in `raw` for
Claude, the call input for Codex, and the allowlisted summary phrase when there is no command.

The call must be running at the commit's author time, ±1 s. The best evidence wins:

| `link` | Evidence | Shown as |
|---|---|---|
| `printed` | Its output holds git's `[branch sha]` line for this commit | certain |
| `message` | Its command holds the commit's subject, as whole words | strong |
| `during` | Time alone, and its command does not show another message | inferred |
| `ambiguous` | Several sessions tie on the best evidence | lists them, picks none |
| `none` | Nothing fits | `no_capture` or `no_matching_call` |

- A call whose every commit carries another literal message is ruled out.
- A subject under 12 characters, such as "wip", must equal a whole `-m` value, or the
  first line of a quoted here-document or inline `printf`.
- A `message` link may follow the call's result, up to 10 minutes from its start. Codex answers a
  slow script while it is still running.

Uncommitted lines get no guess. A file tool call on the same file is supporting evidence only,
and its absence is stated as "not captured", never as "did not edit".

## Scope

**In:** `firehose blame [--json] PATH[:LINE[-LINE]]` for a Git checkout. Without a line,
one row per distinct commit in the file.

**Out:** desktop and TUI, a daemon route, JJ, any persisted link index, matching by diff
content, following squashed or rebased commits by patch ID, adapter changes, and LLM
summaries. No new dependency.

No frozen surface changes: the spool is only read, and no API route is added. `--json` is
marked unstable until something consumes it.

## Shape

```
PATH:LINE -> git blame --porcelain -> SHA, author time, committer time
          -> the day files around those times -> blame fold -> link + session + prompt
```

It always reads the spool directly, even with a daemon running. It needs one to three day
files per commit rather than the whole history, so a route would add a frozen surface for
little gain. Day files recently average about 130 MB.

| File | Change |
|---|---|
| `internal/workspacegraph/blame.go` + test | Run and parse `git blame` through the existing guarded Git session |
| `internal/capture/blame.go` + test | Candidate calls, link rules, `BlameOnce(ctx, spoolDir, commits)` |
| `internal/cli/blame.go` + test | Arguments, text and JSON output |
| `cmd/firehose/main.go` | `case "blame"` and a usage line |
| `README.md` | The command and what "inferred" means |

The derivation sits in `internal/capture` because only that package may import the sealed
spool and projection. Reuse `spool.ScanDay` with a `Prefilter`, `EventActivityPaths`, and
autopsy's captured, truncated and digested text states.

## Slices

Each starts with a failing test and is mergeable alone.

1. **Commit → session.** Link rules as a pure fold over events, plus the day scan.
   Fixtures are real captured pairs, scrubbed: a Claude `git commit`, a quiet commit with no
   SHA output, and a Codex `exec` commit.
   Tests: each `link` value, two overlapping sessions, a call with no end, a call over 10
   minutes, a commit just after local midnight, a
   simultaneous commit in another repo, a call with no `repo_id`, `git merge-base`, duplicate events, and an unreadable record.
2. **Line → commit, and the command.** Porcelain parsing and CLI output.
   Tests on temporary repos: a line range, a renamed file, an uncommitted line, a path with
   spaces, a linked worktree, a file outside Git, a repo whose config defines commands,
   and a blame that exceeds the guarded runner's limits (8 seconds, 16 MiB).
   Captured text must pass through the same terminal-control stripping as autopsy.
3. **What was asked.** The session title, and the prompt of the turn that ran the commit.
   That prompt may only say "commit this", so label it "prompt before the commit" and always
   point to `firehose autopsy`. Add the supporting edit line.

## Gate after slice 1

Run the Go fold over `main` here and over two other repos with captured history. Continue
only if:

- at least 70% of recent commits get `printed` or `during` in each repo;
- for every `printed` commit, `during` alone names exactly that one session, or the difference
  is explained;
- you check 20 `during` links by hand and at most one is wrong. Take them from commits made
  while two or more sessions were active in the repo, where a wrong link is most likely.

Also record how many different sessions the links name.

If it fails, ship nothing user-facing. The likely next step would be recording the commit
SHA at capture time, which is an adapter change and a separate decision.

## Risks

- **A wrong name is worse than no name.** Hence `ambiguous`, "inferred", and the hand check.
- **Weaker modes.** `minimal` and `balanced` drop `raw`. Claude summaries still carry an
  allowlisted "git commit" phrase, but from a stricter parser that skips many compound
  commands. Measure this in slice 1 and state the result in the README.
- **Rewritten history.** Rebasing keeps the author time, so it can still link. A squash
  merge on GitHub creates a new commit with no local call and will report `none`.
- **Commits you make yourself** while an agent is running a git call can link to that agent.
- **Slow files.** A file touched by many commits needs many day files. Read each day once for
  all commits, and print progress to stderr.

## Done when

`gofmt -l .`, `go vet ./...` and `go test ./...` are clean, the gate results are recorded in
this file, and a line from a real session gives a correct answer in a terminal with the
daemon both running and stopped.

## Decision for you

**Is "committed by" enough?** I recommend yes for this version. A reliable "written by" needs
capture changes, because 91% of commit and file pairs have no captured edit today.

Decided 2026-12-24: yes, "committed by" for this version.

## Results

Measured 2026-12-24 with the final Go rules, on non-merge commits of the last 43 days in
`full` mode. The rules were tuned on the first three repos. Repo D was held out: its links
were not looked at until those rules were final. One rule was added later, in review: subjects under
12 characters can also match the first line of a here-document or `printf`. The table was not
re-measured after that.

| Repo | Commits | Linked | By SHA or message | By time alone | Sessions named |
|---|---|---|---|---|---|
| llm-firehose | 177 | 160 (90%) | 160 | 0 | 12 |
| Repo B | 1,041 | 826 (79%) | 822 | 4 | 107 |
| Repo C | 1,030 | 973 (94%) | 969 | 4 | 78 |
| **Repo D (held out)** | 839 | 786 (94%) | 783 | 3 | 40 |

No commit was ambiguous. All four repos pass the 70% link-rate gate.

### What the gate changed

- **A printed SHA no longer wins by itself.** In 5 of 7 disagreements the printing session had
  only rebased the commit.
- **The commit message became evidence.** Time alone had put 84 of 1,864 links on calls that
  committed something with another message.
- **Commands that keep the old author time stopped counting.** Without that rule, Dependabot
  commits were credited to whoever was running git at the time.

### How far to trust a link

- **Checked:** the commands behind all 11 time-only links. None shows a conflict, but most
  take their message from a file or variable, so they are not confirmed either.
- **Checked:** with commit times moved 10 minutes earlier, 0 to 2 commits per repo still link;
  3 minutes earlier, 1 to 13 do.
- **Not a check:** hiding the SHA of `printed` commits gives the same session, but `printed`
  already requires the time match. It only shows that no second session competed.
- **Not done:** the hand check by the owner. The 11 time-only links are the ones to read.

### Known limits

- **Old history links poorly.** 1 of 58 commits from September links here, and 116 of 198 from
  October. Captures from July to September hold thousands of calls but no raw payload, and
  almost none show a commit command.
- **`balanced` and `minimal` capture** are tested with fixtures, not measured on recent history.
  Expect results like September's for Claude and shortened Codex commands.
- **OpenCode and Antigravity** commits never link: their shell events hold no command we read.
- **No session title.** Finding it needs the whole session, not just the days around a commit.
- Blaming a whole file reads every day with a commit in it: `internal/tui/tui.go`, 26 commits
  over 11 days, took 5 seconds.
