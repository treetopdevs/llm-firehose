package projection

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
)

func TestSeenIndexCompactAndColdSpillEquivalence(t *testing.T) {
	dir := t.TempDir()
	cacheDir := t.TempDir()
	// 5 days so days 1..2 spill to cold on-disk index while recent days stay hot.
	writeSyntheticSpool(t, dir, 5, 500)
	// Add non-hex, uppercase hex, and cross-day replay IDs.
	extra := strings.Join([]string{
		`{"schema_version":1,"id":"unknown-0123456789abcdef0123456789abcdef","time":"2026-09-01T10:00:00Z","source":"claude-code","category":"meta","name":"adapter.unknown_event","severity":"warn","summary":"u"}`,
		`{"schema_version":1,"id":"ABCDEF0123456789ABCDEF0123456789","time":"2026-09-01T11:00:00Z","source":"generic","category":"meta","summary":"upper"}`,
		`{"schema_version":1,"id":"abcdef0123456789abcdef0123456789","time":"2026-09-02T11:00:00Z","source":"generic","category":"meta","summary":"lower"}`,
	}, "\n") + "\n"
	f, err := os.OpenFile(filepath.Join(dir, "2026-09-01.ndjson"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(extra); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	want := referenceBuild(t, dir)
	got, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("BuildWithCache: %v", err)
	}
	defer got.Close()

	// Verify exact EventDay parity for every ID in reference build plus absent IDs.
	for id := range want.seenMapForTest() {
		if g, w := got.EventDay(id), want.EventDay(id); g != w {
			t.Fatalf("EventDay(%q) = %q, want %q", id, g, w)
		}
	}
	for _, absent := range []string{"", "0000000000000000000000000000ffff", "ffffffffffffffffffffffffffffffff", "not-in-spool"} {
		if g := got.EventDay(absent); g != "" {
			t.Fatalf("EventDay(%q) = %q, want empty", absent, g)
		}
	}
	// Case sensitivity: uppercase and lowercase 32-hex IDs must remain distinct.
	if got.EventDay("ABCDEF0123456789ABCDEF0123456789") != "2026-09-01" {
		t.Fatalf("uppercase hex day = %q", got.EventDay("ABCDEF0123456789ABCDEF0123456789"))
	}
	if got.EventDay("abcdef0123456789abcdef0123456789") != "2026-09-02" {
		t.Fatalf("lowercase hex day = %q", got.EventDay("abcdef0123456789abcdef0123456789"))
	}
}

func assertViewsEqual(t *testing.T, got, want *Projection) {
	t.Helper()
	if !reflect.DeepEqual(got.gap, want.gap) {
		t.Fatalf("gap=%+v, want %+v", got.gap, want.gap)
	}
	if !reflect.DeepEqual(got.Sessions(), want.Sessions()) {
		t.Fatalf("Sessions differ")
	}
	if !reflect.DeepEqual(got.Traces(), want.Traces()) {
		t.Fatalf("Traces differ")
	}
	if !reflect.DeepEqual(got.Files(), want.Files()) {
		t.Fatalf("Files differ")
	}
	if !reflect.DeepEqual(got.FileSessions(), want.FileSessions()) {
		t.Fatalf("FileSessions differ")
	}
	if !reflect.DeepEqual(got.Worktrees(), want.Worktrees()) {
		t.Fatalf("Worktrees differ")
	}
	if !reflect.DeepEqual(got.Inbox(), want.Inbox()) {
		t.Fatalf("Inbox differs")
	}
	if !reflect.DeepEqual(got.ErrorSignatures(""), want.ErrorSignatures("")) {
		t.Fatalf("ErrorSignatures differ")
	}
	if !reflect.DeepEqual(got.TimelineDays(nil, ""), want.TimelineDays(nil, "")) {
		t.Fatalf("TimelineDays differ")
	}
	if got.ReadGap() != want.ReadGap() {
		t.Fatalf("ReadGap=%v, want %v", got.ReadGap(), want.ReadGap())
	}
	for _, s := range want.Sessions() {
		if !reflect.DeepEqual(got.SessionDays(s.ID), want.SessionDays(s.ID)) {
			t.Fatalf("SessionDays(%s) differ", s.ID)
		}
		if !reflect.DeepEqual(got.ErrorSignatures(s.ID), want.ErrorSignatures(s.ID)) {
			t.Fatalf("ErrorSignatures(%s) differ", s.ID)
		}
	}
	for _, tr := range want.Traces() {
		if !reflect.DeepEqual(got.TraceDays(tr.ID), want.TraceDays(tr.ID)) {
			t.Fatalf("TraceDays(%s) differ", tr.ID)
		}
	}
	for id := range want.seenMapForTest() {
		if g, w := got.EventDay(id), want.EventDay(id); g != w {
			t.Fatalf("EventDay(%q)=%q, want %q", id, g, w)
		}
	}
	// Verify ActivityRecords parity across all known repo identities.
	from := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	for repoID := range want.activityByRepo {
		repo := want.str(repoID)
		var ga, wa []ActivityRecord
		_ = got.ActivityRecords(context.Background(), []string{repo}, from, to, func(r ActivityRecord) bool {
			ga = append(ga, r)
			return true
		})
		_ = want.ActivityRecords(context.Background(), []string{repo}, from, to, func(r ActivityRecord) bool {
			wa = append(wa, r)
			return true
		})
		if !reflect.DeepEqual(ga, wa) {
			t.Fatalf("ActivityRecords(%q) differ: got %d want %d", repo, len(ga), len(wa))
		}
	}
}

func TestBuildWithCacheWarmAppendInvalidateAndCorruptRecovery(t *testing.T) {
	defer setBuildNow(time.Date(2026, 9, 10, 10, 30, 0, 0, time.UTC))()
	dir := t.TempDir()
	cacheDir := t.TempDir()
	for i, data := range fixtureFiles(t) {
		writeDayFile(t, dir, time.Date(2026, 10, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02"), data)
	}
	// Add a 4th day with a corrupt line + duplicate ID so gap/dedupe paths are cached.
	writeDayFile(t, dir, "2026-10-04", []byte("{corrupt\n"+
		`{"schema_version":1,"id":"000000000000000000000000000000a1","time":"2026-10-04T09:00:00Z","source":"claude-code","session_id":"s-day4","category":"file","name":"PostToolUse:Edit","repo_id":"/repo/x","payload":{"file_path":"/repo/x/a.go"}}`+"\n"))

	want1 := referenceBuild(t, dir)
	cold, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("cold BuildWithCache: %v", err)
	}
	assertViewsEqual(t, cold, want1)
	_ = cold.Close()

	v1Dir := filepath.Join(cacheDir, "v1")
	snapPath := filepath.Join(v1Dir, snapshotFileName)
	snapInfoBefore, err := os.Stat(snapPath)
	if err != nil {
		t.Fatalf("expected snapshot after cold build: %v", err)
	}

	// Prove tryLoadSnapshot actually hits with covered == 3 (days 1..3 closed).
	files1, err := spool.SpoolDayFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta1, err := statSpoolFiles(files1)
	if err != nil {
		t.Fatal(err)
	}
	if loaded, _, _, covered, ok := tryLoadSnapshot(v1Dir, dir, meta1); !ok || covered != 3 {
		t.Fatalf("expected warm snapshot hit with covered=3, got ok=%v covered=%d", ok, covered)
	} else {
		_ = loaded.Close()
	}

	// Warm build must hit cache (without rewriting snapshot) and match referenceBuild identically.
	warm, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("warm BuildWithCache: %v", err)
	}
	assertViewsEqual(t, warm, want1)
	_ = warm.Close()
	snapInfoAfter, err := os.Stat(snapPath)
	if err != nil {
		t.Fatal(err)
	}
	if !snapInfoAfter.ModTime().Equal(snapInfoBefore.ModTime()) || snapInfoAfter.Size() != snapInfoBefore.Size() {
		t.Fatalf("warm hit rewrote snapshot unexpectedly")
	}

	// Append to newest day file: warm cache still covers days 1..3 and scans day 4.
	f, err := os.OpenFile(filepath.Join(dir, "2026-10-04.ndjson"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"schema_version":1,"id":"000000000000000000000000000000a2","time":"2026-10-04T10:00:00Z","source":"claude-code","session_id":"s-day4","category":"file","name":"PostToolUse:Edit","repo_id":"/repo/x","payload":{"file_path":"/repo/x/b.go"}}` + "\n")
	f.Close()

	want2 := referenceBuild(t, dir)
	warm2, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("warm after tail append: %v", err)
	}
	assertViewsEqual(t, warm2, want2)
	_ = warm2.Close()

	// Mutate a closed past day file: cache manifest must invalidate automatically.
	fOld, err := os.OpenFile(filepath.Join(dir, "2026-10-01.ndjson"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fOld.WriteString(`{"schema_version":1,"id":"000000000000000000000000000000a3","time":"2026-10-01T23:59:00Z","source":"generic","session_id":"s-mutated","category":"meta","summary":"late"}` + "\n")
	fOld.Close()

	metaMut, err := statSpoolFiles(files1)
	if err != nil {
		t.Fatal(err)
	}
	if loaded, _, _, _, ok := tryLoadSnapshot(v1Dir, dir, metaMut); ok {
		_ = loaded.Close()
		t.Fatal("expected snapshot miss after mutating closed past day")
	}

	want3 := referenceBuild(t, dir)
	rebuilt, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("rebuild after past-day mutation: %v", err)
	}
	assertViewsEqual(t, rebuilt, want3)
	_ = rebuilt.Close()

	// Add a 5th day so the previously open day 4 closes and rolls into the cached snapshot.
	writeDayFile(t, dir, "2026-10-05", []byte(
		`{"schema_version":1,"id":"000000000000000000000000000000a4","time":"2026-10-05T08:00:00Z","source":"generic","session_id":"s-day5","category":"meta","summary":"day5"}`+"\n"))
	want4 := referenceBuild(t, dir)
	rolled, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("warm roll-forward BuildWithCache: %v", err)
	}
	assertViewsEqual(t, rolled, want4)
	_ = rolled.Close()

	files5, err := spool.SpoolDayFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta5, err := statSpoolFiles(files5)
	if err != nil {
		t.Fatal(err)
	}
	if loaded, _, _, covered, ok := tryLoadSnapshot(v1Dir, dir, meta5); !ok || covered != 4 {
		t.Fatalf("expected rolled snapshot hit with covered=4, got ok=%v covered=%d", ok, covered)
	} else {
		_ = loaded.Close()
	}

	// Corrupt cold seen index alone first: SHA-256 verification must fail open.
	coldPath := filepath.Join(v1Dir, coldSeenFileName)
	if _, err := os.Stat(coldPath); err != nil {
		t.Fatalf("expected cold seen index at %s: %v", coldPath, err)
	}
	_ = os.WriteFile(coldPath, []byte("corrupt-cold-seen"), 0o600)
	if loaded, _, _, _, ok := tryLoadSnapshot(v1Dir, dir, meta5); ok {
		_ = loaded.Close()
		t.Fatal("expected snapshot miss after corrupting cold seen index")
	}
	recoveredCold, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("corrupt cold index should fail open, got err: %v", err)
	}
	assertViewsEqual(t, recoveredCold, want4)
	_ = recoveredCold.Close()

	// Corrupt all cache files in v1: BuildWithCache must silently fail open to full rebuild.
	entries, err := os.ReadDir(v1Dir)
	if err != nil || len(entries) == 0 {
		t.Fatalf("expected cache files in %s, err=%v", v1Dir, err)
	}
	corrupted := 0
	for _, e := range entries {
		if !e.IsDir() {
			_ = os.WriteFile(filepath.Join(v1Dir, e.Name()), []byte("corrupt-cache-bytes"), 0o600)
			corrupted++
		}
	}
	if corrupted == 0 {
		t.Fatalf("expected at least one cache file to corrupt in %s", v1Dir)
	}
	recovered, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("corrupt cache should fail open, got err: %v", err)
	}
	assertViewsEqual(t, recovered, want4)
	_ = recovered.Close()
}

func TestBuildWithCacheReducesLiveHeap(t *testing.T) {
	const days, perDay = 5, 6000
	dir := t.TempDir()
	cacheDir := t.TempDir()
	writeSyntheticSpool(t, dir, days, perDay)

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	ix, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("BuildWithCache: %v", err)
	}
	defer ix.Close()
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(ix)

	// 30,000 events with cold-spilled seen + compact activity should retain well
	// under 32 MiB of live heap (previously >70 MiB).
	var live uint64
	if after.HeapAlloc > before.HeapAlloc {
		live = after.HeapAlloc - before.HeapAlloc
	}
	if live > 32<<20 {
		t.Fatalf("live heap delta = %.1f MiB for %d events, want <= 32 MiB", float64(live)/(1<<20), days*perDay)
	}
	// Verify lookup still succeeds for an event from day 1 (spilled to cold index).
	if got := ix.EventDay(fmt.Sprintf("%032x", 0)); got != "2026-09-01" {
		t.Fatalf("spilled day-1 EventDay = %q, want 2026-09-01", got)
	}
	_ = event.CurrentSchemaVersion
}

func TestBuildWithCacheSkipsSingleOpenDay(t *testing.T) {
	dir := t.TempDir()
	cacheDir := t.TempDir()
	writeDayFile(t, dir, "2026-10-01", []byte(
		`{"schema_version":1,"id":"000000000000000000000000000000b1","time":"2026-10-01T08:00:00Z","source":"generic","category":"meta","summary":"only day"}`+"\n"))

	ix, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("BuildWithCache: %v", err)
	}
	defer ix.Close()

	if _, err := os.Stat(filepath.Join(cacheDir, "v1", snapshotFileName)); !os.IsNotExist(err) {
		t.Fatalf("single open day should not write closed-day snapshot, stat err=%v", err)
	}
	if ix.EventDay("000000000000000000000000000000b1") != "2026-10-01" {
		t.Fatalf("EventDay missing for single open day")
	}
}

func TestSeenIndexSpillColdFailureRetainsColdIDs(t *testing.T) {
	dir := t.TempDir()
	coldPath := filepath.Join(dir, coldSeenFileName)
	s := newSeenIndex()
	defer s.close()

	id1 := fmt.Sprintf("%032x", 1)
	id2 := fmt.Sprintf("%032x", 2)
	s.add(id1, 1)
	s.add(id2, 2)
	if _, err := s.spillCold(coldPath, map[uint16]bool{2: true}); err != nil {
		t.Fatalf("initial spillCold: %v", err)
	}
	if s.coldCount != 1 || s.lookup(id1) != 1 {
		t.Fatalf("expected id1 spilled to cold index, coldCount=%d lookup=%d", s.coldCount, s.lookup(id1))
	}

	// Make target path a directory so os.Rename fails after s.close(), and
	// remove the old file path before spill so reopen cannot succeed either.
	blockerDir := filepath.Join(dir, "blocker-dir")
	if err := os.MkdirAll(blockerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Remove oldPath after readAllCold cannot be simulated directly, so pass a
	// directory as the target and verify lookup still returns 1 either via
	// reopened oldPath or restored hotHex.
	if _, err := s.spillCold(blockerDir, map[uint16]bool{}); err == nil {
		t.Fatal("expected spillCold into existing directory to fail")
	}
	if got := s.lookup(id1); got != 1 {
		t.Fatalf("cold ID lost after failed spillCold: got %d, want 1", got)
	}
	if got := s.lookup(id2); got != 2 {
		t.Fatalf("hot ID lost after failed spillCold: got %d, want 2", got)
	}
}

func TestBuildEquivalenceSlimEdgeCases(t *testing.T) {
	dir := t.TempDir()
	// Exercise unicode-escaped session_title & apply_patch keys plus duplicate
	// payload/raw keys where an earlier key has the wrong JSON type.
	lines := strings.Join([]string{
		`{"schema_version":1,"id":"000000000000000000000000000000c1","time":"2026-10-01T08:00:00Z","source":"codex","session_id":"s-esc","category":"meta","summary":"titled","payload":{"session\u005ftitle":"Escaped Title"}}`,
		`{"schema_version":1,"id":"000000000000000000000000000000c2","time":"2026-10-01T08:01:00Z","source":"codex","session_id":"s-esc","category":"tool","repo_id":"/repo/r","worktree_id":"/repo/r","summary":"patch","payload":{"tool_name":"apply\u005fpatch","input":"*** Begin Patch\n*** Update File: escaped.go\n*** End Patch"}}`,
		`{"schema_version":1,"id":"000000000000000000000000000000c3","time":"2026-10-01T08:02:00Z","source":"generic","category":"meta","summary":"dup payload","payload":123,"payload":{}}`,
		`{"schema_version":1,"id":"000000000000000000000000000000c4","time":"2026-10-01T08:03:00Z","source":"generic","category":"meta","summary":"dup raw","raw":123,"raw":"ok"}`,
	}, "\n") + "\n"
	writeDayFile(t, dir, "2026-10-01", []byte(lines))
	assertBuildEquivalent(t, dir)

	ix, err := Build(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !ix.ReadGap() {
		t.Fatal("expected readGap from duplicate wrong-type payload/raw keys")
	}
	sess, ok := ix.Session("s-esc")
	if !ok || sess.Title != "Escaped Title" {
		t.Fatalf("unicode-escaped session_title lost: ok=%v title=%q", ok, sess.Title)
	}
	wts := ix.Worktrees()
	if len(wts) != 1 || len(wts[0].Paths) != 1 || wts[0].Paths[0] != "escaped.go" {
		t.Fatalf("unicode-escaped apply_patch path lost: %+v", wts)
	}
}

func TestBuildWithCacheExcludesActivelyModifiedPastDay(t *testing.T) {
	dir := t.TempDir()
	cacheDir := t.TempDir()
	base := time.Date(2026, 10, 1, 8, 0, 0, 0, time.UTC)
	for i := range 5 {
		day := base.AddDate(0, 0, i).Format("2006-01-02")
		line := fmt.Sprintf(`{"schema_version":1,"id":"%032x","time":"%sT08:00:00Z","source":"generic","category":"meta","summary":"d%d"}`+"\n", i+1, day, i+1)
		writeDayFile(t, dir, day, []byte(line))
	}
	// Age days 1..3 (> 10m ago) while day 4 (2026-10-04) is actively being written now.
	old := time.Now().Add(-2 * time.Hour)
	for _, day := range []string{"2026-10-01", "2026-10-02", "2026-10-03"} {
		_ = os.Chtimes(filepath.Join(dir, day+".ndjson"), old, old)
	}

	ix1, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("cold BuildWithCache: %v", err)
	}
	_ = ix1.Close()

	// Append to actively-written past day 4 (2026-10-04): snapshot must cover only
	// days 1..3 (covered == 3) and still HIT on warm reload!
	f, err := os.OpenFile(filepath.Join(dir, "2026-10-04.ndjson"), os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"schema_version":1,"id":"00000000000000000000000000000099","time":"2026-10-04T09:00:00Z","source":"generic","category":"meta","summary":"late-catchup"}` + "\n")
	f.Close()

	files, _ := spool.SpoolDayFiles(dir)
	meta, _ := statSpoolFiles(files)
	loaded, _, _, covered, ok := tryLoadSnapshot(filepath.Join(cacheDir, "v1"), dir, meta)
	if !ok || covered != 3 {
		t.Fatalf("expected warm cache hit covering immutable days 1..3 (covered=3), got ok=%v covered=%d", ok, covered)
	}
	_ = loaded.Close()

	want := referenceBuild(t, dir)
	ix2, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatalf("warm BuildWithCache: %v", err)
	}
	defer ix2.Close()
	assertViewsEqual(t, ix2, want)
}
