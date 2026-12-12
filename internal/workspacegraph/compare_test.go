package workspacegraph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentfirehose/internal/privacy"
)

func gitRunTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestAheadBehindMatchesCompare(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	gitRunTest(t, dir, "init", "-b", "main")
	commit := func(name, content string) string {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		gitRunTest(t, dir, "add", name)
		gitRunTest(t, dir, "commit", "-m", name)
		return gitRunTest(t, dir, "rev-parse", "HEAD")
	}

	c0 := commit("base.txt", "0\n")
	c1 := commit("m1.txt", "1\n")
	c2 := commit("m2.txt", "2\n")

	// Diverged branch from c0 with 3 commits.
	gitRunTest(t, dir, "checkout", "-b", "feature", c0)
	f1 := commit("f1.txt", "1\n")
	f2 := commit("f2.txt", "2\n")
	f3 := commit("f3.txt", "3\n")

	// Disconnected orphan branch with 2 commits.
	gitRunTest(t, dir, "checkout", "--orphan", "orphan")
	gitRunTest(t, dir, "rm", "-rf", ".")
	_ = commit("o1.txt", "1\n")
	o2 := commit("o2.txt", "2\n")

	// Return to main and merge f1.
	gitRunTest(t, dir, "checkout", "main")
	gitRunTest(t, dir, "merge", "--no-ff", "-m", "merge f1", f1)
	mMerged := gitRunTest(t, dir, "rev-parse", "HEAD")

	svc := New(privacy.ModeFull)
	ctx := context.Background()
	repo, err := svc.Register(ctx, dir, "git")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if _, err := svc.Snapshot(ctx, repo.ID, "", true); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	cases := []struct {
		name     string
		selected string
		target   string
		ahead    int
		behind   int
	}{
		{"identical", c2, c2, 0, 0},
		{"linear ahead", c2, c0, 2, 0},
		{"linear behind", c0, c2, 0, 2},
		{"diverged", f3, c2, 3, 2},
		{"after merge", f2, mMerged, 1, 3},
		{"disconnected orphan", o2, c2, 2, 3},
		{"default target", f3, "", 2, 3},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ahead, behind, err := svc.AheadBehind(ctx, repo.ID, tc.selected, tc.target)
			if err != nil {
				t.Fatalf("AheadBehind(%s, %s): %v", tc.selected, tc.target, err)
			}
			cmp, err := svc.Compare(ctx, repo.ID, tc.selected, tc.target)
			if err != nil {
				t.Fatalf("Compare(%s, %s): %v", tc.selected, tc.target, err)
			}
			if ahead != len(cmp.SelectedOnly) || behind != len(cmp.TargetOnly) {
				t.Fatalf("AheadBehind=(%d,%d) != Compare=(%d,%d)", ahead, behind, len(cmp.SelectedOnly), len(cmp.TargetOnly))
			}
			if ahead != tc.ahead || behind != tc.behind {
				t.Fatalf("got (%d,%d), want (%d,%d)", ahead, behind, tc.ahead, tc.behind)
			}
		})
	}

	// Missing/nonexistent revision must return an error (matching Compare's GC check).
	missing := strings.Repeat("deadbeef", 5)
	if _, _, err := svc.AheadBehind(ctx, repo.ID, missing, c1); err == nil {
		t.Fatal("expected error for missing revision")
	}
	if _, _, err := svc.AheadBehind(ctx, repo.ID, missing, missing); err == nil {
		t.Fatal("expected error when both revisions are missing even if equal")
	}
}
