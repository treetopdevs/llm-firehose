package workspacegraph

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func writeFile(t *testing.T, root, name, body string) {
	t.Helper()
	path := filepath.Join(root, name)
	if e := os.MkdirAll(filepath.Dir(path), 0o755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(path, []byte(body), 0o644); e != nil {
		t.Fatal(e)
	}
}

func commitFile(t *testing.T, root, name, body string) {
	t.Helper()
	writeFile(t, root, name, body)
	git(t, root, "add", "-A")
	git(t, root, "commit", "-m", "change "+name)
}

// clonedRepo returns a clone whose origin has one commit on main.
func clonedRepo(t *testing.T) (origin, clone string) {
	t.Helper()
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	origin, clone = filepath.Join(base, "origin"), filepath.Join(base, "clone")
	git(t, base, "init", "-b", "main", origin)
	commitFile(t, origin, "README.md", "one\n")
	git(t, base, "clone", origin, clone)
	return origin, clone
}

func addWorktree(t *testing.T, repo, branch, from string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(repo), branch)
	git(t, repo, "worktree", "add", "-b", branch, path, from)
	return path
}

func readUnmerged(t *testing.T, root string) UnmergedRepo {
	t.Helper()
	repo, e := Unmerged(context.Background(), root)
	if e != nil {
		t.Fatal(e)
	}
	return repo
}

func worktreeAt(t *testing.T, repo UnmergedRepo, root string) UnmergedWorktree {
	t.Helper()
	for _, w := range repo.Worktrees {
		if w.Root == root {
			return w
		}
	}
	t.Fatalf("no worktree %s in %+v", root, repo.Worktrees)
	return UnmergedWorktree{}
}

// describe renders files as "path status c|u|cu" for compact comparison.
func describe(files []UnmergedFile) []string {
	out := []string{}
	for _, f := range files {
		state := ""
		if f.Committed {
			state += "c"
		}
		if f.Uncommitted {
			state += "u"
		}
		out = append(out, f.Path+" "+f.Status+" "+state)
	}
	return out
}

func wantFiles(t *testing.T, w UnmergedWorktree, want ...string) {
	t.Helper()
	if w.Err != nil {
		t.Fatal(w.Err)
	}
	if got := describe(w.Files); !slices.Equal(got, want) {
		t.Errorf("%s files\n got %q\nwant %q", w.Branch, got, want)
	}
}

// A local main left behind must not make merged work look unmerged.
func TestUnmergedMeasuresFromRemoteDefaultNotLocalMain(t *testing.T) {
	t.Parallel()
	origin, clone := clonedRepo(t)
	commitFile(t, origin, "merged.go", "merged elsewhere\n")
	git(t, clone, "fetch", "origin")
	feature := addWorktree(t, clone, "feature", "origin/main")
	commitFile(t, feature, "mine.go", "mine\n")
	base := git(t, clone, "rev-parse", "origin/main")
	// The branch now also falls behind the remote default branch.
	commitFile(t, origin, "later.go", "merged after the branch began\n")
	git(t, clone, "fetch", "origin")

	repo := readUnmerged(t, clone)
	if repo.DefaultRef != "origin/main" || repo.Root != clone || repo.LastFetch.IsZero() {
		t.Errorf("repo = %q %q %v", repo.DefaultRef, repo.Root, repo.LastFetch)
	}
	if want := git(t, clone, "rev-list", "--max-parents=0", "origin/main"); repo.RootCommit != want {
		t.Errorf("root commit %q, want %q", repo.RootCommit, want)
	}
	w := worktreeAt(t, repo, feature)
	wantFiles(t, w, "mine.go A c")
	if w.Branch != "feature" || !w.CommittedKnown || len(w.Commits) != 1 || w.Base != base {
		t.Errorf("worktree %+v", w)
	}
	wantFiles(t, worktreeAt(t, repo, clone))
}

