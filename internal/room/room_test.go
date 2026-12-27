package room

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
	"agentfirehose/internal/workspacegraph"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s %v", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commit(t *testing.T, root, name, body string) {
	t.Helper()
	write(t, root, name, body)
	git(t, root, "add", "-A")
	git(t, root, "commit", "-m", "secret-commit-message")
}

func clone(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	origin, dir := filepath.Join(base, "origin"), filepath.Join(base, "My Project")
	git(t, base, "init", "-b", "main", origin)
	commit(t, origin, "shared.go", "one\n")
	git(t, base, "clone", origin, dir)
	return dir
}

func worktree(t *testing.T, repo, branch, from string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(repo), "wt-"+branch)
	git(t, repo, "worktree", "add", "-b", branch, path, from)
	return path
}

func unmerged(t *testing.T, root string) workspacegraph.UnmergedRepo {
	t.Helper()
	repo, err := workspacegraph.Unmerged(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// found renders overlaps as "path level branch+branch".
func found(repo workspacegraph.UnmergedRepo) []string {
	out := []string{}
	for _, o := range overlaps(repo) {
		var by []string
		for _, p := range o.By {
			by = append(by, repo.Worktrees[p.Worktree].Branch)
		}
		sort.Strings(by)
		out = append(out, fmt.Sprintf("%s %d %s", o.Path, o.Uncommitted, strings.Join(by, "+")))
	}
	return out
}

func TestOverlapsRankOpenWorkFirst(t *testing.T) {
	t.Parallel()
	repo := clone(t)
	a, b := worktree(t, repo, "a", "origin/main"), worktree(t, repo, "b", "origin/main")
	for _, w := range []string{a, b} {
		commit(t, w, "both-committed.go", w)
	}
	commit(t, a, "half.go", "a")
	write(t, b, "half.go", "b")
	write(t, a, "open.go", "a")
	write(t, b, "open.go", "b")
	write(t, a, "only-a.go", "a")
	got := found(unmerged(t, repo))
	if want := []string{"open.go 2 a+b", "half.go 1 a+b", "both-committed.go 0 a+b"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Work one side already has is not two people changing a file.
func TestOverlapsIgnoreSharedCommits(t *testing.T) {
	t.Parallel()
	repo := clone(t)
	lower := worktree(t, repo, "lower", "origin/main")
	commit(t, lower, "shared.go", "lower\n")
	commit(t, lower, "feature.go", "lower\n")
	left, right := worktree(t, repo, "left", "lower"), worktree(t, repo, "right", "lower")
	commit(t, left, "shared.go", "left\n")
	commit(t, right, "other.go", "right\n")
	if got := found(unmerged(t, repo)); len(got) != 0 {
		t.Errorf("stacked branches overlap: %q", got)
	}

	commit(t, right, "shared.go", "right\n")
	if got, want := found(unmerged(t, repo)), []string{"shared.go 0 left+right"}; !slices.Equal(got, want) {
		t.Errorf("separate changes: got %q, want %q", got, want)
	}

	commit(t, lower, "shared.go", "lower moved on\n")
	write(t, left, "feature.go", "editing on top\n")
	got := found(unmerged(t, repo))
	if want := []string{"shared.go 0 left+lower+right"}; !slices.Equal(got, want) {
		t.Errorf("lower moved on: got %q, want %q", got, want)
	}
}

func TestOverlapsShownWhenHistoryIsUnreadable(t *testing.T) {
	t.Parallel()
	file := []workspacegraph.UnmergedFile{{Path: "x.go", Committed: true}}
	repo := workspacegraph.UnmergedRepo{Worktrees: []workspacegraph.UnmergedWorktree{
		{Branch: "a", Files: file, Commits: []string{"1"}},
		{Branch: "b", Files: file, Commits: []string{"2"}},
		{Branch: "same-as-b", Files: file, Commits: []string{"2"}},
	}}
	if got, want := found(repo), []string{"x.go 0 a+b+same-as-b"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	repo.Worktrees = repo.Worktrees[1:]
	repo.Diverged = map[[2]int][2]map[string]bool{{0, 1}: {}}
	if got := found(repo); len(got) != 0 {
		t.Errorf("identical history overlaps: %q", got)
	}
}

// What counts is how the two sides differ now, not which commits touched it.
func TestOverlapsFollowTheResultNotTheCommits(t *testing.T) {
	t.Parallel()
	repo := clone(t)
	lower := worktree(t, repo, "lower", "origin/main")
	commit(t, lower, "shared.go", "lower\n")
	left, right := worktree(t, repo, "left", "lower"), worktree(t, repo, "right", "lower")
	commit(t, left, "shared.go", "left\n")
	commit(t, right, "shared.go", "right\n")
	git(t, right, "revert", "--no-edit", "HEAD")
	if got := found(unmerged(t, repo)); len(got) != 0 {
		t.Errorf("a reverted change overlaps: %q", got)
	}
	git(t, left, "rm", "shared.go")
	git(t, left, "commit", "--amend", "-m", "delete it")
	commit(t, right, "shared.go", "right again\n")
	if got, want := found(unmerged(t, repo)), []string{"shared.go 0 left+right"}; !slices.Equal(got, want) {
		t.Errorf("deleted and edited: got %q, want %q", got, want)
	}
}

// An ignore file in the main checkout applies wherever its git dir lives.
func TestIgnoreFileFoundWithSeparateGitDir(t *testing.T) {
	t.Parallel()
	base := filepath.Dir(clone(t))
	main := filepath.Join(base, "main")
	git(t, base, "clone", "--separate-git-dir", filepath.Join(base, "store"), filepath.Join(base, "origin"), main)
	write(t, main, IgnoreFile, "hidden.go\n"+IgnoreFile+"\n")
	write(t, main, "hidden.go", "x")
	repo, hidden, err := hide(unmerged(t, main))
	if err != nil {
		t.Fatal(err)
	}
	if len(repo.Worktrees) != 1 || len(repo.Worktrees[0].Files) != 0 || hidden[main] != 2 {
		t.Errorf("hidden %v, left %+v", hidden, repo.Worktrees)
	}
}

func TestIgnoreRules(t *testing.T) {
	t.Parallel()
	rules, err := parseIgnore("\ufeff# comment\r\n\nsecrets/\n*.pem\n/top.txt\ndocs/**/draft*.md\nclients/acme\nlogs/**\n")
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"secrets/a": true, "deep/secrets/a/b": true, "secrets": false, "SECRETS/a": true,
		"key.pem": true, "a/b/key.PEM": true, "key.pem.txt": false, "dir.pem/x": true,
		"top.txt": true, "a/top.txt": false,
		"docs/draft1.md": true, "docs/a/b/draft.md": true, "docs/a/final.md": false, "x/docs/draft.md": false,
		"clients/acme": true, "clients/acme/x.go": true, "clients/acme2/x.go": false,
		"logs/a/b": true, "logs": false, "ordinary.go": false,
		"secrets/line\nbreak": true,
	} {
		if got := rules.match(path); got != want {
			t.Errorf("match(%q) = %v, want %v", path, got, want)
		}
	}
	for _, bad := range []string{"!keep.go", "a?.go", "[ab].go", `a\ b`, "/", "ok\n!x", " lead.go", "trail.go ", "tab.go\t"} {
		if _, err := parseIgnore(bad); err == nil {
			t.Errorf("%q accepted: an unsupported rule must not be skipped", bad)
		}
	}
}

func TestIgnoreFileFailsClosed(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(string) error{
		"directory":   func(p string) error { return os.Mkdir(p, 0o755) },
		"broken link": func(p string) error { return os.Symlink("nowhere", p) },
		"too large":   func(p string) error { return os.WriteFile(p, bytes.Repeat([]byte("a\n"), maxIgnoreBytes), 0o644) },
		"bad rule":    func(p string) error { return os.WriteFile(p, []byte("!x"), 0o644) },
	} {
		dir := t.TempDir()
		if err := setup(filepath.Join(dir, IgnoreFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := loadIgnore(dir); err == nil {
			t.Errorf("%s: read as no rules", name)
		}
	}
	if rules, err := loadIgnore(t.TempDir()); err != nil || rules != nil {
		t.Errorf("no file: %v %v", rules, err)
	}
}

// keys lists every JSON key path a value can encode.
func keys(typ reflect.Type, prefix string) []string {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || typ == reflect.TypeOf(time.Time{}) {
		return []string{prefix}
	}
	var out []string
	for i := range typ.NumField() {
		tag, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if tag == "" {
			tag = "UNTAGGED " + typ.Field(i).Name
		}
		out = append(out, keys(typ.Field(i).Type, strings.TrimPrefix(prefix+"."+tag, "."))...)
	}
	return out
}

// Changing this list changes what leaves the machine. Update the table in
// docs/plans/2026-12-24-room-shared-board.md with it.
func TestSnapshotSharesOnlyTheseFields(t *testing.T) {
	t.Parallel()
	want := []string{
		"schema_version", "project", "root_commit", "last_fetch_at",
		"worktrees.branch", "worktrees.head", "worktrees.base",
		"worktrees.files.path", "worktrees.files.status", "worktrees.files.uncommitted",
		"worktrees.files_total", "worktrees.committed_known", "worktrees.partial",
		"worktrees.agents_known", "worktrees.agents.source", "worktrees.agents.last_activity",
		"partial",
	}
	if got := keys(reflect.TypeOf(Snapshot{}), ""); !slices.Equal(got, want) {
		t.Errorf("shared fields\n got %q\nwant %q", got, want)
	}
}

func TestSnapshotLimits(t *testing.T) {
	t.Parallel()
	var files []workspacegraph.UnmergedFile
	for i := range maxFiles + 5 {
		files = append(files, workspacegraph.UnmergedFile{Path: fmt.Sprintf("c%04d.go", i), Committed: true})
	}
	files = append(files, workspacegraph.UnmergedFile{Path: "z-open.go", Uncommitted: true})
	hostile := []workspacegraph.UnmergedFile{
		{Path: "ok.go"}, {Path: "new\nline.go"}, {Path: "esc\x1b[31m.go"}, {Path: "bad\xff.go"},
		{Path: "right\u202eleft.go"}, {Path: strings.Repeat("a", maxPathBytes+1)},
	}
	repo := workspacegraph.UnmergedRepo{Worktrees: []workspacegraph.UnmergedWorktree{
		{Root: "/big", Branch: "big", Files: files},
		{Root: "/hostile", Branch: "evil\x1b]0;x\a", Files: hostile},
		{Root: "/clean", Branch: "clean", Head: "1", CommittedKnown: true},
		{Root: "/unknown", Branch: "unknown", Head: "2"},
		{Root: "/hidden", Branch: "hidden"},
		{Root: "/broken", Branch: "broken", Err: errors.New("unreadable")},
	}}
	s, err := newSnapshot(repo, "p", map[string]int{"/hidden": 2}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Worktrees) != 4 || !s.Partial {
		t.Fatalf("want big, hostile, unknown and hidden, marked partial: %+v", s)
	}
	big, evil, unknown, hidden := s.Worktrees[0], s.Worktrees[1], s.Worktrees[2], s.Worktrees[3]
	if unknown.Branch != "unknown" || unknown.CommittedKnown {
		t.Errorf("unknown commits read as clean: %+v", unknown)
	}
	if len(big.Files) != maxFiles || !big.Partial || big.FilesTotal != maxFiles+6 || big.Files[0].Path != "z-open.go" {
		t.Errorf("big: %d files, partial %v, total %d, first %q", len(big.Files), big.Partial, big.FilesTotal, big.Files[0].Path)
	}
	if len(evil.Files) != 1 || evil.Branch != "" || !evil.Partial || evil.FilesTotal != 6 {
		t.Errorf("hostile: %+v", evil)
	}
	if !hidden.Partial || len(hidden.Files) != 0 || hidden.FilesTotal != 0 || hidden.AgentsKnown {
		t.Errorf("hidden: %+v", hidden)
	}
	for _, name := range []string{"", ".", "..", "x.", "Upper", "a/b", "a b", strings.Repeat("a", 65)} {
		if _, err := newSnapshot(repo, name, nil, nil); err == nil {
			t.Errorf("project %q accepted", name)
		}
	}
	for _, dir := range []string{"My Project", "x.git", "...", "a.", "日本", "", strings.Repeat("b", 99)} {
		if p := defaultProject(dir); !projectName.MatchString(p) {
			t.Errorf("defaultProject(%q) = %q", dir, p)
		}
	}
}

func TestAgentsKeepOnlyRecentSources(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	session := func(source string, ago time.Duration) client.WorktreeSession {
		return client.WorktreeSession{Source: source, SessionID: "secret-session", LastTime: now.Add(-ago)}
	}
	got := agentsByRoot([]client.Worktree{
		{Label: "/w", Sessions: []client.WorktreeSession{session("codex", 3*time.Hour), session("claude-code", time.Hour), session("claude-code", time.Minute), session("opencode", 25*time.Hour), session("/Users/secret/path", 0), session("Not A Name", 0)}},
		{Label: "/w", Sessions: []client.WorktreeSession{session("codex", 2*time.Hour)}},
		{Label: "", Sessions: []client.WorktreeSession{session("codex", 0)}},
	}, now)
	want := activity{"/w": {{"claude-code", now.Add(-time.Minute)}, {"codex", now.Add(-2 * time.Hour)}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func run(t *testing.T, cfg config.Config, args ...string) (string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	err := Command(Env{Config: cfg, Home: t.TempDir(), Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errs}, args)
	return out.String(), err
}

// The preview is the promise about what would be sent, so check it end to end:
// nothing private from the machine, the daemon or Git history appears.
func TestPreviewLeaksNothingPrivate(t *testing.T) {
	t.Parallel()
	repo := clone(t)
	a, b := worktree(t, repo, "a", "origin/main"), worktree(t, repo, "b", "origin/main")
	commit(t, a, "vault/secret-hidden.txt", "x")
	write(t, a, "shared.go", "secret-content\n")
	write(t, b, "shared.go", "secret-content too\n")
	write(t, repo, IgnoreFile, "vault/\n"+IgnoreFile+"\n")

	var hits []string
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
		json.NewEncoder(w).Encode([]map[string]any{{
			"label": a, "repo_id": "secret-repo-id", "paths": []string{"/abs/secret-path"},
			"title": "secret-title", "last_summary": "secret-prompt",
			"sessions": []map[string]any{{"source": "claude-code", "session_id": "secret-session", "last_time": time.Now()}},
		}})
	}))
	defer daemon.Close()
	cfg := config.Config{DaemonAddr: strings.TrimPrefix(daemon.URL, "http://")}

	out, err := run(t, cfg, "preview", "--json", a)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "secret") || strings.Contains(out, filepath.Dir(repo)) || strings.Contains(out, "wt-") {
		t.Errorf("private data in:\n%s", out)
	}
	var s Snapshot
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatal(err)
	}
	if s.Project != "my-project" || s.RootCommit == "" || s.Partial {
		t.Errorf("snapshot %+v", s)
	}
	byBranch := map[string]Worktree{}
	for _, w := range s.Worktrees {
		byBranch[w.Branch] = w
	}
	if w := byBranch["a"]; len(w.Agents) != 1 || w.Agents[0].Source != "claude-code" || !w.Partial || len(w.Files) != 1 || w.Files[0] != (File{"shared.go", "M", true}) {
		t.Errorf("a = %+v", w)
	}
	if w := byBranch["b"]; !w.AgentsKnown || len(w.Agents) != 0 || w.Partial {
		t.Errorf("b = %+v", w)
	}
	if !slices.Equal(hits, []string{"GET /worktrees"}) {
		t.Errorf("daemon requests %q", hits)
	}

	text, err := run(t, cfg, "preview", b)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"a in wt-a  +  b in wt-b", "shared.go (uncommitted)", "2 file names (2 uncommitted)", "kept back by " + IgnoreFile, "Nothing was sent"} {
		if !strings.Contains(text, want) {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "secret-hidden") {
		t.Errorf("ignored file listed:\n%s", text)
	}
	if len(hits) != 1 {
		t.Errorf("the report asked the daemon: %q", hits)
	}
}

func TestPreviewAsksOnlyALoopbackDaemon(t *testing.T) {
	t.Parallel()
	// Were one of these dialled, it would hang until the limit rather than
	// fail at once: 203.0.113.0/24 is reserved and answers nothing.
	start := time.Now()
	defer func() {
		if took := time.Since(start); took > activityTimeout/2 {
			t.Errorf("took %s: something was dialled", took)
		}
	}()
	for _, addr := range []string{"", "nonsense", "203.0.113.9:4517", "example.invalid:4517"} {
		if got := recentAgents(t.Context(), config.Config{DaemonAddr: addr}, time.Now()); got != nil {
			t.Errorf("%q: %v", addr, got)
		}
	}
}

func TestReportStatesItsLimits(t *testing.T) {
	t.Parallel()
	now := time.Now()
	repo := workspacegraph.UnmergedRepo{Worktrees: []workspacegraph.UnmergedWorktree{
		{Root: "/w/\x1b[2Jevil", Err: errors.New("unreadable")},
		{Root: "/w/huge", Partial: true},
	}}
	text := report(repo, Snapshot{Project: "p"}, nil, now, false)
	for _, want := range []string{"committed work is unknown", "Could not read /w/", "could not be listed", "as far as this can see"} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "\x1b") {
		t.Error("terminal escape printed")
	}
}

func TestReportGroupsAndBounds(t *testing.T) {
	t.Parallel()
	var files []workspacegraph.UnmergedFile
	for i := range shownFiles + 3 {
		files = append(files, workspacegraph.UnmergedFile{Path: fmt.Sprintf("f%d.go", i), Uncommitted: true})
	}
	repo := workspacegraph.UnmergedRepo{DefaultRef: "origin/main", Worktrees: []workspacegraph.UnmergedWorktree{
		{Root: "/a", Branch: "a", Files: files}, {Root: "/b", Files: files},
	}}
	short := report(repo, Snapshot{}, nil, time.Now(), false)
	if strings.Count(short, "a in a  +  detached HEAD in b") != 1 || !strings.Contains(short, "... and 3 more files, listed with --all") {
		t.Errorf("short:\n%s", short)
	}
	if long := report(repo, Snapshot{}, nil, time.Now(), true); !strings.Contains(long, "f7.go") || strings.Contains(long, "--all") {
		t.Errorf("long:\n%s", long)
	}
}

func TestCommandUsage(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"share"}, {"preview", "a", "b"}, {"preview", t.TempDir()}} {
		if out, err := run(t, config.Config{}, args...); err == nil || out != "" {
			t.Errorf("%q: %q %v", args, out, err)
		}
	}
}

// Sharing stays out of the capture engine and the daemon.
func TestEngineNeverDependsOnRoom(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", "agentfirehose/cmd/firehosed", "agentfirehose/internal/daemon", "agentfirehose/internal/capture", "agentfirehose/internal/cli").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg, "agentfirehose/internal/room") || strings.Contains(pkg, "libp2p") {
			t.Errorf("the engine or daemon depends on %s", pkg)
		}
	}
}
