package projection

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"agentfirehose/internal/capture/internal/spool"
	"agentfirehose/internal/event"
)

// pinClock fixes the rebuild clock an hour ahead, so every file a test writes
// counts as quiet unless the test stamps it with the pinned instant itself.
func pinClock(t *testing.T) time.Time {
	t.Helper()
	pin := time.Now().Add(time.Hour).Truncate(time.Second)
	t.Cleanup(setBuildNow(pin))
	return pin
}

// scans records the day files a rebuild read, in fold order.
func scans(t *testing.T) *[]string {
	t.Helper()
	var got []string
	prev := onFileScanned
	onFileScanned = func(path string, _ int) { got = append(got, strings.TrimSuffix(filepath.Base(path), ".ndjson")) }
	t.Cleanup(func() { onFileScanned = prev })
	return &got
}

func dayName(i int) string {
	return time.Date(2026, 10, 1+i, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
}

func appendLine(t *testing.T, dir, day, line string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, day+".ndjson"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		t.Fatal(err)
	}
}

func buildAndClose(t *testing.T, dir, cacheDir string) {
	t.Helper()
	ix, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := ix.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestLateRecordRefoldsOnlyFromACheckpoint(t *testing.T) {
	// However old the history, a record up to three days late must cost at
	// most the few days since a checkpoint.
	for _, days := range []int{9, 10, 11, 12} {
		for lag := 1; lag <= 3; lag++ {
			t.Run(fmt.Sprintf("days=%d lag=%d", days, lag), func(t *testing.T) {
				pinClock(t)
				dir, cacheDir := t.TempDir(), t.TempDir()
				writeSyntheticSpool(t, dir, days, 40)
				buildAndClose(t, dir, cacheDir)

				lateDay := time.Date(2026, 9, days-lag, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
				appendLine(t, dir, lateDay, `{"schema_version":1,"id":"late-1","time":"`+lateDay+`T23:00:00Z","source":"generic","session_id":"session-0","category":"meta","summary":"late"}`+"\n")
				read := scans(t)
				got, err := BuildWithCache(dir, cacheDir)
				if err != nil {
					t.Fatal(err)
				}
				defer got.Close()
				if len(*read) > lag+4 || !slices.Contains(*read, lateDay) {
					t.Fatalf("read %d day files %v after one record %d days late", len(*read), *read, lag)
				}
				onFileScanned = nil
				want := referenceBuild(t, dir)
				assertViewsEqual(t, got, want)
			})
		}
	}
}

func TestAdvanceCoversDaysClosedSinceStartup(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeSyntheticSpool(t, dir, 9, 40)
	buildAndClose(t, dir, cacheDir)

	// Three more days arrive while the daemon stays up.
	for i := 10; i <= 12; i++ {
		day := fmt.Sprintf("2026-09-%02d", i)
		appendLine(t, dir, day, `{"schema_version":1,"id":"roll-`+day+`","time":"`+day+`T01:00:00Z","source":"generic","category":"meta","summary":"new day"}`+"\n")
		advanced, err := Advance(context.Background(), dir, cacheDir)
		if err != nil || !advanced {
			t.Fatalf("Advance after %s: advanced=%v err=%v", day, advanced, err)
		}
	}
	read := scans(t)
	if advanced, err := Advance(context.Background(), dir, cacheDir); err != nil || advanced || len(*read) != 0 {
		t.Fatalf("idle Advance: advanced=%v err=%v read=%v", advanced, err, *read)
	}
	got, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if !slices.Equal(*read, []string{"2026-09-12"}) {
		t.Fatalf("restart read %v, want only the open day", *read)
	}
	onFileScanned = nil
	assertViewsEqual(t, got, referenceBuild(t, dir))
}

// The engine asks every few minutes. Until a closed day changes that must cost
// one stat per file: where a file has no kernel change token its identity is a
// hash of the whole file, so a full check would read the entire spool.
func TestAdvancerSkipsUnchangedClosedDays(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeSyntheticSpool(t, dir, 6, 40)
	a := NewAdvancer(dir, cacheDir)
	advance := func(want bool, when string) {
		t.Helper()
		if got, err := a.Advance(context.Background()); err != nil || got != want {
			t.Fatalf("%s: advanced=%v err=%v, want %v", when, got, err, want)
		}
	}
	advance(true, "first check")
	// Without its checkpoints a full check would have to fold again.
	if err := os.RemoveAll(filepath.Join(cacheDir, snapshotSubdir)); err != nil {
		t.Fatal(err)
	}
	advance(false, "nothing changed")
	line := func(id, day string) string {
		return `{"schema_version":1,"id":"` + id + `","time":"` + day + `T01:00:00Z","source":"generic","category":"meta","summary":"d"}` + "\n"
	}
	appendLine(t, dir, "2026-09-06", line("open", "2026-09-06"))
	advance(false, "only the open day changed")
	appendLine(t, dir, "2026-09-02", line("late", "2026-09-02"))
	advance(true, "late record in a closed day")
	appendLine(t, dir, "2026-09-07", line("roll", "2026-09-07"))
	advance(true, "day rollover")
}

// A cache that cannot be written, such as on a full disk, is not refolded on
// every check, and a cancelled check is not taken for a finished one.
func TestAdvancerRetriesOnlyWhenItCanHelp(t *testing.T) {
	pinClock(t)
	dir := t.TempDir()
	writeSyntheticSpool(t, dir, 4, 40)
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a := NewAdvancer(dir, blocked)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if advanced, err := a.Advance(cancelled); advanced || err == nil {
		t.Fatalf("cancelled: advanced=%v err=%v", advanced, err)
	}
	read := scans(t)
	if advanced, _ := a.Advance(context.Background()); advanced || len(*read) == 0 {
		t.Fatalf("after cancel: advanced=%v read=%v", advanced, *read)
	}
	*read = nil
	if advanced, _ := a.Advance(context.Background()); advanced || len(*read) != 0 {
		t.Fatalf("unwritable cache folded again: advanced=%v read=%v", advanced, *read)
	}
}

func TestAdvanceStopsWhenCancelled(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeSyntheticSpool(t, dir, 3, 600)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if advanced, err := Advance(ctx, dir, cacheDir); advanced || err == nil {
		t.Fatalf("cancelled Advance: advanced=%v err=%v", advanced, err)
	}
}

// A live Projection reads cold ids through the handle it opened, so another
// writer pruning its checkpoint must not cost it dedupe or canonical days.
func TestPrunedCheckpointKeepsLiveProjectionDeduping(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeSyntheticSpool(t, dir, 9, 40)
	buildAndClose(t, dir, cacheDir)
	live, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()
	if live.seen.coldCount == 0 {
		t.Fatal("live projection has no cold ids; the test proves nothing")
	}
	held := live.seen.coldPath

	for i := 10; i <= 20; i++ {
		day := fmt.Sprintf("2026-09-%02d", i)
		appendLine(t, dir, day, `{"schema_version":1,"id":"roll-`+day+`","time":"`+day+`T01:00:00Z","source":"generic","category":"meta","summary":"new day"}`+"\n")
		if _, err := Advance(context.Background(), dir, cacheDir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(held); !os.IsNotExist(err) {
		t.Fatalf("the live checkpoint was not pruned: %v", err)
	}
	oldest := fmt.Sprintf("%032x", 0) // first id writeSyntheticSpool assigns
	if got := live.EventDay(oldest); got != "2026-09-01" {
		t.Fatalf("EventDay after prune = %q", got)
	}
	if _, fresh := live.ApplyResult(event.Event{ID: oldest, Time: time.Date(2026, 9, 9, 0, 0, 0, 0, time.UTC), Source: "generic", Category: event.CategoryMeta}); fresh {
		t.Fatal("a pruned checkpoint let a cold id count twice")
	}
}

// The live fold keeps worktree paths out of the interner so evicted ones can be
// freed; a load that interns them would carry every evicted path into each
// later checkpoint.
func TestLoadedCheckpointInternsOnlyWhatARebuildInterns(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	for _, day := range []string{"2026-09-01", "2026-09-02"} {
		appendLine(t, dir, day, `{"schema_version":1,"id":"wt-`+day+`","time":"`+day+`T01:00:00Z","source":"codex","category":"tool","summary":"edit","repo_id":"R1","worktree_id":"W1","payload":{"tool_name":"apply_patch","input":"*** Update File: only/in-worktree.go\n"}}`+"\n")
	}
	buildAndClose(t, dir, cacheDir)
	read := scans(t)
	got, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if !slices.Equal(*read, []string{"2026-09-02"}) {
		t.Fatalf("read %v, want a resumed checkpoint", *read)
	}
	onFileScanned = nil
	if wt := got.Worktrees(); len(wt) != 1 || !slices.Contains(wt[0].Paths, "only/in-worktree.go") {
		t.Fatalf("worktree paths not carried: %+v", wt)
	}
	if _, ok := got.strToID["only/in-worktree.go"]; ok {
		t.Error("load interned a worktree path, which a rebuild does not")
	}
}

// Whatever an older or newer binary, or a crash, leaves in the cache is either
// ignored or removed; none of it may reach the Projection.
func TestForeignCacheFilesAreDiscarded(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeSyntheticSpool(t, dir, 3, 40)
	files, err := spool.SpoolDayFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	meta, err := statSpoolFiles(files)
	if err != nil {
		t.Fatal(err)
	}
	stems := checkpointStems(dir, meta)
	root := filepath.Join(cacheDir, snapshotSubdir)
	v3 := filepath.Join(cacheDir, "v3")
	for _, d := range []string{root, v3} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Intact checksum, previous format: only the magic tells it apart.
	old := []byte("AFPROJ03 not a v4 payload")
	sum := sha256.Sum256(old)
	planted := map[string][]byte{
		filepath.Join(root, stems[3]+snapshotExt):            append(old, sum[:]...),
		filepath.Join(root, stems[2]+snapshotExt):            {},
		filepath.Join(root, stems[1]+coldSeenExt):            []byte("interrupted before its snapshot"),
		filepath.Join(root, ".proj-snap-crash.tmp"):          []byte("half"),
		filepath.Join(root, ".seen-cold-crash.tmp"):          []byte("half"),
		filepath.Join(root, ".proj-snap-busy.tmp"):           []byte("another writer"),
		filepath.Join(v3, "projection-snapshot.v3.bin"):      []byte("AFPROJ03"),
		filepath.Join(v3, "seen-cold.v3.bin"):                []byte("x"),
		filepath.Join(root, checkpointPrefix+"000099-0.bin"): []byte("stale"),
	}
	for path, data := range planted {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	aged := time.Now().Add(-2 * staleTempAge)
	for _, name := range []string{".proj-snap-crash.tmp", ".seen-cold-crash.tmp"} {
		if err := os.Chtimes(filepath.Join(root, name), aged, aged); err != nil {
			t.Fatal(err)
		}
	}

	read := scans(t)
	got, err := BuildWithCache(dir, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if len(*read) != 3 {
		t.Fatalf("read %v, want a full rebuild", *read)
	}
	onFileScanned = nil
	assertViewsEqual(t, got, referenceBuild(t, dir))
	for _, gone := range []string{v3, filepath.Join(root, ".proj-snap-crash.tmp"), filepath.Join(root, ".seen-cold-crash.tmp"), filepath.Join(root, checkpointPrefix+"000099-0.bin")} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Errorf("%s survived: %v", filepath.Base(gone), err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".proj-snap-busy.tmp")); err != nil {
		t.Errorf("a temporary file another writer may still hold was removed: %v", err)
	}
}

// Two engines share a cache directory: whatever they publish and prune under
// each other, each build equals a full rebuild.
func TestConcurrentWritersShareACache(t *testing.T) {
	pinClock(t)
	dir, cacheDir := t.TempDir(), t.TempDir()
	writeSyntheticSpool(t, dir, 9, 200)
	for round := range 4 {
		day := fmt.Sprintf("2026-09-%02d", 10+round)
		appendLine(t, dir, day, `{"schema_version":1,"id":"round-`+day+`","time":"`+day+`T01:00:00Z","source":"generic","category":"meta","summary":"r"}`+"\n")
		var wg sync.WaitGroup
		built := make([]*Projection, 3)
		errs := make([]error, 5)
		for i := range built {
			wg.Go(func() { built[i], errs[i] = BuildWithCache(dir, cacheDir) })
		}
		for i := 3; i < 5; i++ {
			wg.Go(func() { _, errs[i] = Advance(context.Background(), dir, cacheDir) })
		}
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
		want := referenceBuild(t, dir)
		for _, got := range built {
			assertViewsEqual(t, got, want)
			assertStateEqual(t, got, want)
			_ = got.Close()
		}
	}
}

func eventsInto(t *testing.T, got, want *Projection) func(event.Event) bool {
	t.Helper()
	return func(ev event.Event) bool {
		_, a := got.ApplyResult(ev)
		_, b := want.ApplyResult(ev)
		if a != b {
			t.Fatalf("Apply(%q) new=%v, want %v", ev.ID, a, b)
		}
		return true
	}
}

// spoolGen writes synthetic records (not captures) that collide on everything
// an order-dependent fold cares about: ids, sessions, sources and timestamps.
type spoolGen struct {
	r   *rand.Rand
	ids []string
}

func (g *spoolGen) pick(values ...string) string { return values[g.r.IntN(len(values))] }

func (g *spoolGen) id() string {
	switch n := g.r.IntN(20); {
	case n == 0:
		return ""
	case n < 4 && len(g.ids) > 0: // a replay, possibly into another day
		return g.ids[g.r.IntN(len(g.ids))]
	}
	var id string
	switch g.r.IntN(8) {
	case 0:
		id = fmt.Sprintf("other-%d", g.r.IntN(1<<30))
	case 1:
		id = fmt.Sprintf("%032X", g.r.IntN(1<<30))
	case 2:
		id = fmt.Sprintf("unknown-%08x", g.r.IntN(64))
	default:
		id = fmt.Sprintf("%016x%016x", g.r.Uint64(), g.r.Uint64())
	}
	g.ids = append(g.ids, id)
	return id
}

func (g *spoolGen) line(day string) string {
	switch g.r.IntN(40) {
	case 0:
		return "{corrupt\n"
	case 1:
		return `{"schema_version":1,"id":"no-source","time":"` + day + `T10:00:00Z","category":"meta"}` + "\n"
	case 2:
		return "\n"
	}
	// Few distinct instants, so ties and gaps beyond the idle timeout are common.
	at := fmt.Sprintf("%sT%02d:%02d:%02dZ", day, g.r.IntN(4), g.r.IntN(5), 30*g.r.IntN(2))
	ev := map[string]any{"schema_version": 1, "time": at, "source": g.pick("claude-code", "codex", "opencode", "generic")}
	if id := g.id(); id != "" {
		ev["id"] = id
	}
	if g.r.IntN(3) == 0 {
		ev["capture_time"] = fmt.Sprintf("%sT05:%02d:00Z", day, g.r.IntN(3))
	}
	if g.r.IntN(4) == 0 {
		ev["source_time"] = g.pick(day+"T00:00:00Z", day+"T01:00:30Z", day+"T02:00:00+02:00", "0001-01-01T00:00:00Z")
	}
	set := func(key string, values ...string) {
		if v := g.pick(values...); v != "" {
			ev[key] = v
		}
	}
	set("session_id", "", "s1", "s2", "s3", "s4", "s5")
	set("trace_id", "", "", "t1", "t2")
	set("agent", "", "main", "sub")
	set("repo", "", "alpha", "beta")
	set("cwd", "", "/w/alpha", "/w/beta")
	set("request_id", "", "", "r1")
	set("call_id", "", "", "c1")
	switch g.r.IntN(5) {
	case 0:
		set("repo_id", "repo-a", "repo-b")
		set("worktree_id", "wt-1", "wt-2", "")
	case 1:
		set("jj_repo_id", "jj-a", "repo-a")
		set("jj_workspace_id", "ws-1", "")
	}
	category := g.pick("tool", "file", "shell", "prompt", "message", "session", "error", "permission", "meta")
	ev["category"] = category
	payload := map[string]any{}
	switch category {
	case "tool":
		ev["name"] = g.pick("PreToolUse:Read", "PostToolUse:Read", "PostToolUseFailure", "exec")
	case "file":
		ev["name"] = g.pick("PostToolUse:Edit", "file.edited")
		if g.r.IntN(3) == 0 {
			payload["changes"] = map[string]any{g.pick("a.go", "b.go"): map[string]any{}, "c.go": map[string]any{}}
		} else {
			payload["file_path"] = g.pick("/w/alpha/a.go", "/w/beta/b.go", "rel/c.go")
		}
	case "shell":
		ev["name"] = g.pick("PostToolUse:Bash", "PreToolUse:Bash")
		ev["summary"] = g.pick("ran · git commit", "ran · git push", "ls")
		if g.r.IntN(2) == 0 {
			ev["raw"] = `{"tool_name":"Bash","tool_input":{"command":"git commit -m x && gh pr merge 1"}}`
		}
		if g.r.IntN(6) == 0 {
			payload["interrupted"] = true
		}
	case "prompt":
		ev["name"] = "UserPromptSubmit"
		payload["prompt"] = g.pick("fix the build", "add a test", "rename it")
	case "session":
		ev["name"] = g.pick("Stop", "SessionEnd", "SubagentStop", "task_complete", "session.idle", "SessionStart")
	case "error":
		ev["name"] = g.pick("StopFailure", "session.error", "error", "exec")
		ev["summary"] = g.pick("", "exit 1 at abc123def", "boom 42")
		if g.r.IntN(2) == 0 {
			payload["file_path"] = g.pick("/w/alpha/a.go", "x.go")
		}
	case "permission":
		ev["name"] = g.pick("PermissionRequest", "permission.updated", "permission.replied", "Notification", "PermissionDenied")
		ev["summary"] = g.pick("approve?", "waiting")
		if g.r.IntN(2) == 0 {
			payload["notification_type"] = "permission_prompt"
		}
	case "meta":
		ev["name"] = g.pick("parse-error", "source_capture_error", "adapter.unknown_event", "tick")
		if ev["name"] == "parse-error" || g.r.IntN(4) == 0 {
			ev["source"] = "firehose"
		}
		set("severity", "", "warn")
		ev["summary"] = g.pick("bad record", "adapter warning")
	}
	if g.r.IntN(10) == 0 {
		ev["severity"] = "error"
	}
	if g.r.IntN(8) == 0 {
		payload["session_title"] = g.pick("Refactor", "Release")
	}
	if len(payload) > 0 {
		ev["payload"] = payload
	}
	line, err := json.Marshal(ev)
	if err != nil {
		panic(err)
	}
	return string(line) + "\n"
}

func (g *spoolGen) lines(day string, n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(g.line(day))
	}
	return b.String()
}

// mutate applies one of the things that happen to a spool, and names it.
func (g *spoolGen) mutate(t *testing.T, dir string, pin time.Time, next *int) string {
	t.Helper()
	files, err := spool.SpoolDayFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	i := g.r.IntN(len(files))
	if g.r.IntN(2) == 0 { // bias to the recent past, where late records land
		i = max(0, len(files)-2-g.r.IntN(3))
	}
	path := files[i]
	day := strings.TrimSuffix(filepath.Base(path), ".ndjson")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	write := func(data []byte) {
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	switch g.r.IntN(12) {
	case 0, 1:
		appendLine(t, dir, day, g.lines(day, 1+g.r.IntN(3)))
		return "late record in " + day
	case 2:
		appendLine(t, dir, day, g.lines(day, 2))
		if err := os.Chtimes(path, pin, pin); err != nil {
			t.Fatal(err)
		}
		return "late record still being written in " + day
	case 3, 4:
		added := dayName(*next)
		*next++
		writeDayFile(t, dir, added, []byte(g.lines(added, 10+g.r.IntN(20))))
		return "new day " + added
	case 5:
		if len(data) > 0 {
			write(data[:g.r.IntN(len(data))])
		}
		return "shrunk or torn " + day
	case 6:
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if at := strings.Index(string(data), `"s1"`); at >= 0 {
			copy(data[at:], `"s2"`)
		}
		write(data)
		if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
			t.Fatal(err)
		}
		return "same-size edit in " + day
	case 7:
		tmp := path + ".swap"
		if err := os.WriteFile(tmp, []byte(g.lines(day, 5+g.r.IntN(20))), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, path); err != nil {
			t.Fatal(err)
		}
		return "replaced " + day
	case 8:
		if len(files) > 4 {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		return "removed " + day
	case 9:
		old := fmt.Sprintf("2026-09-%02d", 1+g.r.IntN(30))
		appendLine(t, dir, old, g.lines(old, 3))
		return "backfilled " + old
	case 10:
		torn := g.line(day)
		appendLine(t, dir, day, torn[:len(torn)/2])
		return "torn tail in " + day
	default:
		appendLine(t, dir, day, g.line(day))
		return "one record in " + day
	}
}

// damageCache breaks one private cache file the way a crash or a bad disk
// would, or leaves debris behind.
func (g *spoolGen) damageCache(t *testing.T, cacheDir string) string {
	t.Helper()
	root := filepath.Join(cacheDir, snapshotSubdir)
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) == 0 {
		return "nothing to damage"
	}
	name := entries[g.r.IntN(len(entries))].Name()
	path := filepath.Join(root, name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	switch g.r.IntN(3) {
	case 0:
		err = os.WriteFile(path, data[:len(data)/2], 0o600)
	case 1:
		err = os.Remove(path)
	default:
		err = os.WriteFile(filepath.Join(root, ".proj-snap-crash.tmp"), data[:len(data)/3], 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
	return "damaged " + name
}

// assertStateEqual compares every field a checkpoint has to carry, including
// those no view shows yet: open tool calls, idle clocks, title and identity
// evidence, the activity replay set and the intern tables.
func assertStateEqual(t *testing.T, got, want *Projection) {
	t.Helper()
	if activityText(got) != activityText(want) {
		t.Errorf("activity differs")
	}
	g, w := reflect.ValueOf(got).Elem(), reflect.ValueOf(want).Elem()
	for i := range g.NumField() {
		name := g.Type().Field(i).Name
		switch name {
		case "mu", "gen": // not derived from the spool
			continue
		case "strToID", "idToStr": // ids are private handles; loading may number them differently
			continue
		case "activity", "activityPaths", "activityByRepo": // compare through the ids
			continue
		case "seen": // hot and cold placement may differ; the id to day map may not
			if !maps.Equal(got.seenMapForTest(), want.seenMapForTest()) {
				t.Errorf("seen ids or their canonical days differ")
			}
			continue
		}
		if a, b := dump(field(g, i)), dump(field(w, i)); a != b {
			t.Errorf("%s differs:\n got=%.400s\nwant=%.400s", name, a, b)
		}
	}
}

// activityText is the replay-fold state with interned ids resolved.
func activityText(ix *Projection) string {
	var b strings.Builder
	for _, a := range ix.activity {
		fmt.Fprintf(&b, "%d.%d %q %q %q %q %q %q %v", a.TimeSec, a.TimeNsec, ix.str(a.RepoID), ix.str(a.JJRepoID),
			ix.str(a.WorktreeID), ix.str(a.JJWorkspaceID), ix.str(a.RootAlias), ix.str(a.ErrorSig), a.IsFile)
		for _, p := range ix.activityPaths[a.PathStart : int(a.PathStart)+int(a.PathLen)] {
			fmt.Fprintf(&b, " %q", ix.str(p))
		}
		b.WriteByte('\n')
	}
	repos := make([]string, 0, len(ix.activityByRepo))
	for id, rows := range ix.activityByRepo {
		repos = append(repos, fmt.Sprintf("%q %v", ix.str(id), rows))
	}
	slices.Sort(repos)
	b.WriteString(strings.Join(repos, "\n"))
	return b.String()
}

// field returns struct field i, readable even though it is unexported.
func field(v reflect.Value, i int) reflect.Value {
	return reflect.NewAt(v.Type().Field(i).Type, unsafe.Pointer(v.Field(i).UnsafeAddr())).Elem()
}

// dump renders unexported state canonically: maps by sorted key, nil and empty
// alike (gob does not keep the difference), heaps as sets.
func dump(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Pointer:
		if v.IsNil() {
			return "nil"
		}
		return dump(v.Elem())
	case reflect.Struct:
		if at, ok := v.Interface().(time.Time); ok {
			return at.Format(time.RFC3339Nano)
		}
		if !v.CanAddr() {
			c := reflect.New(v.Type()).Elem()
			c.Set(v)
			v = c
		}
		var b strings.Builder
		b.WriteByte('{')
		for i := range v.NumField() {
			b.WriteString(v.Type().Field(i).Name + ":" + dump(field(v, i)) + " ")
		}
		return b.String() + "}"
	case reflect.Map:
		entries := make([]string, 0, v.Len())
		for it := v.MapRange(); it.Next(); {
			entries = append(entries, dump(it.Key())+"="+dump(it.Value()))
		}
		slices.Sort(entries)
		return "map[" + strings.Join(entries, ",") + "]"
	case reflect.Slice, reflect.Array:
		items := make([]string, v.Len())
		for i := range items {
			items[i] = dump(v.Index(i))
		}
		if v.Type() == reflect.TypeFor[pathMaxHeap]() {
			slices.Sort(items)
		}
		return "[" + strings.Join(items, ",") + "]"
	case reflect.String:
		return strconv.Quote(v.String())
	case reflect.Bool:
		return strconv.FormatBool(v.Bool())
	case reflect.Int, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10)
	case reflect.Uint8, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(v.Uint(), 10)
	default:
		panic("dump: " + v.Kind().String())
	}
}

// assertSameProjection compares every view now, then folds the same further
// records into both so that state only later events reveal (open tools, title
// and identity evidence, idle clocks) must match too.
func assertSameProjection(t *testing.T, got, want *Projection, probe []string, history string) {
	t.Helper()
	compare := func(stage string) {
		t.Helper()
		ok := t.Run(stage, func(t *testing.T) {
			assertViewsEqual(t, got, want)
			assertStateEqual(t, got, want)
			gs, ws := got.seenMapForTest(), want.seenMapForTest()
			if len(gs) != len(ws) {
				t.Fatalf("seen ids: got %d want %d", len(gs), len(ws))
			}
		})
		if !ok {
			t.Fatalf("differs after:\n%s", history)
		}
	}
	compare("built")
	dir := t.TempDir()
	writeDayFile(t, dir, "2026-11-30", []byte(strings.Join(probe, "")))
	if _, err := spool.ScanFileForProjectionSlim(filepath.Join(dir, "2026-11-30.ndjson"), nil, func() {}, eventsInto(t, got, want)); err != nil {
		t.Fatal(err)
	}
	compare("resumed")
	later := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	a, b := len(got.AdvanceIdle(later)), len(want.AdvanceIdle(later))
	if a != b {
		t.Fatalf("idle transitions: got %d want %d after:\n%s", a, b, history)
	}
	compare("idled")
}

func TestRandomizedCheckpointEquivalence(t *testing.T) {
	for seed := range uint64(10) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			pin := pinClock(t)
			g := &spoolGen{r: rand.New(rand.NewPCG(seed, 20261222))}
			dir, cacheDir := t.TempDir(), t.TempDir()
			next := 8 + g.r.IntN(6)
			for i := range next {
				writeDayFile(t, dir, dayName(i), []byte(g.lines(dayName(i), 10+g.r.IntN(40))))
			}
			var history []string
			resumed := 0
			for step := range 16 {
				if step > 0 {
					for range 1 + g.r.IntN(2) {
						history = append(history, g.mutate(t, dir, pin, &next))
					}
				}
				if g.r.IntN(5) == 0 {
					history = append(history, g.damageCache(t, cacheDir))
				}
				if g.r.IntN(3) == 0 {
					advanced, err := Advance(context.Background(), dir, cacheDir)
					if err != nil {
						t.Fatal(err)
					}
					history = append(history, fmt.Sprintf("advance=%v", advanced))
				}
				scanned := scans(t)
				got, err := BuildWithCache(dir, cacheDir)
				if err != nil {
					t.Fatal(err)
				}
				read := len(*scanned)
				onFileScanned = nil
				files, err := spool.SpoolDayFiles(dir)
				if err != nil {
					t.Fatal(err)
				}
				if read < len(files) {
					resumed++
				}
				want := referenceBuild(t, dir)
				assertSameProjection(t, got, want, strings.SplitAfter(g.lines("2026-11-30", 60), "\n"), strings.Join(history, "\n"))
				_ = got.Close()
				history = append(history, "restart")
			}
			// An always-cold build would pass every comparison above.
			t.Logf("%d of 16 restarts resumed a checkpoint", resumed)
			if resumed < 5 {
				t.Fatalf("only %d of 16 restarts resumed a checkpoint", resumed)
			}
		})
	}
}