func TestUnmergedListsEveryKindOfChange(t *testing.T) {
	t.Parallel()
	origin, clone := clonedRepo(t)
	for _, name := range []string{"both.go", "old.go", "gone.go", "staged.go", "edited.go"} {
		commitFile(t, origin, name, strings.Repeat(name+"\n", 20))
	}
	commitFile(t, origin, ".gitignore", "*.log\n")
	git(t, clone, "fetch", "origin")
	w := addWorktree(t, clone, "kinds", "origin/main")
	commitFile(t, w, "both.go", "committed\n")
	git(t, w, "mv", "old.go", "new.go")
	git(t, w, "commit", "-m", "rename")
	writeFile(t, w, "both.go", "and edited again\n")
	writeFile(t, w, "staged.go", "staged\n")
	git(t, w, "add", "staged.go")
	writeFile(t, w, "staged.go", "then edited\n")
	writeFile(t, w, "only-staged.go", "staged\n")
	git(t, w, "add", "only-staged.go")
	writeFile(t, w, "edited.go", "edited\n")
	writeFile(t, w, "dir/deep/untracked.go", "new\n")
	writeFile(t, w, "ignored.log", "noise\n")
	if e := os.Remove(filepath.Join(w, "gone.go")); e != nil {
		t.Fatal(e)
	}
	git(t, w, "init", "nested")
	writeFile(t, w, "nested/inner.go", "another repository\n")

	wantFiles(t, worktreeAt(t, readUnmerged(t, filepath.Join(w, "dir")), w),
		"both.go M cu", "dir/deep/untracked.go ? u", "edited.go M u", "gone.go D u",
		"new.go A c", "old.go D c", "only-staged.go A u", "staged.go M u")
}

// Merging main into a branch does not make main's changes the branch's own.
func TestUnmergedIgnoresMainMergedIntoBranch(t *testing.T) {
	t.Parallel()
	origin, clone := clonedRepo(t)
	feature := addWorktree(t, clone, "feature", "origin/main")
	commitFile(t, feature, "mine.go", "mine\n")
	commitFile(t, origin, "theirs.go", "theirs\n")
	git(t, clone, "fetch", "origin")
	git(t, feature, "merge", "--no-edit", "origin/main")

	repo := readUnmerged(t, clone)
	w := worktreeAt(t, repo, feature)
	wantFiles(t, w, "mine.go A c")
	if len(w.Commits) != 2 {
		t.Fatalf("commits %v", w.Commits)
	}
}

// Only a pair that shares unmerged commits is compared directly, and each
// side holds what it changed since their common history, whatever the commits
// in between did.
func TestUnmergedDivergedSinceCommonHistory(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	lower := addWorktree(t, clone, "lower", "origin/main")
	commitFile(t, lower, "a.go", "lower\n")
	commitFile(t, lower, "b.go", "lower\n")
	upper := addWorktree(t, clone, "upper", "lower")
	commitFile(t, upper, "a.go", "upper\n")
	git(t, upper, "revert", "--no-edit", "HEAD") // a.go is back to lower's
	commitFile(t, upper, "b.go", "upper\n")
	apart := addWorktree(t, clone, "apart", "origin/main")
	commitFile(t, apart, "a.go", "apart\n")

	repo := readUnmerged(t, clone)
	at := map[string]int{}
	for i, w := range repo.Worktrees {
		at[w.Branch] = i
	}
	want := map[[2]int][2]map[string]bool{{at["lower"], at["upper"]}: {{}, {"b.go": true}}}
	if at["lower"] > at["upper"] {
		want = map[[2]int][2]map[string]bool{{at["upper"], at["lower"]}: {{"b.go": true}, {}}}
	}
	if !reflect.DeepEqual(repo.Diverged, want) {
		t.Errorf("diverged %v, want %v", repo.Diverged, want)
	}
}

// The repository's own list of ignored names is kept, whichever way it is set.
func TestUnmergedHonoursConfiguredExcludesFile(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	excludes := filepath.Join(filepath.Dir(clone), "excludes")
	if e := os.WriteFile(excludes, []byte("private.txt\n"), 0o644); e != nil {
		t.Fatal(e)
	}
	git(t, clone, "config", "core.excludesFile", excludes)
	writeFile(t, clone, "private.txt", "x\n")
	writeFile(t, clone, "open.go", "x\n")
	wantFiles(t, worktreeAt(t, readUnmerged(t, clone), clone), "open.go ? u")
}

