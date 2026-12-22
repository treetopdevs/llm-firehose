package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	t3ThreadA = "11111111-1111-4111-8111-111111111111"
	t3Session = "22222222-2222-4222-8222-222222222222"
)

// t3Log writes the sanitized fixture, opened by session, as the log of thread.
func t3Log(t *testing.T, dir, thread, session, extra string) {
	t.Helper()
	line, err := os.ReadFile("../t3links/testdata/claude-resume.txt")
	if err != nil {
		t.Fatal(err)
	}
	line = bytes.ReplaceAll(line, []byte("sample-native-session"), []byte(session))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events."+thread+".log"), append(line, extra...), 0o600); err != nil {
		t.Fatal(err)
	}
}

func t3Env(env map[string]string) func(string) string {
	return func(k string) string { return env[k] }
}

func runT3(t *testing.T, env map[string]string, home string, args ...string) string {
	t.Helper()
	var out bytes.Buffer
	if err := T3Thread(args, t3Env(env), home, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestT3ThreadFindsSessionByPrefix(t *testing.T) {
	home := t.TempDir()
	t3Log(t, filepath.Join(home, ".t3", "userdata", "logs", "provider"), t3ThreadA, t3Session, "")
	for _, arg := range []string{t3Session, "22222222"} {
		got := runT3(t, nil, home, arg)
		want := "thread " + t3ThreadA + "\n" +
			"  claude-code session " + t3Session + "\n" +
			"  last opened 2026-11-23T11:09:44Z (resume)\n" +
			"  t3 thread show " + t3ThreadA + "\n"
		if got != want {
			t.Fatalf("got:\n%s\nwant:\n%s", got, want)
		}
	}
}

func TestT3ThreadRejectsShortOrMissingPrefix(t *testing.T) {
	for _, args := range [][]string{nil, {""}, {"2222222"}, {"--json"}, {t3Session, "extra"}, {t3Session, "--json"}, {"--nope", t3Session}} {
		var out bytes.Buffer
		err := T3Thread(args, t3Env(nil), t.TempDir(), &out)
		if err == nil || !strings.Contains(err.Error(), "usage: firehose t3 thread") || out.Len() != 0 {
			t.Fatalf("%q: err %v, out %q", args, err, out.String())
		}
	}
}

func TestT3ThreadPrintsEveryAmbiguousPrefixMatch(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".t3", "userdata", "logs", "provider")
	const second = "22222222-3333-4333-8333-333333333333"
	t3Log(t, dir, t3ThreadA, t3Session, "")
	t3Log(t, dir, "44444444-4444-4444-8444-444444444444", second, "")
	t3Log(t, dir, "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777", "")
	got := runT3(t, nil, home, "22222222")
	if strings.Count(got, "thread show ") != 2 || !strings.Contains(got, t3Session) || !strings.Contains(got, second) || strings.Contains(got, "77777777") {
		t.Fatal(got)
	}
}

func TestT3ThreadIsQuietWhenT3Absent(t *testing.T) {
	home := t.TempDir()
	if got := runT3(t, nil, home, t3Session); got != "no T3 thread found for session "+t3Session+"\n" {
		t.Fatalf("%q", got)
	}
	if got := runT3(t, nil, home, "--json", t3Session); !strings.Contains(got, `"links":[]`) {
		t.Fatalf("%q", got)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal("wrote under home", err)
	}
}

func TestT3ThreadJSONKeys(t *testing.T) {
	dir := t.TempDir()
	t3Log(t, dir, t3ThreadA, t3Session, "")
	t3Log(t, dir, "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777", "")
	var got struct {
		Links []map[string]any `json:"links"`
	}
	var top map[string]any
	out := []byte(runT3(t, nil, t.TempDir(), "--provider-dir", dir, "--json", "22222222"))
	if err := json.Unmarshal(out, &top); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out, &got); err != nil || len(got.Links) != 1 {
		t.Fatal(err, string(out))
	}
	keys := func(m map[string]any) string {
		var k []string
		for name := range m {
			k = append(k, name)
		}
		slices.Sort(k)
		return strings.Join(k, " ")
	}
	if keys(top) != "links skipped_records" || keys(got.Links[0]) != "evidence observed_at session_id source thread_id" {
		t.Fatal(string(out))
	}
}

