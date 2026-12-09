# Plan 002: Make `internal/privacy` the only place that computes path-identity digests

> **Executor instructions**: Follow this plan step by step. Run every
> verification command and confirm the expected result before moving to the
> next step. If anything in the "STOP conditions" section occurs, stop and
> report — do not improvise. When done, update the status row for this plan
> in `plans/README.md` — unless a reviewer dispatched you and told you they
> maintain the index.
>
> **Base**: branch from `origin/main`, not from the main checkout's current branch.
>
> **Plans directory**: `plans/` is an untracked folder in the maintainer's main checkout. Never commit it. If your worktree has no `plans/README.md`, report your status in your final message instead of editing it.
>
> **Drift check (run first)**: `git diff --stat bee090a..HEAD -- internal/privacy internal/workspacegraph/service.go internal/daemon/worktree_states.go internal/daemon/worktrees.go internal/daemon/workspace_graph.go`
> On any change, compare the "Current state" excerpts against the live code; a
> mismatch is a STOP condition.

## Status

- **Priority**: P1
- **Effort**: S
- **Risk**: LOW (pure function, output must stay byte-identical)
- **Depends on**: none (plan 001 is nice-to-have first but not required)
- **Category**: tech-debt
- **Planned at**: commit `bee090a`, 2026-11-26

## Why this matters