func TestUnmergedUnusualLayouts(t *testing.T) {
	t.Parallel()
	t.Run("bare store named .git", func(t *testing.T) {
		origin, clone := clonedRepo(t)
		base := filepath.Join(filepath.Dir(clone), "bare")
		if e := os.Mkdir(base, 0o755); e != nil {
			t.Fatal(e)
		}
		store := filepath.Join(base, ".git")
		git(t, base, "clone", "--bare", origin, store)
		wt := filepath.Join(base, "wt")
		git(t, store, "worktree", "add", "-b", "wt", wt, "main")
		writeFile(t, wt, "a.go", "a\n")
		repo := readUnmerged(t, wt)
		if len(repo.Worktrees) != 1 {
			t.Errorf("a bare store is not a checkout: %+v", repo.Worktrees)
		}
		wantFiles(t, worktreeAt(t, repo, wt), "a.go ? u")
	})
	t.Run("separate git dir", func(t *testing.T) {
		origin, clone := clonedRepo(t)
		base := filepath.Dir(clone)
		main := filepath.Join(base, "main")
		git(t, base, "clone", "--separate-git-dir", filepath.Join(base, "store"), origin, main)
		wt := addWorktree(t, main, "linked", "origin/main")
		writeFile(t, main, "a.go", "a\n")
		repo := readUnmerged(t, main)
		if repo.Root != main {
			t.Errorf("root %q, want %q", repo.Root, main)
		}
		wantFiles(t, worktreeAt(t, repo, main), "a.go ? u")
		// From the linked worktree nothing names the main checkout. It must
		// be reported as unread rather than left out.
		repo = readUnmerged(t, wt)
		if len(repo.Worktrees) != 2 || !repo.Worktrees[0].Primary || repo.Worktrees[0].Err == nil {
			t.Errorf("main checkout silently left out: %+v", repo.Worktrees)
		}
	})
	t.Run("worktree replaced by another repository", func(t *testing.T) {
		_, clone := clonedRepo(t)
		wt := addWorktree(t, clone, "replaced", "origin/main")
		if e := os.RemoveAll(wt); e != nil {
			t.Fatal(e)
		}
		git(t, clone, "init", wt)
		writeFile(t, wt, "unrelated.go", "x\n")
		if w := worktreeAt(t, readUnmerged(t, clone), wt); w.Err == nil || len(w.Files) != 0 {
			t.Errorf("another repository's files read as ours: %+v", w)
		}
	})
}

func TestUnmergedWithoutUsableRemoteReportsOnlyUncommitted(t *testing.T) {
	t.Parallel()
	t.Run("no remote", func(t *testing.T) {
		root, e := filepath.EvalSymlinks(fixture(t))
		if e != nil {
			t.Fatal(e)
		}
		commitFile(t, root, "committed.go", "x\n")
		writeFile(t, root, "open.go", "x\n")
		repo := readUnmerged(t, root)
		w := worktreeAt(t, repo, root)
		wantFiles(t, w, "open.go ? u")
		if repo.DefaultRef != "" || repo.RootCommit != "" || w.CommittedKnown {
			t.Errorf("claims to know: %+v", repo)
		}
	})
	t.Run("unrelated history", func(t *testing.T) {
		_, clone := clonedRepo(t)
		git(t, clone, "checkout", "--orphan", "island")
		git(t, clone, "commit", "-m", "island")
		if w := worktreeAt(t, readUnmerged(t, clone), clone); w.CommittedKnown || len(w.Files) != 0 {
			t.Errorf("%+v", w)
		}
	})
	t.Run("shallow", func(t *testing.T) {
		origin, clone := clonedRepo(t)
		commitFile(t, origin, "later.go", "x\n")
		thin := filepath.Join(filepath.Dir(clone), "thin")
		git(t, filepath.Dir(clone), "clone", "--depth", "1", "file://"+origin, thin)
		if repo := readUnmerged(t, thin); repo.RootCommit != "" || repo.DefaultRef != "origin/main" {
			t.Errorf("a shallow clone cannot know the first commit: %+v", repo)
		}
		// A branch whose history was cut before it meets main has no base.
		git(t, clone, "checkout", "-b", "old")
		commitFile(t, clone, "old.go", "x\n")
		git(t, clone, "push", "origin", "old")
		git(t, thin, "fetch", "--depth", "1", "origin", "old")
		git(t, thin, "checkout", "-b", "old", "FETCH_HEAD")
		writeFile(t, thin, "open.go", "x\n")
		w := worktreeAt(t, readUnmerged(t, thin), thin)
		wantFiles(t, w, "open.go ? u")
		if w.CommittedKnown {
			t.Errorf("claims to know: %+v", w)
		}
	})
	t.Run("unborn", func(t *testing.T) {
		root, e := filepath.EvalSymlinks(t.TempDir())
		if e != nil {
			t.Fatal(e)
		}
		git(t, root, "init", "-b", "main")
		writeFile(t, root, "first.go", "x\n")
		w := worktreeAt(t, readUnmerged(t, root), root)
		wantFiles(t, w, "first.go ? u")
		if w.Head != "" {
			t.Errorf("head %q", w.Head)
		}
	})
}

