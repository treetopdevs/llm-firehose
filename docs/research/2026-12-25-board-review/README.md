# Agent Firehose after Board

Product review · December 25, 2026 · Proposed changes

**Make it possible to follow a piece of work from the request to the result, even after an interruption.** Today the easiest place to understand a pending question is Board. Opening that session immediately hides the question and starts a timeline at the beginning. That is the first transition to fix.

## What the workload says

One read-only local snapshot had 15,047 sessions. Applying Board's 24-hour cutoff left 299. Of those, 234 lacked a supplied title and **178 shared their displayed title, agent and location with at least one other row**. There were 160 distinct combinations. The time and latest observation can still distinguish some rows. This measures naming collisions, not duplicate sessions.

After Board's freshness checks, 225 were done, 64 unknown and 10 working. None had a pending request. A useful home screen must work on this quiet day too. Keep recently finished work discoverable, especially since the user's last look. Avoid making someone scan 225 finished rows to find ten active ones. Never treat a quiet source as proof of completion.

Method: local /attention response, last.time within 24 hours, Board's fromLocal formatter and exact equality on the three display fields. Only aggregate counts retained. One snapshot cannot tell us which tools people use, which sessions belong together or whether a change succeeded.

## The experience to build

1. **Look up from across the room.** Read “2 waiting · oldest 14 min · 10 working · 3 finished since 10:15”. Open a compact, large-text view of the oldest question and its age. Hide prompts, paths, names and previews by default in presentation mode, including notifications. Make revealing detail deliberate. Changing the display must leave capture settings alone.
2. **Find the thing you asked for.** Search the user's words, a project, an agent or a path. Show the original request when captured, a human title, the worktree and the latest meaningful observation. For missing or repeated titles add a distinguishing time, nearby file or branch when known, then a short reference only if necessary. Allow an optional local nickname. Never require manual organization.
3. **Decide what to do.** Show the outstanding question or failure, its wait and what happened immediately before it. Offer Open in source where a verified link exists, otherwise Copy resume command if supported. Offer snooze, inspect and Next. Keep Firehose observational. No automatic replies, command execution or inferred approvals.
4. **Follow the consequences.** Show the last turn, observed edits, recurring errors and the last captured reply. Jump to the matching message, event, file or commit. Make the evidence and missing coverage explicit.
5. **Come back.** Preserve the selected session, selected event, filters, time scope, scroll and keyboard focus. A mark changes what counts as new. It never resolves a request.

The stable unit today is a session identified by source and ID. The user may think in assignments spanning several sessions. Support explicit links between sessions and distinguish those links from observed relationships. Same worktree, same path or similar title alone cannot establish a shared task. A session can also change subjects, so permit links to a particular turn.

## What to keep, change or retire

