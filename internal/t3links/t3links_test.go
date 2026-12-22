package t3links

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	uuidThread = "11111111-1111-4111-8111-111111111111"
	session    = "22222222-2222-4222-8222-222222222222"
	other      = "55555555-5555-4555-8555-555555555555"
	// The ids in the delegated and project fixtures, decoded once.
	delegated = "thread:delegated-task:command%3Amcp%3A11111111-1111-4111-8111-111111111111%3Adelegate-task%3Asample-label"
	project   = "thread:project:11111111-1111-4111-8111-111111111111:44444444-4444-4444-8444-444444444444"
)

// fixture loads a sanitized provider log line with the session placeholder filled in.
func fixture(t *testing.T, name string) string {
	t.Helper()
	line, err := os.ReadFile(filepath.Join("testdata", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(bytes.ReplaceAll(line, []byte("sample-native-session"), []byte(session)))
}

// mutate replaces old with new in line and fails if old is absent.
func mutate(t *testing.T, line, old, new string) string {
	t.Helper()
	if !strings.Contains(line, old) {
		t.Fatalf("fixture lacks %q", old)
	}
	return strings.Replace(line, old, new, 1)
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func want(t *testing.T, got Result, skipped int, threads ...string) {
	t.Helper()
	ids := []string{}
	for _, l := range got.Links {
		ids = append(ids, l.ThreadID)
	}
	if got.SkippedRecords != skipped || strings.Join(ids, " ") != strings.Join(threads, " ") {
		t.Fatalf("links %v skipped %d, want %v skipped %d", ids, got.SkippedRecords, threads, skipped)
	}
}

func TestReadClaudeStartAndResume(t *testing.T) {
	for name, c := range map[string]struct{ evidence, at string }{
		"claude-sessionId": {"sessionId", "2026-11-13T11:23:24.353Z"},
		"claude-resume":    {"resume", "2026-11-23T11:09:44.449Z"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "events."+uuidThread+".log", fixture(t, name))
			got := Read(dir)
			want(t, got, 0, uuidThread)
			at, _ := time.Parse(time.RFC3339Nano, c.at)
			l := got.Links[0]
			if l.Source != "claude-code" || l.SessionID != session || l.Evidence != c.evidence || !l.ObservedAt.Equal(at) {
				t.Fatalf("link %+v", l)
			}
		})
	}
}

func TestReadTakesThreadFromProviderSessionID(t *testing.T) {
	for name, thread := range map[string]string{"claude-delegated": delegated, "claude-project": project} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "events.thread-sample-slug.log", fixture(t, name))
			want(t, Read(dir), 0, thread)
		})
	}
}

func TestReadRejectsUnsafeOrDisagreeingThreadID(t *testing.T) {
	line := fixture(t, "claude-project")
	encoded := "thread%3Aproject%3A11111111-1111-4111-8111-111111111111%3A44444444-4444-4444-8444-444444444444"
	short := mutate(t, line, "provider-instance:claudeAgent:", "")
	for name, bad := range map[string]string{
		"escape":      mutate(t, line, encoded, encoded+"%1b"),
		"space":       mutate(t, line, encoded, encoded+"%20x"),
		"too long":    mutate(t, line, encoded, strings.Repeat("a", 513)),
		"empty":       mutate(t, line, encoded, ""),
		"segments":    short,
		"placeholder": fixture(t, "claude-resume"),
	} {
		t.Run("slug "+name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "events.thread-sample-slug.log", bad)
			want(t, Read(dir), 1)
		})
	}
	t.Run("uuid file naming another thread", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "events."+uuidThread+".log", line)
		want(t, Read(dir), 1)
	})
	t.Run("uuid file with wrong segment count", func(t *testing.T) {
		dir := t.TempDir()
		write(t, dir, "events."+uuidThread+".log", short)
		want(t, Read(dir), 0, uuidThread)
	})
}