func TestUnmergedFindsRenamedDefaultBranch(t *testing.T) {
	t.Parallel()
	base, e := filepath.EvalSymlinks(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	origin, clone := filepath.Join(base, "origin"), filepath.Join(base, "clone")
	git(t, base, "init", "-b", "trunk", origin)
	commitFile(t, origin, "a.go", "a\n")
	git(t, base, "clone", origin, clone)
	if repo := readUnmerged(t, clone); repo.DefaultRef != "origin/trunk" {
		t.Errorf("default ref %q", repo.DefaultRef)
	}
}

// One checkout that cannot be read must not hide the others.
func TestUnmergedSurvivesABrokenAndAMissingWorktree(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	good := addWorktree(t, clone, "good", "origin/main")
	broken := addWorktree(t, clone, "broken", "origin/main")
	missing := addWorktree(t, clone, "missing", "origin/main")
	writeFile(t, good, "a.go", "a\n")
	writeFile(t, broken, ".git", "not a pointer\n")
	if e := os.RemoveAll(missing); e != nil {
		t.Fatal(e)
	}
	repo := readUnmerged(t, clone)
	wantFiles(t, worktreeAt(t, repo, good), "a.go ? u")
	if w := worktreeAt(t, repo, broken); w.Err == nil {
		t.Errorf("broken worktree read as clean: %+v", w)
	}
	if len(repo.Worktrees) != 3 {
		t.Errorf("worktrees %+v", repo.Worktrees)
	}
}

// Reading a repository never runs a program its own config names and never
// changes it.
func TestUnmergedRunsNoRepositoryPrograms(t *testing.T) {
	t.Parallel()
	origin, clone := clonedRepo(t)
	commitFile(t, origin, ".gitattributes", "*.go filter=evil diff=evil\n")
	commitFile(t, origin, "a.go", "a\n")
	git(t, clone, "pull")
	marker := filepath.Join(filepath.Dir(clone), "ran")
	for _, key := range []string{"filter.evil.clean", "diff.evil.textconv", "diff.evil.command", "diff.external", "core.fsmonitor"} {
		git(t, clone, "config", key, "touch "+marker+"; cat")
	}
	writeFile(t, clone, "a.go", "b\n")
	index := filepath.Join(clone, ".git", "index")
	before, e := os.ReadFile(index)
	if e != nil {
		t.Fatal(e)
	}
	wantFiles(t, worktreeAt(t, readUnmerged(t, clone), clone), "a.go M u")
	if _, e := os.Stat(marker); !errors.Is(e, os.ErrNotExist) {
		t.Error("a program from the repository's config ran")
	}
	if after, _ := os.ReadFile(index); string(after) != string(before) {
		t.Error("the index was rewritten")
	}
}

func TestUnmergedOutsideARepository(t *testing.T) {
	t.Parallel()
	if _, e := Unmerged(context.Background(), t.TempDir()); e == nil {
		t.Error("no error outside a repository")
	}
}

// Another person's worktree is checked against what this clone knows.
func TestWithOthersUsesTheCommitsThisCloneHas(t *testing.T) {
	t.Parallel()
	origin, clone := clonedRepo(t)
	mine := addWorktree(t, clone, "mine", "origin/main")
	commitFile(t, mine, "a.go", "mine\n")
	git(t, clone, "push", "origin", "mine")

	// Theirs is stacked on mine, and one of its files has since been merged.
	theirs := filepath.Join(filepath.Dir(clone), "theirs")
	git(t, filepath.Dir(clone), "clone", "-b", "mine", origin, theirs)
	commitFile(t, theirs, "b.go", "theirs\n")
	head := git(t, theirs, "rev-parse", "HEAD")
	listed := []UnmergedFile{{Path: "a.go", Committed: true}, {Path: "b.go", Committed: true}, {Path: "merged.go", Committed: true}, {Path: "open.go", Uncommitted: true}}
	join := func(head string) UnmergedRepo {
		t.Helper()
		own := readUnmerged(t, clone)
		repo, e := WithOthers(context.Background(), own, []UnmergedWorktree{{Head: head, Files: listed}})
		if e != nil {
			t.Fatal(e)
		}
		if len(repo.Worktrees) != len(own.Worktrees)+1 {
			t.Fatalf("worktrees %+v", repo.Worktrees)
		}
		return repo
	}
	paths := func(w UnmergedWorktree) (out []string) {
		for _, f := range w.Files {
			out = append(out, f.Path)
		}
		return
	}

	// Not fetched yet: everything they list counts, and nothing is fetched.
	for _, h := range []string{head, "", "--all", "HEAD"} {
		repo := join(h)
		if w := repo.Worktrees[len(repo.Worktrees)-1]; len(w.Files) != 4 || len(w.Commits) != 0 || len(repo.Diverged) != 0 {
			t.Errorf("%q: %+v %v", h, w, repo.Diverged)
		}
	}
	git(t, theirs, "push", "origin", "HEAD:theirs")
	git(t, clone, "fetch", "origin")
	repo := join(head)
	last := len(repo.Worktrees) - 1
	if got := paths(repo.Worktrees[last]); !slices.Equal(got, []string{"a.go", "b.go", "open.go"}) {
		t.Errorf("files %q", got)
	}
	if len(repo.Diverged) != 1 {
		t.Fatalf("diverged %v", repo.Diverged)
	}
	for pair, sides := range repo.Diverged {
		if pair[1] != last || len(sides[0]) != 0 || !reflect.DeepEqual(sides[1], map[string]bool{"b.go": true}) {
			t.Errorf("%v: %v", pair, sides)
		}
	}
}

// A fetch between the two reads must not make shared commits look separate.
func TestWithOthersKeepsTheDefaultBranchItStartedWith(t *testing.T) {
	t.Parallel()
	origin, clone := clonedRepo(t)
	mine := addWorktree(t, clone, "mine", "origin/main")
	commitFile(t, mine, "a.go", "shared\n")
	theirs := addWorktree(t, clone, "theirs", "mine")
	commitFile(t, theirs, "a.go", "theirs\n")
	head := git(t, theirs, "rev-parse", "HEAD")
	git(t, clone, "worktree", "remove", theirs)

	own := readUnmerged(t, clone)
	git(t, clone, "push", "origin", "mine")
	git(t, origin, "merge", "--ff-only", "mine")
	git(t, clone, "fetch", "origin")
	repo, e := WithOthers(context.Background(), own, []UnmergedWorktree{{Head: head, Files: []UnmergedFile{{Path: "a.go", Committed: true}}}})
	if e != nil {
		t.Fatal(e)
	}
	if len(repo.Diverged) != 1 {
		t.Errorf("shared commits not recognised: %v", repo.Diverged)
	}
}

func TestMainRootMatchesUnmerged(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	side := addWorktree(t, clone, "side", "origin/main")
	for _, path := range []string{clone, side} {
		if root, e := MainRoot(context.Background(), path); e != nil || root != clone {
			t.Errorf("%s: %q %v", path, root, e)
		}
	}
	if _, e := MainRoot(context.Background(), t.TempDir()); e == nil {
		t.Error("no error outside a repository")
	}
}
