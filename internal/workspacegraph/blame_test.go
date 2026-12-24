package workspacegraph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func blameGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=T", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Env = append(scanEnv(os.Environ()), "GIT_AUTHOR_DATE=1700000000 +0000", "GIT_COMMITTER_DATE=1700009999 +0000",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(t.TempDir(), "none"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func blameWrite(t *testing.T, root, name, text string) string {
	t.Helper()
	p := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func blameRepo(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blameGit(t, root, "init", "-q")
	return root
}

func TestBlameFileFollowsRenamesAndMarksUncommittedLines(t *testing.T) {
	root := blameRepo(t)
	blameWrite(t, root, "old name.go", "one\ntwo\nthree\nfour\n")
	blameGit(t, root, "add", ".")
	blameGit(t, root, "commit", "-qm", "first: subject")
	first := blameGit(t, root, "rev-parse", "HEAD")
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	blameGit(t, root, "mv", "old name.go", "sub/n\u00e9w.go")
	blameGit(t, root, "commit", "-qm", "rename")
	file := blameWrite(t, root, "sub/n\u00e9w.go", "one\ntwo\nthree\nfour\nfive\n")

	repo, lines, err := BlameFile(context.Background(), file, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if repo != filepath.Join(root, ".git") || len(lines) != 5 {
		t.Fatalf("repo = %q lines = %+v", repo, lines)
	}
	want := BlameLine{Line: 2, SHA: first, AuthorTime: time.Unix(1700000000, 0).UTC(), Subject: "first: subject", Path: "old name.go"}
	if lines[1] != want {
		t.Fatalf("line 2 = %+v, want %+v", lines[1], want)
	}
	if lines[4].Line != 5 || lines[4].SHA != "" {
		t.Fatalf("line 5 = %+v, want uncommitted", lines[4])
	}
	if _, lines, err = BlameFile(context.Background(), file, 2, 3); err != nil || len(lines) != 2 || lines[0].Line != 2 {
		t.Fatalf("range = %+v, %v", lines, err)
	}
	if _, _, err = BlameFile(context.Background(), file, 99, 99); err == nil || !strings.Contains(err.Error(), "lack that line") {
		t.Fatalf("missing line: %v", err)
	}
}

func TestBlameFileInALinkedWorktreeNamesTheSharedRepository(t *testing.T) {
	root := blameRepo(t)
	blameWrite(t, root, "a.go", "one\n")
	blameGit(t, root, "add", ".")
	blameGit(t, root, "commit", "-qm", "first")
	linked := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-linked")
	blameGit(t, root, "worktree", "add", "-q", linked)
	t.Cleanup(func() { os.RemoveAll(linked) })
	blameWrite(t, linked, "a.go", "one\ntwo\n")
	blameGit(t, linked, "commit", "-qam", "second")
	repo, lines, err := BlameFile(context.Background(), filepath.Join(linked, "a.go"), 2, 2)
	if err != nil || repo != filepath.Join(root, ".git") || len(lines) != 1 || lines[0].Subject != "second" {
		t.Fatalf("repo = %q lines = %+v err = %v", repo, lines, err)
	}
}

func TestBlameFileNeverRunsRepositoryPrograms(t *testing.T) {
	root := blameRepo(t)
	file := blameWrite(t, root, "a.go", "one\n")
	blameGit(t, root, "add", ".")
	blameGit(t, root, "commit", "-qm", "first")
	ran := filepath.Join(root, "ran")
	blameWrite(t, root, ".gitattributes", "*.go filter=x diff=x\n")
	blameGit(t, root, "config", "filter.x.clean", "touch '"+ran+"'; cat")
	blameGit(t, root, "config", "diff.x.textconv", "touch '"+ran+"'; cat")
	blameWrite(t, root, "a.go", "one\ntwo\n")
	if _, _, err := BlameFile(context.Background(), file, 0, 0); err != nil {
		t.Logf("refused: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a program from the repository config ran")
	}
}

func TestBlameFileRefusals(t *testing.T) {
	root := blameRepo(t)
	untracked := blameWrite(t, root, "a.go", "one\n")
	if _, _, err := BlameFile(context.Background(), untracked, 0, 0); err == nil {
		t.Error("untracked file accepted")
	}
	if _, _, err := BlameFile(context.Background(), root, 0, 0); err == nil {
		t.Error("directory accepted")
	}
	outside := blameWrite(t, t.TempDir(), "a.go", "one\n")
	if _, _, err := BlameFile(context.Background(), outside, 0, 0); err == nil {
		t.Error("file outside a repository accepted")
	}
	blameGit(t, root, "add", ".")
	blameGit(t, root, "commit", "-qm", "first")
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if _, _, err := BlameFile(ctx, untracked, 0, 0); err == nil {
		t.Error("expired context accepted")
	}
}
