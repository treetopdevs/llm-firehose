package install

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/adapters/codex"
	"agentfirehose/internal/adapters/codexhook"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
)

// rolloutStart is the captured session_meta fixture, as the Codex tailer
// stores it, moved to at.
func rolloutStart(t *testing.T, id string, at time.Time) event.Event {
	t.Helper()
	data, err := os.ReadFile("../adapters/codex/testdata/rollout_current_sanitized.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := bytes.Cut(data, []byte("\n"))
	ev, err := codex.NewFileParser().ParseLine(line)
	if err != nil || ev == nil {
		t.Fatalf("parse session_meta: %v %v", ev, err)
	}
	ev.Transport = codex.DurableManifest.Transport
	ev.SessionID, ev.Time = id, at
	return *ev
}

// hookEvent is a captured hook payload fixture, as hook-forward stores it,
// moved to at.
func hookEvent(t *testing.T, fixture string, at time.Time) event.Event {
	t.Helper()
	raw, err := os.ReadFile("../adapters/codexhook/testdata/" + fixture)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := codexhook.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ev.Time = at
	return ev
}

func TestDoctorNoticesSilentCodexHooks(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	installed := ago(60 * 24 * time.Hour)

	for _, tc := range []struct {
		name      string
		installed time.Time
		events    []event.Event
		ok        bool
		detail    string // substring
	}{
		{"no codex activity", installed, nil, true, "configured in"},
		{"hooks arriving", installed, []event.Event{
			rolloutStart(t, "a", ago(3*time.Hour)), hookEvent(t, "session_start.json", ago(3*time.Hour)),
		}, true, "configured in"},
		{"a tool hook alone is a sign of life", installed, []event.Event{
			rolloutStart(t, "a", ago(3*time.Hour)), hookEvent(t, "post_tool_use.json", ago(time.Hour)),
		}, true, "configured in"},
		{"one session, no hooks", installed, []event.Event{rolloutStart(t, "a", ago(3*time.Hour))}, false, "1 Codex session started"},
		{"sessions across midnight, counted once each", installed, []event.Event{
			rolloutStart(t, "a", ago(20*time.Hour)), rolloutStart(t, "b", ago(3*time.Hour)), rolloutStart(t, "b", ago(3*time.Hour)),
		}, false, "2 Codex sessions started"},
		{"last hook is over a day old", installed, []event.Event{
			hookEvent(t, "session_start.json", ago(25*time.Hour)), rolloutStart(t, "a", ago(3*time.Hour)),
		}, false, "1 Codex session started"},
		{"session older than a day", installed, []event.Event{rolloutStart(t, "a", ago(25*time.Hour))}, true, "configured in"},
		{"session began before the hooks were installed", ago(time.Hour), []event.Event{rolloutStart(t, "a", ago(3*time.Hour))}, true, "configured in"},
		{"session only just began", installed, []event.Event{rolloutStart(t, "a", ago(10*time.Second))}, true, "configured in"},
	} {
		for _, mode := range []privacy.Mode{privacy.ModeFull, privacy.ModeBalanced, privacy.ModeMinimal} {
			t.Run(tc.name+"/"+string(mode), func(t *testing.T) {
				home := t.TempDir()
				bin := filepath.Join(home, "firehose")
				if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := InstallCodex(home, bin); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(filepath.Join(home, ".codex", "hooks.json"), tc.installed, tc.installed); err != nil {
					t.Fatal(err)
				}
				cfg := config.Config{SpoolDir: filepath.Join(home, "spool"), PrivacyMode: string(mode)}
				if err := os.MkdirAll(cfg.SpoolDir, 0o700); err != nil {
					t.Fatal(err)
				}
				for _, ev := range tc.events {
					line, err := json.Marshal(privacy.Redact(ev, mode))
					if err != nil {
						t.Fatal(err)
					}
					f, err := os.OpenFile(filepath.Join(cfg.SpoolDir, ev.Time.Format("2006-01-02")+".ndjson"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := f.Write(append(line, '\n')); err != nil {
						t.Fatal(err)
					}
					f.Close()
				}

				c := codexHooksCheck(cfg, home, now)
				if c.OK != tc.ok || !strings.Contains(c.Detail, tc.detail) {
					t.Fatalf("got ok=%v %q, want ok=%v containing %q", c.OK, c.Detail, tc.ok, tc.detail)
				}
				if !c.OK && !strings.Contains(c.Detail, "/hooks") {
					t.Errorf("a silent hook must say where to look: %q", c.Detail)
				}
			})
		}
	}
}

func TestDoctorStillReportsMissingCodexHooks(t *testing.T) {
	home := t.TempDir()
	c := codexHooksCheck(config.Config{SpoolDir: filepath.Join(home, "spool")}, home, time.Now())
	if c.OK || c.Detail != "run: firehose install codex" {
		t.Fatalf("got %+v", c)
	}
}
