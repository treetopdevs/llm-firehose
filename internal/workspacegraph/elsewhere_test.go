package workspacegraph

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// elsewhere renders ChangedElsewhere as "branch path status c|u|cu".
func elsewhere(t *testing.T, self, path string) []string {
	t.Helper()
	repo := readUnmerged(t, self)
	i := repo.At(self)
	if i < 0 {
		t.Fatalf("no worktree %s", self)
	}
	out := []string{}
	for _, c := range repo.ChangedElsewhere(i, path) {
		out = append(out, repo.Worktrees[c.Worktree].Branch+" "+describe([]UnmergedFile{c.File})[0])
	}
	return out
}

func TestChangedElsewhereSeesEveryKindOfChange(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	commitFile(t, clone, "gone.go", "x\n")
	commitFile(t, clone, "old.go", "x\n")
	git(t, clone, "push", "origin", "HEAD:refs/heads/next")
	git(t, clone, "update-ref", "refs/remotes/origin/main", "HEAD")
	self := addWorktree(t, clone, "self", "origin/main")
	other := addWorktree(t, clone, "other", "origin/main")
	commitFile(t, other, "committed.go", "a\n")
	commitFile(t, other, "both.go", "a\n")
	git(t, other, "mv", "old.go", "new.go")
	git(t, other, "commit", "-m", "rename")
	writeFile(t, other, "both.go", "b\n")
	writeFile(t, other, "README.md", "edited\n")
	writeFile(t, other, "pkg/untracked.go", "a\n")
	if e := os.Remove(filepath.Join(other, "gone.go")); e != nil {
		t.Fatal(e)
	}
	for path, want := range map[string][]string{
		"committed.go":     {"other committed.go A c"},
		"both.go":          {"other both.go M cu"},
		"README.md":        {"other README.md M u"},
		"pkg/untracked.go": {"other pkg/untracked.go ? u"},
		"pkg":              {"other pkg/untracked.go ? u"},
		"pk":               {},
		"gone.go":          {"other gone.go D u"},
		"old.go":           {"other old.go D c"},
		"new.go":           {"other new.go A c"},
		"untouched.go":     {},
	} {
		if got := elsewhere(t, self, path); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %q, want %q", path, got, want)
		}
	}
	if got := elsewhere(t, other, "both.go"); len(got) != 0 {
		t.Errorf("a worktree is not elsewhere to itself: %q", got)
	}
}

// Commits the asking worktree already has are not someone else's change.
func TestChangedElsewhereIgnoresSharedCommits(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	lower := addWorktree(t, clone, "lower", "origin/main")
	commitFile(t, lower, "a.go", "lower\n")
	upper := addWorktree(t, clone, "upper", "lower")
	if got := elsewhere(t, upper, "a.go"); len(got) != 0 {
		t.Errorf("shared commit reported: %q", got)
	}
	commitFile(t, lower, "a.go", "lower again\n")
	if got, want := elsewhere(t, upper, "a.go"), []string{"lower a.go A c"}; !reflect.DeepEqual(got, want) {
		t.Errorf("later commit: got %q, want %q", got, want)
	}
	if got := elsewhere(t, lower, "a.go"); len(got) != 0 {
		t.Errorf("the other side has only shared commits: %q", got)
	}
	writeFile(t, upper, "a.go", "open\n")
	if got, want := elsewhere(t, lower, "a.go"), []string{"upper a.go M cu"}; !reflect.DeepEqual(got, want) {
		t.Errorf("uncommitted: got %q, want %q", got, want)
	}
}

func TestLocatePath(t *testing.T) {
	t.Parallel()
	_, clone := clonedRepo(t)
	writeFile(t, clone, "dir/a.go", "a\n")
	inner := filepath.Join(clone, "trees", "inner")
	git(t, clone, "worktree", "add", "-b", "inner", inner, "origin/main")
	link := filepath.Join(filepath.Dir(clone), "link")
	if e := os.Symlink(clone, link); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink("a.go", filepath.Join(clone, "dir", "alias.go")); e != nil {
		t.Fatal(e)
	}
	for path, want := range map[string][2]string{
		clone:                                {clone, "."},
		filepath.Join(clone, "dir"):          {clone, "dir"},
		filepath.Join(clone, "dir/a.go"):     {clone, "dir/a.go"},
		filepath.Join(clone, "dir/alias.go"): {clone, "dir/alias.go"},
		filepath.Join(clone, "no/such/b.go"): {clone, "no/such/b.go"},
		filepath.Join(link, "dir/a.go"):      {clone, "dir/a.go"},
		filepath.Join(inner, "README.md"):    {inner, "README.md"},
	} {
		root, rel, e := LocatePath(path)
		if e != nil || root != want[0] || rel != want[1] {
			t.Errorf("%s: got %q %q %v, want %q", path, root, rel, e, want)
		}
	}
	if _, _, e := LocatePath(t.TempDir()); e == nil {
		t.Error("a directory outside any repository was located")
	}
}