func TestReadIgnoresOtherProvidersProtocolsAndStages(t *testing.T) {
	line := fixture(t, "claude-sessionId")
	dir := t.TempDir()
	write(t, dir, "events."+uuidThread+".log", strings.Join([]string{
		mutate(t, line, `"provider":"claudeAgent"`, `"provider":"other"`),
		mutate(t, line, `"protocol":"claude-agent-sdk.query"`, `"protocol":"other"`),
		mutate(t, line, `"kind":"protocol"`, `"kind":"stderr"`),
		mutate(t, line, `"direction":"outgoing"`, `"direction":"incoming"`),
		mutate(t, line, `"stage":"decoded","payload":{`, `"stage":"raw","payload":"query.open","rest":{`),
		mutate(t, line, `"type":"query.open","options":{`, `"type":"other","note":"query.open","options":[],"rest":{`),
	}, ""))
	want(t, Read(dir), 0)
	write(t, dir, "events."+other+".log", line)
	want(t, Read(dir), 0, other)
}

func TestReadCountsAmbiguousSessionIdentifiers(t *testing.T) {
	line := fixture(t, "claude-sessionId")
	key := `"sessionId":"` + session + `"`
	start := strings.Index(line, ": {")
	for name, bad := range map[string]string{
		"both":      mutate(t, line, key, key+`,"resume":"`+session+`"`),
		"neither":   mutate(t, line, key, ""),
		"path":      mutate(t, line, session, "/private/path"),
		"broken":    line[:len(line)-5] + "\n",
		"no prefix": line[start+2:],
		"bad time":  "[yesterday] NTIVE" + line[start:],
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "events."+uuidThread+".log", bad)
			want(t, Read(dir), 1)
		})
	}
}

func TestReadFollowsRotations(t *testing.T) {
	line := fixture(t, "claude-sessionId")
	dir := t.TempDir()
	write(t, dir, "events."+uuidThread+".log.1", line)
	for _, name := range []string{"events." + other + ".log.backup", "events." + other + ".log.0", "events._global.log", "events._global.log.1", other + ".log"} {
		write(t, dir, name, line+"query.open not json\n")
	}
	want(t, Read(dir), 0, uuidThread)
}

func TestReadSkipsPartialLastLine(t *testing.T) {
	line := fixture(t, "claude-sessionId")
	dir := t.TempDir()
	name := "events." + uuidThread + ".log"
	write(t, dir, name, strings.TrimSuffix(line, "\n"))
	want(t, Read(dir), 0)
	write(t, dir, name, line)
	want(t, Read(dir), 0, uuidThread)
}

func TestReadContinuesPastVeryLongLines(t *testing.T) {
	line := fixture(t, "claude-sessionId")
	dir := t.TempDir()
	filler := strings.Repeat("x", 200<<10) + "\n" + "query.open" + strings.Repeat("x", 2<<20) + "\n"
	write(t, dir, "events."+uuidThread+".log", filler+line)
	want(t, Read(dir), 0, uuidThread)
}

func TestReadKeepsLatestEvidenceAndManyToMany(t *testing.T) {
	start := fixture(t, "claude-sessionId") // 2026-11-13
	resume := fixture(t, "claude-resume")   // 2026-11-23
	dir := t.TempDir()
	// The newer open is read first, so order in the file must not decide.
	write(t, dir, "events."+uuidThread+".log", resume+start+mutate(t, start, session, other))
	write(t, dir, "events."+other+".log", start)
	got := Read(dir)
	// Newest first, then thread id, then session id.
	want(t, got, 0, uuidThread, uuidThread, other)
	if got.Links[0].Evidence != "resume" || got.Links[0].SessionID != session {
		t.Fatalf("latest open not kept: %+v", got.Links[0])
	}
	if got.Links[1].SessionID != other || got.Links[2].SessionID != session {
		t.Fatalf("pairs %+v", got.Links)
	}
}

func TestReadMissingDirectoryIsEmpty(t *testing.T) {
	got := Read(filepath.Join(t.TempDir(), "absent"))
	if got.Links == nil || len(got.Links) != 0 || got.SkippedRecords != 0 {
		t.Fatalf("%#v", got)
	}
}

func TestReadSkipsSymlinks(t *testing.T) {
	line := fixture(t, "claude-sessionId")
	dir, outside := t.TempDir(), t.TempDir()
	write(t, outside, "target", line)
	if err := os.Symlink(filepath.Join(outside, "target"), filepath.Join(dir, "events."+other+".log")); err != nil {
		t.Fatal(err)
	}
	write(t, dir, "events."+uuidThread+".log", line)
	want(t, Read(dir), 0, uuidThread)
}