func TestT3ThreadPrintsLauncherPath(t *testing.T) {
	home, t3Home := t.TempDir(), t.TempDir()
	for _, root := range []string{filepath.Join(home, ".t3"), t3Home} {
		t3Log(t, filepath.Join(root, "userdata", "logs", "provider"), t3ThreadA, t3Session, "")
	}
	for _, c := range []struct {
		env  map[string]string
		root string
		base string
	}{
		{nil, filepath.Join(home, ".t3"), ""},
		{map[string]string{"T3CODE_HOME": t3Home}, t3Home, " --base-dir " + shellQuote(t3Home)},
	} {
		show := " thread show" + c.base + " " + t3ThreadA + "\n"
		if got := runT3(t, c.env, home, t3Session); !strings.Contains(got, "\n  t3"+show) {
			t.Fatal("without a launcher:", got)
		}
		launcher := filepath.Join(c.root, "bin", "t3")
		if err := os.MkdirAll(filepath.Dir(launcher), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if got := runT3(t, c.env, home, t3Session); !strings.Contains(got, "\n  "+shellQuote(launcher)+show) {
			t.Fatal("with a launcher:", got)
		}
	}
}

// Logs named with --provider-dir can belong to another T3 install, so the
// command must target that install, or not be offered when it is unknown.
func TestT3ThreadCommandFollowsProviderDir(t *testing.T) {
	home, t3Home, other := t.TempDir(), t.TempDir(), filepath.Clean(t.TempDir())
	env := map[string]string{"T3CODE_HOME": t3Home}
	dir := filepath.Join(other, "userdata", "logs", "provider")
	t3Log(t, dir, t3ThreadA, t3Session, "")
	got := runT3(t, env, home, "--provider-dir", dir, t3Session)
	if want := "\n  t3 thread show --base-dir " + shellQuote(other) + " " + t3ThreadA + "\n"; !strings.Contains(got, want) {
		t.Fatalf("got %q, want it to contain %q", got, want)
	}

	// A program beside the logs is not suggested: only the user's own install
	// says what to run.
	own := filepath.Join(t3Home, "bin", "t3")
	for _, path := range []string{filepath.Join(other, "bin", "t3"), own} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		launcher := "t3"
		if path == own {
			launcher = shellQuote(own)
		}
		got = runT3(t, env, home, "--provider-dir", dir, t3Session)
		if want := "\n  " + launcher + " thread show --base-dir " + shellQuote(other) + " " + t3ThreadA + "\n"; !strings.Contains(got, want) {
			t.Fatalf("with %s: got %q, want it to contain %q", path, got, want)
		}
	}

	copied := t.TempDir()
	t3Log(t, copied, t3ThreadA, t3Session, "")
	got = runT3(t, env, home, "--provider-dir", copied, t3Session)
	if strings.Contains(got, "thread show") || !strings.Contains(got, "thread "+t3ThreadA) || !strings.Contains(got, "T3 install that wrote these logs") {
		t.Fatalf("logs from an unknown install: %q", got)
	}
}

func TestT3ThreadNoMatchReportsSkippedRecords(t *testing.T) {
	dir := t.TempDir()
	t3Log(t, dir, t3ThreadA, t3Session, "")
	if got := runT3(t, nil, t.TempDir(), "--provider-dir", dir, "99999999"); got != "no T3 thread found for session 99999999\n" {
		t.Fatalf("%q", got)
	}
	t3Log(t, dir, t3ThreadA, t3Session, "query.open not json\n")
	got := runT3(t, nil, t.TempDir(), "--provider-dir", dir, "99999999")
	if got != "no T3 thread found for session 99999999\n1 query.open records in the T3 logs could not be read\n" {
		t.Fatalf("%q", got)
	}
}