| Surface | Decision | What survives |
| --- | --- | --- |
| Board | Upgrade first | One searchable list with Urgency, Worktrees and Catch up. Show new finishes, unknown state and capture gaps separately. Keep a selected row in sight as other sessions change. |
| Needs you | Keep the shortcut, retire the separate working list | Open Board filtered to current requests and failures. Show snoozed and older requests on demand. Bring search, source and worktree filters, snooze and evidence over first. Keep access to all history beyond 24 hours. |
| Projects and List | Keep project navigation, merge the duplicate overview later | A project narrows Board. Expand worktrees for branch state, lifetime, quieter projects and actions. Keep List until these and keyboard navigation are available. |
| Project and global Lanes | Consolidate | One timeline with a scope control. Keep the distinction between session activity and worktree lifetime. Never imply parentage from timing. |
| Graph | Keep for ancestry | Open from a worktree or commit. Preserve comparison, revision parents, root registration and prune safeguards. Return to the initiating row. |
| Sessions, History and Transcripts | Unify finding a session | One searchable history across projects and agents. Transcripts remains a reading mode with message stepping. A transcript search should open the exact conversation and preserve its position. |
| Session and Score | Upgrade the landing, preserve the instrument | Lead with the selected question or latest turn, captured outcome and files. Use the existing CLI autopsy model where applicable. Offer Timeline for exact ordering, durations, tool pairs, playback and sound. Preserve direct event links. |
| Events and raw evidence | Keep for investigation | One filtered event list at the current scope. Open structured details first, raw payload on demand. Keep pause, gap notices and return to live. |
| Files, Map and Patches | Consolidate under Files | Start with “Who touched this path?” Group by worktree and path with exact evidence links. Offer Map for activity over time. Retire Patches as a separate destination after preserving cross-session comparisons. Shared paths alone do not prove conflicts. |
| Loops and Strata | Combine as recurring errors | Start with repeats in this session, then expand to other sessions matching the same signature. Keep the captured attempts and gaps between them. Repetition alone cannot prove a retry. |
| Loom | Move into event detail | Offer related observations by captured identifiers. Label association separately from proven causality. |
| Handoffs | Move to session relationships | Allow the user to link another session or turn and attach evidence. Preserve existing annotations and their direction. |
| Court and Replay | Move out of routine navigation | Keep claim verification and hypothetical branches accessible under advanced tools. Rename them “Check a claim” and “Explore an alternative”. Never mix hypothetical events into recorded playback. Preserve saved work and unsaved drafts before retiring any editor. |
| Sidebar, toolbar and inspector | Simplify | Board, Needs you, History and Projects as routine destinations. Files remains reachable by path search and direct shortcut. One Back history. Remove the inert Live control where the page has a fixed window. Label “Last 24 hours” or “Whole session” where relevant. |
| Keyboard and actions | Extend to Board | Reuse the existing action controller. Offer arrows, Enter, next waiting, Escape and Back consistently. Keep the shortcuts legend specific to the current view. Make selected, focused and waiting states distinguishable without color. |
| Setup, Doctor and notifications | Organize around coverage | Show which agents have been observed, last seen, which signals are missing and how to verify a new capture. Distinguish configured, reporting, quiet and unavailable. Put notification settings together with a preview and a route back to the exact pending episode. |
| Settings, privacy and export | Separate display from retention | Explain each policy with an example of a stored event. State that changes apply going forward. Move tone frequencies into help. Offer export of the selection or current scope with count and privacy preview. Keep full export deliberate and preserve the existing format. |
| Terminal and CLI | Align behavior, keep fast paths | Keep the event feed, pause, matrix, lanes, scoped export, history and daemonless operation. Match pending order and state words. Bring autopsy, line-to-commit attribution and verified T3 thread links into desktop actions. Keep ambiguous matches explicit. |
| Daemon and capture | Preserve the boundary | Reuse captured evidence and existing local projections. Measure before adding a recent-session projection. Keep silent capture, local-only storage and rebuildability. No destructive changes to history, privacy modes or API contracts. |

## First three changes, in order

**1. Make the same question lead everywhere.** Board orders pending items by last activity. Needs you ranks requests before failures, then by recency. Fleet List orders by longest wait. The terminal also favors longest wait. Use the oldest still-current, unsnoozed episode first, with a stable tie-breaker by source and session. Show request age separately from last activity. Board must offer snooze and the same source actions as the rest of the app. Keep existing state freshness rules.

Acceptance case: an eight-minute question receives a new tool event while a two-minute failure arrives. The older question stays first unless the engine resolves it. Snooze it and all desktop counts and Next agree. A new episode in that session can surface immediately. Keep desktop-only snoozes local unless the user chooses shared preferences.

**2. Make one session recognizable all the way through.** Use the same display name resolver in Board, sidebar, History, notifications and Session. Put one selected session and event in shared navigation state. Board currently owns its own selection and Back trail. Start a session opened from a request at that request. Open a finished session at the summary. Keep the timeline one action away.

