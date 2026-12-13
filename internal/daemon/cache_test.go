package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/event"
)

func TestSnapshotEndpointsSupportETagAnd304(t *testing.T) {
	cfg := testConfig(t)
	engine := testEngine(t, cfg)
	srv := New(engine, cfg, t.TempDir(), "test-version")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	endpoints := []string{
		"/attention",
		"/sessions",
		"/errors",
		"/artifacts/files",
		"/artifacts/file-sessions",
		"/worktrees",
	}

	// First request returns 200 with ETag; second with If-None-Match returns 304.
	etags := map[string]string{}
	for _, ep := range endpoints {
		resp, err := testGET(t, ts.URL+ep)
		if err != nil {
			t.Fatalf("GET %s: %v", ep, err)
		}
		etag := resp.Header.Get("ETag")
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", ep, resp.StatusCode)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("GET %s Cache-Control = %q, want no-store", ep, got)
		}
		if etag == "" {
			t.Fatalf("GET %s missing ETag header", ep)
		}
		etags[ep] = etag

		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+ep, nil)
		req.Header.Add("If-None-Match", `W/"other"`)
		req.Header.Add("If-None-Match", etag)
		resp2, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("conditional GET %s: %v", ep, err)
		}
		resp2.Body.Close()
		if resp2.StatusCode != http.StatusNotModified {
			t.Fatalf("conditional GET %s status = %d, want 304", ep, resp2.StatusCode)
		}
		if got := resp2.Header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("304 %s Cache-Control = %q, want no-store", ep, got)
		}
		if got := resp2.Header.Get("ETag"); got != etag {
			t.Fatalf("304 %s ETag = %q, want %q", ep, got, etag)
		}
	}

	// Admitting a new event bumps the projection generation and invalidates ETags.
	if _, err := engine.Admit(context.Background(), event.Event{
		ID:        "etag-ev-1",
		Time:      time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC),
		Source:    "claude-code",
		SessionID: "sess-etag",
		Category:  event.CategoryFile,
		Name:      "PostToolUse:Edit",
		Summary:   "edited main.go",
		Payload:   map[string]any{"file_path": "/repo/main.go"},
	}); err != nil {
		t.Fatal(err)
	}

	for _, ep := range endpoints {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+ep, nil)
		req.Header.Set("If-None-Match", etags[ep])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post-admit GET %s: %v", ep, err)
		}
		var raw json.RawMessage
		decodeErr := json.NewDecoder(resp.Body).Decode(&raw)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("post-admit GET %s status = %d, want 200", ep, resp.StatusCode)
		}
		if decodeErr != nil {
			t.Fatalf("post-admit GET %s invalid JSON: %v", ep, decodeErr)
		}
		if got := resp.Header.Get("ETag"); got == "" || got == etags[ep] {
			t.Fatalf("post-admit GET %s ETag = %q, want changed from %q", ep, got, etags[ep])
		}
	}
}

func TestCORSAllowsIfNoneMatchAndExposesETag(t *testing.T) {
	ts := testServer(t, testConfig(t))

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodOptions, ts.URL+"/attention", nil)
	req.Header.Set("Origin", "tauri://localhost")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "If-None-Match")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Headers"); got != "Content-Type, If-None-Match" {
		t.Fatalf("ACAH = %q, want 'Content-Type, If-None-Match'", got)
	}

	getReq, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts.URL+"/attention", nil)
	getReq.Header.Set("Origin", "tauri://localhost")
	getResp, err := http.DefaultClient.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	getResp.Body.Close()
	if got := getResp.Header.Get("Access-Control-Expose-Headers"); got != "ETag" {
		t.Fatalf("ACEH = %q, want 'ETag'", got)
	}

	evilReq, _ := http.NewRequestWithContext(t.Context(), http.MethodOptions, ts.URL+"/attention", nil)
	evilReq.Header.Set("Origin", "https://evil.example")
	evilReq.Header.Set("Access-Control-Request-Headers", "If-None-Match")
	evilResp, err := http.DefaultClient.Do(evilReq)
	if err != nil {
		t.Fatal(err)
	}
	evilResp.Body.Close()
	if evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("disallowed origin preflight status = %d, want 403", evilResp.StatusCode)
	}
	if evilResp.Header.Get("Access-Control-Allow-Headers") != "" || evilResp.Header.Get("Access-Control-Expose-Headers") != "" {
		t.Fatalf("disallowed origin leaked CORS headers")
	}
}

