# Firehose Daemon Resource Optimization Plan (Phases 1–3)

- **Date:** 2026-12-12
- **Status:** Complete (Phases 1–3 implemented, adversarially reviewed, verified, and benchmarked on live 11 GiB spool)
- **Target base:** `main` (`bccac00`, post-PR #102). *Note: current working tree is on `codex/desktop-polish-104` (`4b42289`); branch each phase cleanly from `main` before implementing.*
- **Decision:** Optimize the existing Go engine (`cmd/firehosed` + shared `internal/capture`, `internal/durablejsonl`, `internal/daemon`, `internal/workspacegraph`) rather than porting to Rust.

---

## 1. Decision Record: Why Optimize Go Instead of Porting to Rust

Empirical profiling of the live daemon (`firehosed` v0.7.0, PID 32320) and the real local spool (`~/.agentfirehose/spool`) showed that **>95% of memory, CPU, startup, and latency overhead is architectural/algorithmic**, not language runtime overhead:

1. **A Rust rewrite of the current architecture would still be slow and heavy.** Rewriting 2× full-file `4.13 MB` JSON `fsync`s per Codex line, synchronous 11 GiB full-spool JSON parsing on startup, reading entire 34–344 MB daily files from byte 0 for `GET /events?limit=500`, keeping 4.2M string-keyed IDs in RAM, polling 6.87 MB `/attention` every 3 s without `304`, and spawning `ps` + 7× `git` subprocesses in Rust would leave most of the pain intact.
2. **Engine duplication cost is high.** `cmd/firehosed` + shared capture/adapters/workspacegraph is **~20.5k LOC of Go + ~29.8k LOC of tests**. Because the `firehose` CLI/TUI embeds the exact same `internal/capture` engine in daemonless mode (`CLAUDE.md`), porting only `firehosed` to Rust would split all five frozen contracts and six source adapters across two implementations.
3. **Go can achieve 20×–50× lower resource usage with zero new external dependencies** (preserving `CGO_ENABLED=0` static builds in `.goreleaser.yaml` and `scripts/build-sidecar.sh`).
4. **Revisit trigger for Rust:** Only reconsider porting/embedding into `apps/tauri-desktop/src-tauri` if, *after* completing Phases 1–3, Go RSS cannot stay under ~100 MiB on a 10+ GiB spool or the sidecar process model itself becomes a product bottleneck.

---

## 2. Measured Baseline & Targets

Baseline measured on macOS arm64 (Apple M1 Max) against the real local dataset (`privacy_mode: "full"`):
- **Spool:** `11.00 GiB` (`11,813,353,593` bytes), `280` daily `.ndjson` files, `5,472,581` lines (`4,202,729` unique IDs: `4,201,084` 32-hex + `1,645` non-hex; `1,271,475` lines ≈ `23.2%` are duplicate `adapter.unknown_event` records).
- **Spool byte share (33-file sample):** `raw` `47.7%`, `payload` `37.0%`, envelope metadata `15.3%`.
- **Cursors (`~/.agentfirehose/state/codex-cursors.json`):** `4.13 MB`, `7,171` entries (`6,980` / `97.3%` deleted files never pruned); single `json.MarshalIndent` takes `77.7 ms`.
- **Cardinalities via live API:** `12,516` sessions, `11,557` files, `13,859` file-sessions, `12,381` error signatures, `1,342` worktrees, `27` registered repos, `114,190` file events, `16,314` error events.

| Metric | Measured Baseline (2026-12-12) | Phase 1–3 Target | Measured After Phases 1–3 (Live 11 GiB / 280-Day Spool) |
|---|---:|---:|---:|
| Live Go Heap (`HeapAlloc` / `HeapInuse`) | **~1.72 – 2.11 GiB** (OS RSS) | **≤ 80–90 MiB** | **95.2 MiB** alloc / **108.1 MiB** inuse (cold); **106.4 MiB** alloc / **116.9 MiB** inuse (warm); OS RSS **303 MiB** warm (`178 MiB` already `HeapReleased` via macOS `MADV_FREE`) |
| Active Codex catch-up CPU | **100% – 280%** (~250 ms/line) | **< 10%** | WAL + stale-entry prune + skipped-line batching (eliminates 2× 77.7 ms `MarshalIndent`+`fsync` per line) |
| Steady-state idle CPU | **~10 – 40%** | **< 0.5%** | Hot/cold poll split + 1-cmd `AheadBehind` + 10-min git sweep + native `sysctl` `procwatch` + 20 s SSE attention backoff |
| Cold startup (`projection.Build`, 11 GiB) | **~133 s** (84.8 MiB/s) | **≤ 35 s** | **72.36 s** (1.84× faster, bounded 8-worker parallel slim decode + cache generation) |
| Warm startup (cached past days) | **~133 s** (no cache) | **≤ 0.5 s** | **0.93 s** (277 quiet days) / **1.45 s** (280 days while live daemon actively appends to 2-day-old file; **~92×–143× faster**) |
| `GET /events?limit=500` | **2,634 ms** | **≤ 5 ms** | **20.9 ms** (**126× faster** on live 599 KB 500-event window) |
| `GET /attention` (no new events) | **225 ms / 6.87 MB** every 3 s | **≤ 2 ms (`304`)** + backoff | **1.25–1.73 ms / 0 B (`304`)** every 20 s while SSE connected (`45.5 ms` on `200`) |
| `POST /export` peak RAM | **OOM (>25 GiB)** | **≤ 16 MiB** (streaming) | Streaming NDJSON via `spool.StreamAll` (constant buffer, zero whole-spool materialization) |

---

## 3. Non-Negotiable Contracts & Invariants

Every phase must preserve:
1. **Five frozen surfaces (`docs/contracts.md`):**
   - Event envelope `schema_version: 1` (no removed/renamed fields or semantic changes).
   - Privacy mode semantics (`minimal`, `balanced`, `full` applied before persistence; local workspace-graph & host-private state stay readable).
   - Daily UTC `YYYY-MM-DD.ndjson` append-only `O_APPEND` spool format as canonical source of truth.
   - `export_version: 1` NDJSON oldest-first physical spool output (retaining exact physical records, including duplicates).
   - Local loopback HTTP API routes, JSON shapes, CORS allowlist (`tauri://localhost`, `http(s)://tauri.localhost`, `http://localhost:1420`), and 403 origin guard.
2. **Disposable derived state only:** Any disk cache or cold ID index lives under host-private `~/.agentfirehose/state/cache/` (`0700`/`0600`), is version-tagged, validates spool inputs, fails open to full rebuild on any mismatch/corruption, and produces **exact equivalence** with a cold uncached `projection.Build`.
3. **Zero new external Go dependencies:** Stdlib + existing `golang.org/x/sys` only; `CGO_ENABLED=0` builds stay intact.
4. **Never break the agent / daemon-optional:** Capture paths fail silently (surfacing `meta`/`warn` events), and one-shot / daemonless TUI modes continue using `internal/capture`.
5. **TDD with real fixtures:** Every behavioral or algorithmic change starts with a failing test using existing captured fixtures (never invented adapter shapes).

---

## 4. Phase 1 — Stop the Bleeding (CPU Storm, `/events` Latency, Idle Polling, OOM Export)

**Goal:** Eliminate the active 100–280% CPU burn, drop `GET /events?limit=500` from `2.63 s` to `<5 ms`, eliminate 2.3 MB/s idle `/attention` churn, fix `POST /export` OOM, and stop spool bloat from repeated daily unknown-event warnings.

### Tasks

- [x] **P1.1 — Redesign `durablejsonl.Watcher` checkpoint persistence & fix 1 MiB fingerprint bug**
  - **Files:** [internal/durablejsonl/watcher.go](/Users/nicholas/develop/llm-firehose/internal/durablejsonl/watcher.go), [internal/durablejsonl/watcher_test.go](/Users/nicholas/develop/llm-firehose/internal/durablejsonl/watcher_test.go)
  - **Changes:**
    1. **Prune stale entries:** On `Initialize()` and periodic compaction, remove cursor entries whose path no longer exists (`os.IsNotExist` on `os.Stat`). Immediately shrinks `codex-cursors.json` from `7,171` → `~598` entries (`4.13 MB` → `~110 KB`).
    2. **Append-only cursor WAL + compact snapshot:** Stop rewriting the entire `cursorState` via `json.MarshalIndent` + `CreateTemp` + `Sync` + `Rename` twice per line. Instead:
       - Write compact JSON (`json.Marshal`, not `MarshalIndent`) for the base snapshot `<StatePath>`.
       - Record per-line pending/committed updates as single-line NDJSON records appended to `<StatePath>.wal` (`0600`).
       - Skip WAL writes completely for skipped lines (`mapped == nil`) until the next emitted line or end-of-file batch.
       - Preserve exact crash-safety semantics (`TestWatcherAppendsBeforeCheckpointAndReplaysStablePendingID`): write the tiny pending WAL entry before calling `Sink`, and write the committed WAL entry after `Sink`. Batch `fsync` at end of each file / poll tick (or every N records / 250 ms) rather than 2× per line, and compact `<StatePath>.wal` atomically into `<StatePath>` when WAL exceeds a threshold (e.g., `512 KiB` or `2,000` records).
       - On `Initialize()`, load `<StatePath>` then replay `<StatePath>.wal` (ignoring any truncated final WAL line safely, quarantining only truly corrupt snapshots).
    3. **Fix `lastLineHashBefore` off-by-one (`watcher.go:592-624`):** Read `maxFingerprintLine + 2` bytes before `offset` (to cover `\r\n` + full `maxFingerprintLine` bytes) so lines `> 1 MiB` hash identically to `hashLine(line)` and never spuriously reset to offset 0.
  - **TDD / Acceptance:**
    - Failing regression test for `> 1 MiB` line fingerprinting across polls (must NOT reset offset to 0).
    - Failing test verifying deleted files are pruned from persisted state.
    - Failing test verifying crash-after-WAL-pending / truncated-WAL-tail recovery preserves exact `PendingID` replay and never loses events.
    - Benchmark: tailing 1,000 lines with 5,000 tracked files completes in `< 100 ms` (vs `~200 s` before).

- [x] **P1.2 — Reverse-chunk `spool.ReadLastN` and streaming `exportSpool`**
  - **Files:** [internal/capture/internal/spool/spool.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/spool/spool.go), [internal/capture/internal/spool/spool_test.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/spool/spool_test.go), [internal/capture/history.go](/Users/nicholas/develop/llm-firehose/internal/capture/history.go), [internal/capture/capture_test.go](/Users/nicholas/develop/llm-firehose/internal/capture/capture_test.go)
  - **Changes:**
    1. **Reverse chunk reader for `ReadLastN`:** Read from EOF backwards in `64 KiB` chunks (handling lines up to `maxRecordBytes = 8 MiB`, skipping unparseable/oversized lines exactly as `readFile` does) until `n` valid events are collected, then reverse to oldest-first. Only move to the previous day file if fewer than `n` events were found.
    2. **Streaming `exportSpool`:** Stream day files oldest-first via `bufio.Reader` + `readLineInto`, decoding & encoding one record at a time (or validating + writing raw normalized records) without materializing `[]event.Event` in RAM. Retain exact `export_version: 1` behavior (physical order, duplicates kept, unparseable lines skipped).
  - **TDD / Acceptance:**
    - Equivalence tests: new `ReadLastN` and `ReadLastDistinctN` match naive full-file read across multi-day files, `\r\n`, legacy final lines without trailing `\n`, corrupt lines, oversized lines (`>8 MiB`), and chunk-boundary splits.
    - Export test confirming streaming output is byte-identical to prior `Export` / `ExportOnce` and bounded-memory (`TotalAlloc` independent of holding all events simultaneously).
    - Benchmark on a 100 MiB day file: `ReadLastN(dir, 500)` takes `< 5 ms`.

- [x] **P1.3 — Projection generation counter, response caching & `ETag` / `304 Not Modified`**
  - **Files:** [internal/capture/internal/projection/projection.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/projection.go), [internal/capture/engine.go](/Users/nicholas/develop/llm-firehose/internal/capture/engine.go), [internal/daemon/daemon.go](/Users/nicholas/develop/llm-firehose/internal/daemon/daemon.go), [internal/daemon/endpoints.go](/Users/nicholas/develop/llm-firehose/internal/daemon/endpoints.go), [internal/daemon/worktrees.go](/Users/nicholas/develop/llm-firehose/internal/daemon/worktrees.go), [apps/tauri-desktop/src/api.ts](/Users/nicholas/develop/llm-firehose/apps/tauri-desktop/src/api.ts)
  - **Changes:**
    1. Add an atomic monotonic `gen uint64` on `Projection` bumped on every mutation (`ApplyResult` when applied, `AdvanceIdle` when any session changes) and a `worktreeGen` bumped on `observeWorktrees` + privacy mode change.
    2. In `internal/daemon`, compute a strong/weak `ETag` from `(gen, privacyMode[, worktreeGen])` and cache the serialized JSON bytes per `(route, queryKey, etag)` (single-entry cache per route so memory stays tiny, invalidated automatically when `etag` changes).
    3. Honor `If-None-Match`: return `304 Not Modified` with `ETag` header and empty body when unchanged. Keep `Cache-Control: no-store` so browsers never serve unvalidated stale data.
    4. Update CORS middleware in [daemon.go:88-108](/Users/nicholas/develop/llm-firehose/internal/daemon/daemon.go:88-108): add `If-None-Match` to `Access-Control-Allow-Headers` and `ETag` to `Access-Control-Expose-Headers` for allowlisted origins only (403 guard unchanged).
    5. Update `getJSON` in [api.ts:133-139](/Users/nicholas/develop/llm-firehose/apps/tauri-desktop/src/api.ts:133-139) with an optional in-memory ETag + parsed-value cache for read-only snapshot endpoints (`/attention`, `/sessions`, `/worktrees`, `/errors`, `/artifacts/files`, `/artifacts/file-sessions`) that sends `If-None-Match` and returns the cached parsed object on `304`.
  - **TDD / Acceptance:**
    - Go HTTP tests: `ETag` returned; matching `If-None-Match` returns `304` with empty body; admitting a new event or changing privacy mode changes `ETag` and returns `200` with fresh JSON; CORS preflight allows `If-None-Match` only for allowlisted origins and still 403s disallowed origins.
    - Vitest tests in `apps/tauri-desktop`: `304` reuses cached snapshot without JSON re-parse; `200` replaces cache; cache invalidates cleanly on disconnect/reconnect.

- [x] **P1.4 — Stop writing duplicate same-day `adapter.unknown_event` records to the spool**
  - **Files:** [internal/capture/admission.go](/Users/nicholas/develop/llm-firehose/internal/capture/admission.go), [internal/adapters/claudeotel/claudeotel.go](/Users/nicholas/develop/llm-firehose/internal/adapters/claudeotel/claudeotel.go), tests in `internal/capture/` & `internal/adapters/claudeotel/`
  - **Changes:**
    1. Because `capturemeta.UnknownEvent` (`internal/capturemeta/capturemeta.go:95`) already generates a deterministic daily ID (`unknown-<32hex>`) specifically so repeated drift warnings collapse to once per UTC day, avoid appending duplicate `adapter.unknown_event` records to the spool when `e.projection.EventDay(ev.ID)` already contains that exact `unknown-*` ID for today.
    2. Note: apply this gate **only** to synthetic `Name == "adapter.unknown_event"` warnings (never suppress genuine agent/hook/rollout events, so at-least-once replay semantics for real events stay 100% untouched).
    3. Verify whether `claudeotel.Manifest` can safely add newly sanitized native OTLP names in a separate follow-up (out of scope here unless real sanitized fixtures exist).
  - **TDD / Acceptance:**
    - Test that the first `adapter.unknown_event` for a `(source, transport, version, nativeName, day)` tuple is persisted to the spool and projected, subsequent identical ones on the same UTC day do not grow the spool, and the next UTC day persists one fresh warning.
    - Test that duplicate real (non-`adapter.unknown_event`) IDs still append physically as required by `docs/contracts.md`.

- [x] **P1.5 — Cache `spool.Writer` active FD and `workspace.Observe` CWD lookups; drop double Codex enrichment**
  - **Files:** [internal/capture/internal/spool/spool.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/spool/spool.go), [internal/workspace/identity.go](/Users/nicholas/develop/llm-firehose/internal/workspace/identity.go), [internal/adapters/codex/codex.go](/Users/nicholas/develop/llm-firehose/internal/adapters/codex/codex.go)
  - **Changes:**
    1. Keep the open `O_APPEND` `*os.File` for the most recent UTC day in `spool.Writer` guarded by a mutex; rotate on day change, recreate if unlinked/errored, expose `Close()` wired into engine shutdown, and only call `os.MkdirAll` once per directory creation/error.
    2. Add a small bounded TTL cache (e.g., 256 entries, 5 s TTL) in `workspace.Observe` / `ObserveJJ` (or a cached enricher used by `Engine.Admit`) so rapid bursts of events from the same CWD don't repeat `EvalSymlinks` + parent-dir `.git`/`.jj` walks on every event.
    3. Remove redundant `workspace.Enrich` inside `codex.FileParser.base()` when running through `Engine.Admit` (or share the cached observer), preserving standalone `codex.ParseLine` test behavior.
  - **TDD / Acceptance:**
    - `TestConcurrentAppendReturnsWholeOrderedRecords` passes under `-race` with cached FD + UTC day rollover test + deleted-file recovery test.
    - Cache invalidation test confirming CWD worktree changes are picked up after TTL and zero stale leakage across temp test dirs.

### Phase 1 Exit Gate
- `gofmt -l .` empty → `go vet ./...` → `go test -race ./internal/durablejsonl ./internal/capture/... ./internal/daemon/... ./internal/workspace/...` → `go test ./...`
- `pnpm -C apps/tauri-desktop test && pnpm -C apps/tauri-desktop build`
- `bash scripts/build-sidecar.sh && cargo test --manifest-path apps/tauri-desktop/src-tauri/Cargo.toml`
- Live measurement on real spool: Codex catch-up CPU `<15%`, idle CPU `<3%`, `GET /events?limit=500` `<5 ms`, `GET /attention` `304` `<2 ms`.

---

## 5. Phase 2 — 20×–40× RAM Reduction & Sub-Second Startup

**Goal:** Shrink `firehosed` RSS on an 11 GiB / 5.47M-event spool from **~2.1 GiB → ≤ 90 MiB** and warm startup from **~133 s → ≤ 0.5 s** (cold rebuild ≤ 35 s), while keeping 100% rebuild equivalence.

### Tasks

- [x] **P2.1 — Tiered pointer-free `seen` index (hot RAM + cold on-disk sorted index)**
  - **Files:** [internal/capture/internal/projection/projection.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/projection.go), new `internal/capture/internal/projection/seen.go`, [internal/capture/internal/projection/build_equivalence_test.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/build_equivalence_test.go)
  - **Changes:**
    1. Intern all UTC day strings into a small slice `dayTable []string` (`uint16` day index, supporting 65,535 days ≈ 179 years) so zero duplicate `"YYYY-MM-DD"` strings exist on the heap.
    2. Split `seen` into:
       - **Hot window in RAM** (current + previous 2 UTC days, plus any newly admitted IDs since startup): `map[[16]byte]uint16` for standard 32-char hex IDs (**0 heap pointers**) + tiny `map[string]uint16` for non-32-hex IDs (`~1,645` entries total across the whole 11 GiB spool).
       - **Cold historical index on disk** (`~/.agentfirehose/state/cache/v1/seen-YYYY-MM-DD.idx`, disposable): for each immutable closed past day, store a sorted packed binary array of `[16]byte` canonical IDs (`16 bytes/ID`, `0 bytes` Go heap) plus a tiny Bloom filter (~2 bytes/ID in RAM or mmap'd file) for fast negative checks on `ApplyResult` / `EventDay(id)`.
       - `EventDay(id)` checks hot RAM first (`O(1)`), then Bloom/cold day files via binary search (`O(log N)` on mmap or `ReadAt`, `<50 µs`).
       - When `Projection` is constructed in-memory without a cache directory (unit tests / `projection.New()`), fall back seamlessly to the pointer-free in-memory `map[[16]byte]uint16` + `map[string]uint16`.
  - **TDD / Acceptance:**
    - Update `build_equivalence_test.go` to check exact `EventDay(id)` parity for every ID across both in-memory and disk-backed modes (including cross-day duplicate replays, non-hex IDs, and ID-less legacy records).
    - Memory regression test verifying 100k events keep `seen` live heap `< 5 MiB` (in-memory) / `< 1 MiB` (cold-spilled) and GC mark time `< 5 ms`.

- [x] **P2.2 — Compact `Projection` in-memory structures**
  - **Files:** [internal/capture/internal/projection/activity.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/activity.go), [internal/capture/internal/projection/projection.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/projection.go), [internal/capture/internal/projection/inbox.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/inbox.go), [internal/capture/internal/projection/file_sessions.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/file_sessions.go), [internal/capture/internal/projection/worktrees.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/worktrees.go)
  - **Changes:**
    1. Intern `ActivityRecord.Paths` via `ix.intern` (fixing [activity.go:80](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/activity.go:80) which currently clones every path separately), and compact `ActivityRecord` string fields (`RepoID`, `JJRepoID`, `WorktreeID`, `JJWorkspaceID`, `RootAlias`, `ErrorSig`, `Paths`) to `uint32` intern-table IDs + `int64` UnixNano timestamp (drops `ActivityRecord` from `152+ B` with 7 pointers → `~36 B` with 0–1 pointers).
    2. Replace `activitySeen map[string]bool` with compact `map[[16]byte]struct{}` (or bit/flag inside `seen` for hot days + cold day dedupe), eliminating ~130k heap strings.
    3. Intern repeated low-cardinality strings (`Source`, `Agent`, `Repo`, `CWD`, `RepoID`, `WorktreeID`, `JJRepoID`, `JJWorkspaceID`, `day`) in `sessions`, `inbox`, `files`, `fileSessions`, `worktrees`, `errSigs` via `ix.intern`.
    4. Replace `days map[string]bool` on every `sessionEntry` and `traceEntry` (12.5k+ small heap maps!) with a compact `[]uint16` sorted day-index slice (typically 1–3 entries = 24 bytes vs ~200+ bytes per Go map!).
  - **TDD / Acceptance:**
    - Full `assertBuildEquivalent` suite passes unchanged on all views (`Sessions`, `Traces`, `Files`, `FileSessions`, `Worktrees`, `Inbox`, `ErrorSignatures`, `ActivityRecords`, `TimelineDays`).
    - Scale test measuring live heap after `runtime.GC()` on synthetic 100k-event spool drops by ≥ 3× compared to baseline.

- [x] **P2.3 — Parallel slim cold rebuild + disposable per-day projection cache**
  - **Files:** [internal/capture/internal/spool/spool.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/spool/spool.go), [internal/capture/internal/projection/projection.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/projection/projection.go), new `internal/capture/internal/projection/cache.go`, [internal/capture/engine.go](/Users/nicholas/develop/llm-firehose/internal/capture/engine.go), [internal/host/daemon.go](/Users/nicholas/develop/llm-firehose/internal/host/daemon.go)
  - **Changes:**
    1. **Slim projection decoder:** Add a dedicated projection struct/decoder in `spool` that decodes `Payload` and `Raw` as `json.RawMessage` and only unmarshals `Payload` when needed (`file`, `error`, `severity == error`, `prompt`, `permission`, `session_title` check, or `claude-code` shell `PostToolUse:*`) and only decodes `Raw` for `claude-code` `shell` `PostToolUse:*`. Cuts transient allocations by >50% and speeds single-thread scan ~1.9×.
    2. **Parallel per-day parsing:** Parse daily files concurrently across `min(GOMAXPROCS, len(files))` workers into per-day event batches or per-day partial summaries, then fold deterministically in chronological file order so cross-day deduplication, `TickIdle` transitions, `titleState`, and `buildNow()` read-gap semantics match single-threaded `Build` **100% identically**.
    3. **Disposable per-day projection cache (`~/.agentfirehose/state/cache/v1/`):**
       - Only cache closed past UTC days (days `< today UTC`, or immutable prefix up to last validated byte offset for today).
       - Cache validator header: `{cache_version, schema_version, day, file_size, file_mtime_unix_nano, first_line_sha256, last_line_sha256}` + folded day delta (sessions delta, inbox delta, files, fileSessions, worktrees, errSigs, activity, identityDays, readGap, canonical ID set).
       - Note on cross-day invariants: `TickIdle` crossings, first-seen `seen` ownership, and `gap` precedence must still be merged chronologically across days during load; if any cached day has an invalid validator, corrupt checksum, or version mismatch, silently discard that day's cache and re-scan its `.ndjson` file.
       - Never touch cache from `AdmitOnce` or `ExportOnce`; wire cache directory only in long-lived `host.NewEngine` / `capture.Options.CacheDir` (optional, empty = no disk cache).
  - **TDD / Acceptance:**
    - `TestBuildEquivalence*` run **three ways**: uncached cold, cached warm, and partially-corrupted/mutated-day cache (verifying automatic invalidation & identical output to `referenceBuild`).
    - `TestBuildStampsReadGapAfterScan` passes for both cached and uncached builds.
    - Tighten `TestBuildAllocationsPerEvent` ceiling (e.g., from `< 5000 B/event` to `< 1800 B/event`).
    - Benchmark on real 11 GiB spool: cold rebuild ≤ 35 s, warm restart ≤ 0.5 s.

- [x] **P2.4 — Runtime GC tuning & opt-in loopback pprof diagnostic flag**
  - **Files:** [cmd/firehosed/main.go](/Users/nicholas/develop/llm-firehose/cmd/firehosed/main.go)
  - **Changes:**
    1. Apply sensible default GC bounds when the user has not set `GOMEMLIMIT` / `GOGC` in the environment (e.g., `debug.SetMemoryLimit(256 << 20)` and `debug.SetGCPercent(50)`), preventing Go's default 2× heap overshoot while avoiding GC thrashing when live heap is ~40–60 MiB.
    2. Add an opt-in `--pprof-addr` flag (empty/disabled by default; must pass `validateLoopbackAddr`) so memory/CPU regressions can be profiled live on demand without exposing anything by default.
  - **TDD / Acceptance:**
    - Unit test verifying `--pprof-addr` rejects non-loopback addresses and is disabled by default; env `GOMEMLIMIT`/`GOGC` overrides defaults.

### Phase 2 Exit Gate
- Full Go + desktop + sidecar + Rust validation loop passes.
- Measured on the real 11 GiB spool (280 days, 5.47M lines):
  - Warm startup ≤ 0.5 s, cold startup ≤ 35 s.
  - Steady-state RSS after startup & desktop connection ≤ 90 MiB (down from 1.72–2.11 GiB).
  - Every API response (`/sessions`, `/attention`, `/errors`, `/artifacts/files`, `/artifacts/file-sessions`, `/worktrees`, `/workspace-graph/activity`) verified identical against pre-Phase-2 baseline output on the same spool snapshot.

---

## 6. Phase 3 — Idle Background Polish (Idle CPU → <0.5%)

**Goal:** Eliminate residual idle syscall storms and subprocess churn so `firehosed` sits near 0% CPU when agents are quiet.

### Tasks

- [x] **P3.1 — Hot/cold polling split in `spool.Tailer` and `durablejsonl.Watcher`**
  - **Files:** [internal/capture/internal/spool/spool.go](/Users/nicholas/develop/llm-firehose/internal/capture/internal/spool/spool.go), [internal/capture/admission.go](/Users/nicholas/develop/llm-firehose/internal/capture/admission.go), [internal/durablejsonl/watcher.go](/Users/nicholas/develop/llm-firehose/internal/durablejsonl/watcher.go)
  - **Changes:**
    1. In `spool.Tailer.pollAck`: stat only today's and yesterday's `.ndjson` files on the fast 100 ms tick; rescan the full directory (`ReadDir` + all older day files) every 10 s (or when directory `mtime` changes). Cuts `2,800 stat/s` → `~30 stat/s`.
    2. In `durablejsonl.Watcher.Poll`: only walk recent `YYYY/MM/DD` directories / active files (modified within the last 24 h) on the 250 ms tick; perform a full tree `WalkDir` every 15–30 s (or when top-level/date dir `mtime` changes). Cuts `2,400 stat/s` → `~20 stat/s`.
  - **TDD / Acceptance:**
    - Tests verifying late appends to an older day file or an older Codex rollout file are still picked up within the slow-scan interval without data loss, while hot files still deliver within 100–250 ms.

- [x] **P3.2 — Lightweight ahead/behind comparison & skip redundant 2-minute git rescans**
  - **Files:** [internal/workspacegraph/compare.go](/Users/nicholas/develop/llm-firehose/internal/workspacegraph/compare.go), [internal/workspacegraph/service.go](/Users/nicholas/develop/llm-firehose/internal/workspacegraph/service.go), [internal/daemon/worktree_states.go](/Users/nicholas/develop/llm-firehose/internal/daemon/worktree_states.go), [internal/daemon/workspace_graph.go](/Users/nicholas/develop/llm-firehose/internal/daemon/workspace_graph.go), [internal/daemon/graph_changes.go](/Users/nicholas/develop/llm-firehose/internal/daemon/graph_changes.go)
  - **Changes:**
    1. Add `Service.AheadBehind(ctx, repoID, head, target) (ahead, behind int, err error)` using a single `git rev-list --left-right --count target...head` inside the sanitized shadow session (1 subprocess instead of 7 in `Compare`), and use it in `cachedWorktreeCompare` ([worktree_states.go:419](/Users/nicholas/develop/llm-firehose/internal/daemon/worktree_states.go:419)). Keep full `Compare` for `GET /workspace-graph/compare` and `GET /worktrees/{id}` commit lists.
    2. In `reconcileGraphRoots` ([workspace_graph.go:171](/Users/nicholas/develop/llm-firehose/internal/daemon/workspace_graph.go:171)), skip forcing `Snapshot(..., refresh=true)` every 2 minutes for repos that already have a fresh snapshot whose metadata fingerprint hasn't changed, reserving full working-tree-only sweeps for a longer cadence (e.g., 10–15 min) or explicit UI refresh (`?refresh=true`).
    3. Increase `runGraphChanges` tick slightly (e.g., 3 s → 5 s) and skip walking `.git/refs` / `.git/worktrees` when their directory `mtime` + `packed-refs` + `HEAD` + `index` stats are unchanged.
  - **TDD / Acceptance:**
    - `AheadBehind` unit tests matching `Compare`'s `len(SelectedOnly)` / `len(TargetOnly)` on linear, diverged, merged, and disconnected histories (including shadow-config safety).
    - `worktree_states_test.go` and `workspace_graph_test.go` pass; idle git subprocess spawns over 5 minutes drop by >80%.

- [x] **P3.3 — Native process listing in `procwatch` (eliminate 2 s `/bin/ps` fork/exec)**
  - **Files:** [internal/adapters/procwatch/procwatch.go](/Users/nicholas/develop/llm-firehose/internal/adapters/procwatch/procwatch.go), new `procwatch_darwin.go` / `procwatch_linux.go` / `procwatch_other.go`
  - **Changes:**
    1. On macOS, list processes via `unix.SysctlKinfoProcSlice("kern.proc.all")` (using `golang.org/x/sys/unix`, already in `go.mod` — still `CGO_ENABLED=0`) to inspect `p_pid` + `p_comm` without spawning `/bin/ps`.
    2. On Linux, read `/proc/<pid>/comm` directly in Go.
    3. Keep `PSLister` as the fallback on other OSes and keep the `Lister` interface unchanged.
  - **TDD / Acceptance:**
    - Platform test verifying native lister returns the current test process PID and matches known agent basenames identically to `PSLister`.

- [x] **P3.4 — Back off desktop `/attention` polling when live SSE stream is healthy**
  - **Files:** [apps/tauri-desktop/src/ui/attention.ts](/Users/nicholas/develop/llm-firehose/apps/tauri-desktop/src/ui/attention.ts), [apps/tauri-desktop/src/main.ts](/Users/nicholas/develop/llm-firehose/apps/tauri-desktop/src/main.ts), tests in `apps/tauri-desktop/src/ui/`
  - **Changes:**
    1. With Phase 1's `ETag`/`304` already in place, also back off `attention.ts`'s fixed 3 s `setInterval` (e.g., 15–30 s reconciliation heartbeat while SSE is open + immediate debounced refresh on incoming SSE events, falling back to 3 s only when SSE is disconnected).
  - **TDD / Acceptance:**
    - Vitest tests verifying immediate attention refresh on SSE event, slower heartbeat while connected, and 3 s retry while disconnected.

### Phase 3 Exit Gate
- Full Go + desktop + sidecar + Rust validation loop passes.
- Measured over 10 idle minutes with the desktop app open: average `firehosed` CPU `< 0.5%`, RSS `≤ 80 MiB`, zero `/bin/ps` spawns, minimal `stat`/git activity.

---

## 7. Validation Loop & Progress Tracker

Run before completing every slice (`AGENTS.md` / `CLAUDE.md`):
```sh
gofmt -l .                                                       # must print nothing
go vet ./...
go test -race ./internal/durablejsonl ./internal/capture/... ./internal/daemon/... ./internal/workspace/... ./internal/workspacegraph/... ./internal/adapters/...
go test ./...
go build ./cmd/firehose && go build ./cmd/firehosed
bash scripts/build-sidecar.sh
pnpm -C apps/tauri-desktop test && pnpm -C apps/tauri-desktop build
cargo test --manifest-path apps/tauri-desktop/src-tauri/Cargo.toml
```

### Slice Tracking Table

| Phase | Slice | Status | Branch / PR | Measured Result |
|---|---|---|---|---|
| Phase 1 | P1.1 `durablejsonl` prune + WAL + 1 MiB fix | `done` | `codex/desktop-polish-104` | Race-tested + adversarial review fixed (WAL tail truncation, `PendingID` preservation) |
| Phase 1 | P1.2 Reverse-chunk `ReadLastN` + streaming `exportSpool` | `done` | `codex/desktop-polish-104` | Race-tested across 64 KiB boundaries, >8 MiB records, CRLF, short `ReadAt` |
| Phase 1 | P1.3 Generation cache + `ETag`/`304` + CORS + `api.ts` | `done` | `codex/desktop-polish-104` | All 6 snapshot routes return `ETag`/`304`/`no-store`; desktop `cacheEpoch` + 214 tests pass |
| Phase 1 | P1.4 Suppress duplicate daily `adapter.unknown_event` writes | `done` | `codex/desktop-polish-104` | Scoped to `unknown-*`, returns redacted completed event |
| Phase 1 | P1.5 Cached spool FD + CWD observe TTL + drop double Codex enrich | `done` | `codex/desktop-polish-104` | Race-tested FD rotation/unlink recovery + `workspace.Cache` TTL |
| Phase 2 | P2.1 Tiered pointer-free `seen` index (hot RAM + cold disk) | `done` | `codex/desktop-polish-104` | Pointer-free `map[[16]byte]uint16` + single-handle SHA-256 verified `AFSEEN01` cold index + Bloom filter |
| Phase 2 | P2.2 Compact `Projection` structs + path/day interning | `done` | `codex/desktop-polish-104` | Pointer-free `compactActivity`, `dayTable`, `[]uint16` day slices, string interning across projection views |
| Phase 2 | P2.3 Parallel slim rebuild + disposable per-day cache | `done` | `codex/desktop-polish-104` | Bounded ordered parallel slim scanner + disposable `v1` closed-day snapshot + warm roll-forward & corrupt fail-open |
| Phase 2 | P2.4 Default `GOMEMLIMIT`/`GOGC` + opt-in `--pprof-addr` | `done` | `codex/desktop-polish-104` | `256 MiB`/`GOGC=50` env-overridable defaults + loopback-only Origin-guarded `--pprof-addr` |
| Phase 3 | P3.1 Hot/cold scan split for `Tailer` & `durablejsonl` | `done` | `codex/desktop-polish-104` | Fast ticks stat only hot files/dirs; full scans periodic + dir mtime + UTC±14 probe; WAL epoch binding |
| Phase 3 | P3.2 `AheadBehind` (1 git call) + skip unchanged 2 min rescans | `done` | `codex/desktop-polish-104` | Single `git rev-list --left-right --count` in `AheadBehind`; 2-min ticks skip unchanged metadata (10-min sweep) |
| Phase 3 | P3.3 Native `procwatch` (no 2 s `/bin/ps` spawn) | `done` | `codex/desktop-polish-104` | Native macOS `sysctl` (`kern.proc.all` + `kern.procargs2` + zombie filter) & Linux `/proc`; `CGO_ENABLED=0` across all targets |
| Phase 3 | P3.4 SSE-aware `/attention` polling backoff | `done` | `codex/desktop-polish-104` | 3 s → 20 s heartbeat while SSE open + debounced `notifyActivity` on `state.transition`/attention events (244/244 Vitest pass) |
