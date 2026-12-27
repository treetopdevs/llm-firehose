package t3links

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDesktopLookup(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "userdata", "logs", "provider")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(home, "userdata", "environment-id")
	if err := os.WriteFile(env, []byte(other+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(source, id, want string) {
		t.Helper()
		if got := Lookup(home, source, id); got != want {
			t.Fatalf("%s got %q want %q", source, got, want)
		}
	}
	write(t, dir, "events."+uuidThread+".log.1", fixture(t, "codex-turn-started"))
	url := "t3code://threads/" + other + "/"
	check("codex", session, url+uuidThread)
	check("codex", session[:8], "")
	check("claude-code", session, "")
	check("codex", other, "")
	write(t, dir, "events."+other+".log", fixture(t, "claude-sessionId"))
	check("claude-code", session, url+other)
	check("codex", session, url+uuidThread)
	write(t, dir, "events."+other+".log.2", fixture(t, "codex-turn-started"))
	check("codex", session, "")
	if err := os.WriteFile(env, []byte("../bad"), 0600); err != nil {
		t.Fatal(err)
	}
	check("claude-code", session, "")
}