Acceptance case: two agents share a title and worktree, and two sources reuse an ID. Pick one, open its pending event, inspect a file, go Back twice and land on the same selected row with search and scroll intact. A removed row gets a clear explanation and nearest surviving selection.

**3. Make Catch up explain changes.** Today it compares two snapshots in memory. A changed row says little about the transition, and a session that disappears cannot be reported. Start with observed transitions like “Waiting → working” and “Working → finished”. Separate new requests, reported finishes, edits and gaps. Keep the first mark in memory. Consider an explicit restart-persistent watermark only after validating the need and privacy behavior.

Acceptance case: mark, leave the app open, let a session finish and another go quiet, then return. The finish and uncertainty appear separately. No event implies success without captured support. If a question arose and resolved between snapshots, report it only when history supports it. A missing session is never silently called finished.

**Removal gate:** keep each old route until the replacement handles its unique action, keyboard path, saved data and Back behavior. Preserve aliases for existing navigation. Test at four sessions and at the observed scale of roughly 300 recent and 15,000 historical sessions. Judge success by whether a person can identify the oldest request, find their intended session and return from evidence without re-searching. No telemetry is needed.

## Evidence and boundaries

I exercised the desktop production bundle in headless Chromium at a 1200 × 760 CSS viewport with isolated test data, a fixed clock and mocked local endpoints. The screenshots illustrate navigation and information hierarchy. The timeline uses a separate captured test fixture, so its specific events and times do not establish the outcome of the sample request. The test has no registered project roots, file activity or adapter diagnostics. The terminal, native shell, CLI and specialist views were reviewed through code and documentation. Native notifications, live performance, screen reader behavior and actual use at a distance still need testing.

### 1. Open Board · Strong starting point
The request, owner and worktree are together. The question competes with two rows of navigation and repeated counts. Keep the question visible on descent.

![Board](01-board.png)

### 2. Group by worktree · Strong continuity
The same question remains selected and peers appear together. Distinguish focus from selection and provide a keyboard route between peers.

![Worktrees](02-worktrees.png)

### 3. Open session · High friction
The title survives. The waiting question disappears. The first screen offers playback, track marks and timing with no obvious route to that request. Add a text equivalent for the selected moment and a direct jump to evidence.

![Session](03-session.png)

### 4. Open Needs you · Duplicated work
One pending request leads to a list that also contains working sessions. Search, filters and snooze are valuable. Move them to the common Board list.

![Needs you](04-needs.png)

### 5. Return to All projects · Keep this behavior
The worktree grouping and selection survive. Preserve this when unifying the Board Back button and shell arrows. Verify focus restoration with a keyboard.

![Return](05-return.png)

### 6. Switch to List · Useful detail in a second overview
The same question appears with project structure and wait time. Retain the hierarchy and actions when consolidating.

![List](06-list.png)

### 7. Open project · Context drops
A lifetime diagram replaces the question. Keep the selected session and pending count alongside it. Provide a text route to the same worktree.

![Project](07-project.png)

### 8. Read Settings · Priorities need adjustment
Detailed audio frequencies consume more space than the export decision. Put what will leave the app next to the export button.

![Settings](08-settings.png)

### 9. Open Files · Sparse empty state
No file observations are present in this fixture. Give a way to check capture support and current scope. This is not evidence that the real adapter missed a file.

![Files](09-files.png)

### 10. Find a conversation · Useful specialist mode
Search and reading work as a pair. Keep the reader and link each message to its timeline position when evidence permits.

![Transcripts](10-threads.png)

### 11. Open Doctor · Recovery needs context
This empty diagnostic fixture offers install actions. Explain what to check before installing anything and distinguish no warnings from verified coverage.

![Doctor](11-doctor.png)

### 12. Start setup · Good privacy placement
Privacy comes first. Translate hashing and truncation into a concrete example of what a person can read later. Keep the explanation available after setup.

![Setup](12-setup.png)