func TestT3ThreadProviderDirDefaults(t *testing.T) {
	home, t3Home, flagged := t.TempDir(), t.TempDir(), t.TempDir()
	const fromHome, fromEnv, fromFlag = "aaaaaaaa-1111-4111-8111-111111111111", "bbbbbbbb-1111-4111-8111-111111111111", "cccccccc-1111-4111-8111-111111111111"
	t3Log(t, filepath.Join(home, ".t3", "userdata", "logs", "provider"), fromHome, t3Session, "")
	t3Log(t, filepath.Join(t3Home, "userdata", "logs", "provider"), fromEnv, t3Session, "")
	t3Log(t, flagged, fromFlag, t3Session, "")
	env := map[string]string{"T3CODE_HOME": t3Home}
	for want, got := range map[string]string{
		fromHome: runT3(t, nil, home, t3Session),
		fromEnv:  runT3(t, env, home, t3Session),
		fromFlag: runT3(t, env, home, "--provider-dir", flagged, t3Session),
	} {
		if !strings.HasPrefix(got, "thread "+want+"\n") || strings.Count(got, "claude-code session ") != 1 {
			t.Fatalf("want %s: %s", want, got)
		}
	}
}

func TestT3ThreadQuotesLauncherPath(t *testing.T) {
	t3Home := filepath.Join(t.TempDir(), "it's T3 $HOME")
	t3Log(t, filepath.Join(t3Home, "userdata", "logs", "provider"), t3ThreadA, t3Session, "")
	launcher := filepath.Join(t3Home, "bin", "t3")
	if err := os.MkdirAll(filepath.Dir(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\necho \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := runT3(t, map[string]string{"T3CODE_HOME": t3Home}, t.TempDir(), t3Session)
	lines := strings.Split(strings.TrimSpace(got), "\n")
	command := strings.TrimSpace(lines[len(lines)-1])
	out, err := exec.Command("sh", "-c", command).CombinedOutput()
	if err != nil || string(out) != "thread show --base-dir "+t3Home+" "+t3ThreadA+"\n" {
		t.Fatalf("%q: %v %q", command, err, out)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestT3ThreadReportsWriteErrors(t *testing.T) {
	dir := t.TempDir()
	t3Log(t, dir, t3ThreadA, t3Session, "")
	for _, args := range [][]string{{t3Session}, {"99999999"}, {"--json", t3Session}} {
		err := T3Thread(append([]string{"--provider-dir", dir}, args...), t3Env(nil), t.TempDir(), failingWriter{})
		if err == nil || !strings.Contains(err.Error(), "disk full") {
			t.Fatalf("%q: %v", args, err)
		}
	}
}

func TestT3RejectsUnknownSubcommand(t *testing.T) {
	for _, args := range [][]string{nil, {"list"}, {t3Session}} {
		var out bytes.Buffer
		err := T3(args, t3Env(nil), t.TempDir(), &out)
		if err == nil || !strings.Contains(err.Error(), "usage: firehose t3 thread") || out.Len() != 0 {
			t.Fatalf("%q: err %v, out %q", args, err, out.String())
		}
	}
}

// The command must open the right thread from any directory and whatever
// T3CODE_HOME the shell has.
func TestT3ThreadCommandDoesNotDependOnTheShell(t *testing.T) {
	home := t.TempDir()
	defaultHome := filepath.Join(home, ".t3")
	defaultLogs := filepath.Join(defaultHome, "userdata", "logs", "provider")
	t3Log(t, defaultLogs, t3ThreadA, t3Session, "")
	got := runT3(t, map[string]string{"T3CODE_HOME": t.TempDir()}, home, "--provider-dir", defaultLogs, t3Session)
	if want := " thread show --base-dir " + shellQuote(defaultHome) + " " + t3ThreadA + "\n"; !strings.Contains(got, want) {
		t.Fatalf("default logs with another T3CODE_HOME: got %q, want %q", got, want)
	}

	work := t.TempDir()
	t3Log(t, filepath.Join(work, "rel", "userdata", "logs", "provider"), t3ThreadA, t3Session, "")
	t.Chdir(work)
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join("rel", "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("rel", "bin", "t3"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got = runT3(t, map[string]string{"T3CODE_HOME": "rel"}, home, t3Session)
	rel := filepath.Join(cwd, "rel")
	if want := "\n  " + shellQuote(filepath.Join(rel, "bin", "t3")) + " thread show --base-dir " + shellQuote(rel) + " " + t3ThreadA + "\n"; !strings.Contains(got, want) {
		t.Fatalf("relative T3CODE_HOME: got %q, want %q", got, want)
	}
}