Outside `full` privacy mode, Capture stores path-valued identities
(`repo_id`, `worktree_id`, `cwd`, …) as a SHA-256 hex digest. The workspace
graph and the daemon's worktree views must produce **the same digest** for
the same path, or sessions stop matching their repositories/worktrees (the graph
join silently breaks). Today the same rule is hand-written three times. The
ubiquitous language (`CONTEXT.md`: *Capture Policy*) and the approved design
(`docs/architecture/capture-engine.md`: "only the Capture Engine chooses when
[privacy] runs") both say privacy semantics live in one place. This plan exports
one function from `internal/privacy` and makes the other two copies call it,
with a test that pins it equal to what `privacy.Redact` writes.

## Current state

- `internal/privacy/privacy.go:54-77` — the canonical rule, unexported:
  ```go
  out.CWD = digestPath(out.CWD)
  out.RepoID = digestPath(out.RepoID)
  out.WorktreeID = digestPath(out.WorktreeID)
  ...
  func digestPath(s string) string {
  	if s == "" {
  		return ""
  	}
  	sum := sha256.Sum256([]byte(s))
  	return hex.EncodeToString(sum[:])
  }
  ```
  (`Redact` returns early for `ModeFull`, so in full mode identities are raw.)
- `internal/workspacegraph/service.go:81-92` — copy #2:
  ```go
  func digest(p string) string { h := sha256.Sum256([]byte(p)); return hex.EncodeToString(h[:]) }

  // identity is the only mode-dependent value in a graph response. Repository.ID
  // and Workspace.ID must equal the privacy-processed identities Capture stamps on
  // events (a digest outside full mode), or session association would stop
  // matching. Every display value (labels, refs, descriptions, paths) is raw.
  func identity(p string, m privacy.Mode) string {
  	if m == privacy.ModeFull {
  		return p
  	}
  	return digest(p)
  }
  ```
  Callers: `identity(...)` at `service.go:231` (×2), `service.go:274`,
  `git.go:121`, `jj.go:57`; `digest(...)` at `service.go:535, 542, 560, 563`.
- `internal/daemon/worktree_states.go:80-83` — copy #3:
  ```go
  func digestString(s string) string {
  	h := sha256.Sum256([]byte(s))
  	return hex.EncodeToString(h[:])
  }
  ```
  Callers: `worktree_states.go:397, 405`; `workspace_graph.go:307, 547`;
  `worktrees.go:140, 142, 321, 327, 329, 426`.
- **Important asymmetry to preserve:** copies #2 and #3 hash the empty string
  (giving `e3b0c442…`), while `digestPath` maps `""` to `""`. Some callers may pass
  `""` (e.g. `identity(r.project, m)` when a repository has no project). Output
  must not change, so the exported "hash" function must hash unconditionally.
- Unrelated SHA-256 uses that must stay as they are:
  `internal/daemon/graph_changes.go:94` (a content hash) and
  `internal/daemon/workspace_graph.go:292` (`"unavailable:" + root` synthetic ID).
- Test conventions: `internal/privacy/privacy_test.go` (package `privacy`,
  helper `sample()` builds an `event.Event`; tests named `TestRedact…`).

## Commands you will need

| Purpose | Command | Expected |
|---|---|---|
| Format | `gofmt -l .` | no output |
| Vet | `go vet ./...` | exit 0 |
| Privacy tests | `go test ./internal/privacy` | `ok` |
| Graph tests | `go test ./internal/workspacegraph` | `ok` (~20 s) |
| Daemon tests | `go test ./internal/daemon` | `ok` (~75 s) |
| Full suite | `go test ./...` | all `ok` |

## Scope

**In scope**:
- `internal/privacy/privacy.go`
- `internal/privacy/privacy_test.go`
- `internal/workspacegraph/service.go`
- `internal/daemon/worktree_states.go`, `internal/daemon/worktrees.go`, `internal/daemon/workspace_graph.go` (only the `digestString` call sites)
- Test files that call the removed helpers (replace the calls with `privacy.HashIdentity(`, adding the `agentfirehose/internal/privacy` import if missing): `internal/daemon/graph_linking_test.go:153`, `internal/workspacegraph/service_test.go:118,149`, `internal/workspacegraph/linking_test.go:158`. (`internal/daemon/activity_test.go:263` defines its own local `digest :=` closure as an independent oracle — leave it.)

**Out of scope**:
- `internal/workspacegraph/git.go`, `jj.go` — they call `identity(...)`, which keeps its name and signature; no edit needed.
- `graph_changes.go:94` and `workspace_graph.go:292` SHA-256 uses (different purposes).
- Any change to `privacy.Redact` behavior or to what is persisted.

## Git workflow

- Branch: `refactor/one-identity-digest` from `origin/main`.
- Commit style (conventional, matching `git log`): `refactor(privacy): export the identity digest and use it in graph and daemon`.
- Do NOT push or open a PR unless instructed.

## Steps

### Step 1: Write the failing test

In `internal/privacy/privacy_test.go` add:

```go
func TestIdentityMatchesRedactedIdentityFields(t *testing.T) {
	for _, mode := range []Mode{ModeMinimal, ModeBalanced, ModeFull} {
		for _, p := range []string{"/work/proj", "/work/proj/.git", "jj:/work/ws"} {
			got := Redact(event.Event{ID: "x", Source: "s", RepoID: p, WorktreeID: p, CWD: p}, mode)
			if want := Identity(p, mode); got.RepoID != want || got.WorktreeID != want || got.CWD != want {
				t.Errorf("mode %s path %q: Redact = %q/%q/%q, Identity = %q", mode, p, got.RepoID, got.WorktreeID, got.CWD, want)
			}
		}
	}
}

func TestHashIdentityHashesEmptyString(t *testing.T) {
	// Graph and worktree IDs historically hash "" too; preserve that exactly.
	if got := HashIdentity(""); got != "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855" {
		t.Fatalf("HashIdentity(\"\") = %q", got)
	}
}
```

If `Redact` requires more fields to accept the event, copy the minimum from
`sample()` (do not change `Redact`).

**Verify**: `go test ./internal/privacy` → FAILS to compile with `undefined: Identity` / `undefined: HashIdentity`.

### Step 2: Export the functions

In `internal/privacy/privacy.go`, replace `digestPath` with:

```go
// HashIdentity is the SHA-256 hex digest Capture stores for a path-valued
// identity outside full mode. It hashes every input, including "", because
// workspace-graph and worktree identities have always done so.
func HashIdentity(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Identity returns a path-valued identity as Capture stores it under mode m:
// raw in full mode, HashIdentity otherwise. Graph and worktree IDs must use this
// so they keep matching the identities on Captured Events.
func Identity(s string, m Mode) string {
	if m == ModeFull {
		return s
	}
	return HashIdentity(s)
}

func digestPath(s string) string {
	if s == "" {
		return ""
	}
	return HashIdentity(s)
}
```

(Keep `digestPath` — `Redact` still needs its empty-string behavior.)

**Verify**: `go test ./internal/privacy` → `ok`.

### Step 3: Switch `internal/workspacegraph`

In `service.go`: delete `func digest`; change `identity` to
`func identity(p string, m privacy.Mode) string { return privacy.Identity(p, m) }`
(keep the doc comment); replace the four `digest(` calls (lines ~535, 542, 560, 563)
with `privacy.HashIdentity(`. Remove the now-unused `crypto/sha256` /
`encoding/hex` imports only if the compiler says they are unused.

Also update `internal/workspacegraph/service_test.go` and `linking_test.go` (`digest(` → `privacy.HashIdentity(`).

**Verify**: `go vet ./internal/workspacegraph && go test ./internal/workspacegraph` → `ok`;
`grep -n 'func digest' internal/workspacegraph/*.go` → no output.

### Step 4: Switch `internal/daemon`

Delete `func digestString` from `worktree_states.go`; replace every
`digestString(` call (10 sites listed above) with `privacy.HashIdentity(`.
Also update `internal/daemon/graph_linking_test.go:153` (`digestString(` → `privacy.HashIdentity(`). Leave `activity_test.go`'s local `digest :=` closure alone. `internal/daemon` already imports `agentfirehose/internal/privacy`. Remove an
import only if the compiler reports it unused (`worktree_states.go` likely no
longer needs `crypto/sha256`/`encoding/hex`; `workspace_graph.go` still does, for line 292).

**Verify**: `grep -rn 'digestString' internal/` → no output;
`go vet ./internal/daemon && go test ./internal/daemon` → `ok`.

### Step 5: Full validation

**Verify**: `gofmt -l .` → no output; `go vet ./...` → exit 0; `go test ./...` → all `ok`.

## Test plan

- `TestIdentityMatchesRedactedIdentityFields` pins `Identity` to `Redact` for all
  three modes (the cross-package invariant the graph join relies on).
- `TestHashIdentityHashesEmptyString` pins the preserved empty-string behavior.
- Existing `internal/workspacegraph` and `internal/daemon` tests (graph IDs,
  worktree aliases across privacy modes, e.g. `TestWorktreesMergeAcrossPrivacyModes`)
  are the regression net for byte-identical output.

## Done criteria

- [ ] `grep -rn 'sha256' internal/workspacegraph/service.go internal/daemon/worktree_states.go` → no output
- [ ] `grep -rn 'digestString\|func digest(' internal/` → no output
- [ ] `go test ./internal/privacy -run 'TestIdentity|TestHashIdentity' -v` → 2 `--- PASS`
- [ ] `gofmt -l .` empty; `go vet ./...` exit 0; `go test ./...` all `ok`
- [ ] `git diff --name-only origin/main...HEAD` ⊆ the in-scope list
- [ ] `plans/README.md` status row updated

## STOP conditions

- Any existing test in `internal/workspacegraph` or `internal/daemon` fails after
  the switch — that means output changed; do not adjust the test, report it.
- You find a fourth copy of the digest rule outside the listed files (report its location; don't widen scope).
- `Redact` turns out to digest identity fields with something other than plain
  SHA-256 hex of the string (Step 1's test fails after Step 2).

## Maintenance notes

- Any new mode-dependent identity (e.g. a future project ID) must use
  `privacy.Identity` — reviewers should reject new local `sha256.Sum256` on paths.
- The `""` asymmetry (`Identity("", balanced)` hashes; `Redact` keeps `""`) is
  preserved deliberately. A future cleanup could make graph IDs keep `""` too,
  but that changes API output and needs a contract review.
- Follow-up idea (not in this plan): add an architecture test that forbids
  `crypto/sha256` imports in `internal/workspacegraph` except for content hashing.
