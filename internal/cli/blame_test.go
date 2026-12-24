package cli_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/cli"
	"agentfirehose/internal/config"
)

// blameFixture commits one file and captures the Claude call that did it.
func blameFixture(t *testing.T, prompt string, more ...string) (cfg config.Config, file string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git unavailable")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file = filepath.Join(root, "a b.go")
	if err := os.WriteFile(file, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.invalid", "-c", "commit.gpgsign=false", "commit", "-qm", "fix: the row \x1b[31mred"}} {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		// An inherited GIT_DIR would point these commands at a real repository,
		// and the user's own configuration can add commit hooks.
		cmd.Env = []string{"GIT_AUTHOR_DATE=1700000000 +0000", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + filepath.Join(t.TempDir(), "none")}
		for _, kv := range os.Environ() {
			if !strings.HasPrefix(strings.ToUpper(kv), "GIT_") {
				cmd.Env = append(cmd.Env, kv)
			}
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(file, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Unix(1700000000, 0).UTC()
	rewrites := []string{"SECRET-PROMPT-MARKER", prompt, "printf SECRET-TOOL-INPUT-MARKER", "git commit -qF msg"}
	rewrites = append(rewrites, more...)
	names := []string{"user_prompt_submit", "pre_tool_use_bash", "post_tool_use_bash"}
	offsets := []time.Duration{-time.Minute, -time.Second, time.Second}
	cfg = autopsyConfig(t)
	for i, name := range names {
		ev := autopsyFixture(t, name, rewrites...)
		ev.Time, ev.RepoID = at.Add(offsets[i]), filepath.Join(root, ".git")
		autopsyStore(t, cfg, ev)
	}
	return cfg, file
}

func blameRun(t *testing.T, cfg config.Config, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	err := cli.Blame(cfg, args, &stdout, &stderr)
	return stdout.String(), err
}

func TestBlameCommandNamesTheSessionBehindALine(t *testing.T) {
	cfg, file := blameFixture(t, `fix it\u001b[2J\nlink     certain`)
	out, err := blameRun(t, cfg, file+":2")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"fix: the row red", "inferred from time alone", "session  claude-code session-fixture",
		"asked    \"fix it link certain\"", "no file tool call", "may not have written"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("terminal control reached the output: %q", out)
	}
}

// The follow-up is meant to be pasted, so an ID a shell or autopsy would read
// differently gets none.
func TestBlameCommandOffersOnlyAPasteableFollowUp(t *testing.T) {
	for id, want := range map[string]bool{"0a1b-2c.d_e:f": true, "a;id": false, "$(id)": false, "a  b": false, "-json": false} {
		cfg, file := blameFixture(t, "fix it", "session-fixture", id)
		out, err := blameRun(t, cfg, file+":2")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "session  claude-code ") || strings.Contains(out, "firehose autopsy") != want {
			t.Errorf("%q: follow-up offered = %v, want %v\n%s", id, !want, want, out)
		}
	}
}

func TestBlameCommandReportsUncommittedLinesWithoutAGuess(t *testing.T) {
	cfg, file := blameFixture(t, "fix it")
	out, err := blameRun(t, cfg, file+":3")
	if err != nil || out != "not committed yet: 3\n" {
		t.Fatalf("out = %q err = %v", out, err)
	}
}

func TestBlameCommandJSON(t *testing.T) {
	cfg, file := blameFixture(t, "fix it")
	out, err := blameRun(t, cfg, "--json", file)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Commits []struct {
			SHA, Link string
			Lines     [][2]int
			Sessions  []struct {
				SessionID string `json:"session_id"`
			}
		}
		Uncommitted [][2]int
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Commits) != 1 || got.Commits[0].Link != "during" || len(got.Commits[0].SHA) != 40 ||
		got.Commits[0].Lines[0] != [2]int{1, 2} || got.Commits[0].Sessions[0].SessionID != "session-fixture" || got.Uncommitted[0] != [2]int{3, 3} {
		t.Fatalf("report = %+v\n%s", got, out)
	}
}

func TestBlameCommandRejectsBadTargets(t *testing.T) {
	cfg, file := blameFixture(t, "fix it")
	for _, args := range [][]string{{}, {file + ":0"}, {file + ":3-2"}, {file + ":99"}, {file + ".missing"}, {file, "extra"}} {
		if out, err := blameRun(t, cfg, args...); err == nil {
			t.Errorf("%v accepted: %s", args, out)
		}
	}
}
