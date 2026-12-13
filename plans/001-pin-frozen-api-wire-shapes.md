# Plan 001: Pin the frozen local-API JSON key sets for /sessions, /attention and /artifacts/files

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Base**: work on a branch cut from `origin/main` (NOT from whatever branch the
> main checkout happens to be on — it may be stale).
>
> **Plans directory**: `plans/` is an untracked folder in the maintainer's main checkout. Never commit it. If your worktree has no `plans/README.md`, report your status in your final message instead of editing it.
>
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- internal/daemon internal/capture/history.go internal/capture/internal/projection/projection.go internal/capture/internal/projection/inbox.go docs/contracts.md`
> If any of these changed since this plan was written, compare the
> "Current state" excerpts against the live code before proceeding; on a
> mismatch, treat it as a STOP condition.

## Status

- **Priority**: P1
- **Effort**: S
- **Risk**: LOW (test-only change)
- **Depends on**: none
- **Category**: tests
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

The local HTTP API is one of five frozen surfaces (`docs/contracts.md`). The
desktop app and TUI decode `/sessions`, `/attention` and `/artifacts/files` by
JSON key name. Today those key names are defined only by Go struct tags inside a
sealed package (`internal/capture/internal/projection`), and the daemon tests
decode responses back into *the same structs* — so renaming a tag (e.g.
`state_since` → `stateSince`) would change the frozen API and every existing
test would still pass. This plan adds a characterization test that decodes the
raw HTTP body into `map[string]any` and pins the exact key sets. Later
refactors (moving packages, changing types) can then be done safely.

## Current state

- `internal/capture/history.go:20-31` — capture's public query types are
  *aliases* of the sealed projection structs:
  ```go
  // Capture-owned query shapes retain the frozen local HTTP JSON representation.
  type (
  	InboxSnapshot     = projection.InboxSnapshot
  	Session           = projection.Session
  	...
  	FileArtifact      = projection.FileArtifact
  ```
- `internal/capture/internal/projection/projection.go:18-48` — the tags that
  define the wire shape:
  ```go
  type Session struct {
  	ID           string       `json:"id"`
  	Source       string       `json:"source"`
  	Agent        string       `json:"agent,omitempty"`
  	Repo         string       `json:"repo,omitempty"`
  	CWD          string       `json:"cwd,omitempty"`
  	FirstTime    time.Time    `json:"first_time"`
  	LastTime     time.Time    `json:"last_time"`
  	Events       int          `json:"events"`
  	State        SessionState `json:"state"`
  	StateSince   time.Time    `json:"state_since"`
  	StateReason  string       `json:"state_reason,omitempty"`
  	HasError     bool         `json:"has_error,omitempty"`
  	LastSummary  string       `json:"last_summary,omitempty"`
  	LastCategory string       `json:"last_category,omitempty"`
  	Title string `json:"title,omitempty"`
  }
  ...
  type FileArtifact struct {
  	Path      string    `json:"path"`
  	Events    int       `json:"events"`
  	Sources   []string  `json:"sources"`
  	FirstTime time.Time `json:"first_time"`
  	LastTime  time.Time `json:"last_time"`
  }
  ```
- `internal/capture/internal/projection/inbox.go:14-62` — `/attention` shape:
  ```go
  type Evidence struct {
  	EpisodeID  string     `json:"episode_id,omitempty"`
  	SourceTime *time.Time `json:"source_time,omitempty"`
  	Source     string     `json:"source"`
  	EventID    string     `json:"event_id"`
  	Kind       string     `json:"kind"`
  	Summary    string     `json:"summary"`
  	Time       time.Time  `json:"time"`
  	ObservedAt time.Time  `json:"observed_at"`
  }
  type InboxSession struct {
  	// (unexported fields omitted)
  	LastObservedAt time.Time `json:"last_observed_at"`
  	ID             string    `json:"id"`
  	Source         string    `json:"source"`
  	Agent          string    `json:"agent,omitempty"`
  	Repo           string    `json:"repo,omitempty"`
  	CWD            string    `json:"cwd,omitempty"`
  	JJRepoID       string    `json:"jj_repo_id,omitempty"`
  	JJWorkspaceID  string    `json:"jj_workspace_id,omitempty"`
  	RepoID         string    `json:"repo_id,omitempty"`
  	WorktreeID     string    `json:"worktree_id,omitempty"`
  	Events         int       `json:"events"`
  	State          string    `json:"state"`
  	Last           Evidence  `json:"last"`
  	Pending        *Evidence `json:"pending,omitempty"`
  	Uncertainty    string    `json:"uncertainty,omitempty"`
  	Title string `json:"title,omitempty"`
  }
  type InboxSnapshot struct {
  	Gaps     []CaptureGap   `json:"gaps"`
  	Sessions []InboxSession `json:"sessions"`
  	Warnings []Evidence     `json:"warnings"`
  }
  ```
- `internal/daemon/endpoints_test.go:61-69` — the existing test round-trips
  through the same struct, so it cannot detect a tag rename:
  ```go
  resp, err := http.Get(ts.URL + "/sessions")
  ...
  var sessions []Session
  if err := json.NewDecoder(resp.Body).Decode(&sessions); err != nil {
  ```
- Test helpers already in package `daemon` tests (reuse them, do not redefine):
  `testConfig(t)` and `testServer(t, cfg)` in `internal/daemon/daemon_test.go:44-57`;
  `capturehistory.NewAdmitter(dir).Append(ev)` (package
  `agentfirehose/internal/testsupport/capturehistory`) seeds the spool, as in
  `seedSessions` at `internal/daemon/endpoints_test.go:33-52` and
  `TestArtifactFiles` at `internal/daemon/endpoints_test.go:152-171`.
- Exemplar of a raw-map contract test in this repo:
  `TestGraphJSONChangeFieldsMatchContract` at
  `internal/daemon/workspace_graph_test.go:431` (decodes into `map[string]any`).
- Documented contract: `docs/contracts.md` rows `GET /sessions`, `GET /attention`
  and `GET /artifacts/files` (around lines 190-198).

## Commands you will need

| Purpose | Command | Expected on success |
|---|---|---|
| Format check | `gofmt -l .` | no output |
| Vet | `go vet ./...` | exit 0 |
| New test only | `go test -run TestWireShape ./internal/daemon` | `ok` |
| Package tests | `go test ./internal/daemon` | `ok` (takes ~75 s) |
| Full suite | `go test ./...` | all `ok` |

## Scope

**In scope** (the only file you should create/modify):
- `internal/daemon/wire_shape_test.go` (create)

**Out of scope** (do NOT touch):
- Any non-test `.go` file. This plan changes no behavior.
- `docs/contracts.md` — the test encodes what the contract already says.
- Existing tests in `endpoints_test.go` — leave them as they are.

## Git workflow

- Branch: `test/pin-api-wire-shapes` from `origin/main`.
- One commit, conventional style as in `git log` (e.g.
  `fix(desktop): make the All projects list and its counts agree`):
  `test(daemon): pin frozen JSON key sets for sessions, attention and files`.
- Do NOT push or open a PR unless the operator instructed it.

## Steps

### Step 1: Write the key-set helper

Create `internal/daemon/wire_shape_test.go`, `package daemon`. Add a helper:

```go
// assertKeys fails unless every key in obj is in required∪optional and every
// required key is present. It reads raw JSON maps on purpose: decoding into the
// Go structs would hide a renamed tag.
func assertKeys(t *testing.T, where string, obj map[string]any, required, optional []string) {
	t.Helper()
	allowed := map[string]bool{}
	for _, k := range required { allowed[k] = true }
	for _, k := range optional { allowed[k] = true }
	for k := range obj {
		if !allowed[k] {
			t.Errorf("%s: unexpected key %q (frozen API: add it to docs/contracts.md and this test only if additive)", where, k)
		}
	}
	for _, k := range required {
		if _, ok := obj[k]; !ok {
			t.Errorf("%s: missing required key %q", where, k)
		}
	}
}
```

Also add a small `getRaw(t, url string, out any)` helper that does `http.Get`,
checks `StatusCode == 200`, and `json.NewDecoder(resp.Body).Decode(out)`.

**Verify**: `go vet ./internal/daemon` → exit 0.

### Step 2: `/sessions` test

Add `TestWireShapeSessions`. Seed via `capturehistory.NewAdmitter(cfg.SpoolDir)`
at least these events (times strictly increasing from a fixed
`time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)` base; IDs unique):
- `{Source:"claude-code", Agent:"claude", SessionID:"s1", Repo:"myrepo", CWD:"/work/proj", Category: event.CategorySession, Summary:"session started"}`
- `{Source:"claude-code", SessionID:"s1", Category: event.CategoryTool, Severity: event.SeverityError, Summary:"tool failed"}`

Start the server with `testServer(t, cfg)`, `GET /sessions` into
`[]map[string]any`. Require `len >= 1`. For every element call `assertKeys` with:

- required: `id, source, first_time, last_time, events, state, state_since`
- optional: `agent, repo, cwd, state_reason, has_error, last_summary, last_category, title`

Additionally, for the element with `id == "s1"`, assert that `agent`, `repo` and
`last_summary` are present (so the optional names are exercised, not just
allowed).

**Verify**: `go test -run TestWireShapeSessions -v ./internal/daemon` → `--- PASS`.

### Step 3: `/artifacts/files` test

Add `TestWireShapeArtifactFiles`. Seed one file event exactly like
`TestArtifactFiles` does: `{Source:"claude-code", SessionID:"s1", Category: event.CategoryFile, Payload: map[string]any{"file_path": "/repo/auth.go"}}`.
`GET /artifacts/files` into `[]map[string]any`; require `len >= 1`; each element:

- required: `path, events, sources, first_time, last_time`
- optional: none

**Verify**: `go test -run TestWireShapeArtifactFiles -v ./internal/daemon` → `--- PASS`.

### Step 4: `/attention` test

Add `TestWireShapeAttention`. Seed a session plus a pending request, mirroring
`TestAttentionAPIAndExactEvidence` (`endpoints_test.go:646`):
`{ID:"req1", Source:"codex", SessionID:"s2", Time: time.Now().UTC(), Category: event.CategoryPermission, Name:"PermissionRequest"}`
(plus one ordinary earlier event for `s2`).

`GET /attention` into `map[string]any`:
- top level: required `gaps, sessions, warnings`; optional none.
- each element of `sessions` (as `map[string]any`):
  - required: `last_observed_at, id, source, events, state, last`
  - optional: `agent, repo, cwd, jj_repo_id, jj_workspace_id, repo_id, worktree_id, pending, uncertainty, title`
- the `last` object, and `pending` when present, are Evidence:
  - required: `source, event_id, kind, summary, time, observed_at`
  - optional: `episode_id, source_time`
- each element of `warnings` (if any) is Evidence with the same key sets.
- assert at least one session has a `pending` key (the permission request).

**Verify**: `go test -run TestWireShapeAttention -v ./internal/daemon` → `--- PASS`.

### Step 5: Prove the test catches a rename (do not commit this)

Temporarily edit `internal/capture/internal/projection/projection.go` and change
`json:"state_since"` to `json:"stateSince"`. Run
`go test -run TestWireShape ./internal/daemon` → it must FAIL with
`unexpected key "stateSince"` and `missing required key "state_since"`.
Then revert: `git checkout -- internal/capture/internal/projection/projection.go`.

**Verify**: `git status --porcelain -- internal` lists only `?? internal/daemon/wire_shape_test.go`.

### Step 6: Full validation

**Verify**: `gofmt -l .` → no output; `go vet ./...` → exit 0; `go test ./...` → all `ok`.

## Test plan

Three new tests in `internal/daemon/wire_shape_test.go`:
`TestWireShapeSessions`, `TestWireShapeArtifactFiles`, `TestWireShapeAttention`,
plus the `assertKeys` helper. Pattern: `TestGraphJSONChangeFieldsMatchContract`
(`internal/daemon/workspace_graph_test.go:431`). Step 5 is the mutation check
that proves they detect a renamed tag.

## Done criteria

- [ ] `go test -run TestWireShape -v ./internal/daemon` shows 3 `--- PASS`
- [ ] `gofmt -l .` prints nothing; `go vet ./...` exits 0; `go test ./...` all `ok`
- [ ] `git diff --name-only origin/main...HEAD` lists only `internal/daemon/wire_shape_test.go`
- [ ] Step 5 mutation produced the expected failure, and was reverted
- [ ] `plans/README.md` status row updated

## STOP conditions

- A response contains a key that is **not** in the lists above with the seeded
  data — the live shape differs from this plan. Do not "fix" the lists to match;
  report the key and the endpoint (it may be an undocumented additive field that
  needs a `docs/contracts.md` entry, which is a maintainer decision).
- A required key above is missing from a live response.
- The seeded `/attention` response has no session with `pending` after two
  attempts at seeding (attention semantics may have changed — see `docs/attention.md`).
- Making the tests pass appears to require editing any non-test file.

## Maintenance notes

- When someone adds an **additive** field to one of these responses, they must
  add it to the `optional` list here and to `docs/contracts.md` in the same
  change. A failure here is the intended prompt to do that.
- Removing or renaming a key requires a `schema_version` bump per
  `docs/contracts.md` — never just edit the lists.
- Not covered (deliberately, to stay small): `/sessions/{id}` timeline views
  (already pinned by `TestTimelineViewKeepsExactlyTheAllowlist` in
  `internal/capture/history_test.go`), `/errors*`, `/worktrees*`, `/traces/{id}`.
  Extend this file with the same helper if those get refactored.