func TestWorktreesETagInvalidatesOnPrivacyChangeAndBootRestart(t *testing.T) {
	cfg := testConfig(t)
	home := t.TempDir()
	engine := testEngine(t, cfg)
	srv1 := New(engine, cfg, home, "test-version")
	ts1 := httptest.NewServer(srv1.Handler())
	t.Cleanup(ts1.Close)

	resp1, err := testGET(t, ts1.URL+"/worktrees")
	if err != nil {
		t.Fatal(err)
	}
	etag1 := resp1.Header.Get("ETag")
	resp1.Body.Close()

	// Switching privacy mode must change /worktrees ETag.
	patchResp, err := testPOST(t, ts1.URL+"/config", "application/json", strings.NewReader(`{"privacy_mode":"full"}`))
	if err != nil {
		t.Fatal(err)
	}
	patchResp.Body.Close()
	if patchResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /config status = %d, want 200", patchResp.StatusCode)
	}

	resp2, err := testGET(t, ts1.URL+"/worktrees")
	if err != nil {
		t.Fatal(err)
	}
	etag2 := resp2.Header.Get("ETag")
	resp2.Body.Close()
	if etag2 == etag1 {
		t.Fatalf("/worktrees ETag unchanged after privacy transition: %q", etag2)
	}

	// A restarted Server (new bootID) over the same engine must not match etag2.
	srv2 := New(engine, cfg, home, "test-version")
	ts2 := httptest.NewServer(srv2.Handler())
	t.Cleanup(ts2.Close)
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, ts2.URL+"/worktrees", nil)
	req.Header.Set("If-None-Match", etag2)
	resp3, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Fatalf("restarted server matched stale bootID ETag: status=%d, want 200", resp3.StatusCode)
	}
}

func TestIfNoneMatchSplitsOnlyOutsideQuotes(t *testing.T) {
	if ifNoneMatchMatches([]string{`"a,*,b"`}, `W/"live-etag"`) {
		t.Fatal(`quoted comma-wildcard "a,*,b" must not match wildcard *`)
	}
	if ifNoneMatchMatches([]string{`"a\", "x,*,y"`}, `W/"live-etag"`) {
		t.Fatal(`backslash in RFC 9110 entity-tag is not an escape and must not expose *`)
	}
	if !ifNoneMatchMatches([]string{`"a,*,b", *`}, `W/"live-etag"`) {
		t.Fatal(`unquoted wildcard after quoted tag must match`)
	}
	if !ifNoneMatchMatches([]string{`"x,y", W/"live-etag"`}, `W/"live-etag"`) {
		t.Fatal(`second ETag in comma-separated list must match`)
	}
}

func TestExportMidStreamErrorAbortsHTTPTransfer(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod unreadable file test requires non-root POSIX")
	}
	cfg := testConfig(t)
	engine := testEngine(t, cfg)
	// Admit a large event on day 1 (>4 KiB so net/http flushes headers/body) and day 2.
	large := strings.Repeat("x", 8192)
	if _, err := engine.Admit(context.Background(), event.Event{
		ID:       "exp-day1",
		Time:     time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Source:   "generic",
		Category: event.CategoryMeta,
		Summary:  large,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.Admit(context.Background(), event.Event{
		ID:       "exp-day2",
		Time:     time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		Source:   "generic",
		Category: event.CategoryMeta,
		Summary:  "day2",
	}); err != nil {
		t.Fatal(err)
	}
	day2 := filepath.Join(cfg.SpoolDir, "2026-12-02.ndjson")
	if err := os.Chmod(day2, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(day2, 0o600) })

	srv := New(engine, cfg, t.TempDir(), "test-version")
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	resp, err := http.Post(ts.URL+"/export", "application/json", nil)
	if err != nil {
		// Aborted before headers flushed is also a clean client error.
		return
	}
	defer resp.Body.Close()
	_, readErr := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusOK && readErr == nil {
		t.Fatal("partial export returned HTTP 200 with clean EOF instead of aborting transfer")
	}
}
