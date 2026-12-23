package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
	"agentfirehose/internal/testsupport/capturehistory"
)

func testGET(t *testing.T, rawURL string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req)
}

func testPOST(t *testing.T, rawURL, contentType string, body io.Reader) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rawURL, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return http.DefaultClient.Do(req)
}

func testConfig(t *testing.T) config.Config {
	t.Helper()
	return config.Config{
		SpoolDir:    filepath.Join(t.TempDir(), "spool"),
		PrivacyMode: "balanced",
	}
}

func testServer(t *testing.T, cfg config.Config) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(New(testEngine(t, cfg), cfg, t.TempDir(), "test-version").Handler())
	t.Cleanup(ts.Close)
	return ts
}

func testEngine(t *testing.T, cfg config.Config, sources ...capture.Source) *capture.Engine {
	t.Helper()
	policy, err := privacy.ParseMode(cfg.PrivacyMode)
	if err != nil {
		policy = privacy.ModeBalanced
	}
	engine, err := capture.New(capture.Options{SpoolDir: cfg.SpoolDir, Policy: policy, Sources: sources})
	if err != nil {
		t.Fatalf("capture.New: %v", err)
	}
	return engine
}

func mkEvent(i int, ts time.Time) event.Event {
	return event.Event{
		ID:       fmt.Sprintf("ev-%d", i),
		Time:     ts,
		Source:   "generic",
		Category: event.CategoryMeta,
		Summary:  fmt.Sprintf("event %d", i),
	}
}

// Desktop-shell webviews call the API from tauri://localhost (and the vite
// dev server); those origins get CORS access. Arbitrary web origins must
// not — a random website may not read the local event feed.
func TestCORSAllowsDesktopShellOnly(t *testing.T) {
	ts := testServer(t, testConfig(t))

	for _, origin := range []string{"tauri://localhost", "http://tauri.localhost", "http://localhost:1420"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/health", nil)
		req.Header.Set("Origin", origin)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /health: %v", err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
			t.Errorf("origin %s: ACAO = %q, want echoed origin", origin, got)
		}
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("disallowed origin got ACAO %q, want none", got)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("disallowed origin status = %d, want 403", resp.StatusCode)
	}
}

func TestCORSPreflight(t *testing.T) {
	ts := testServer(t, testConfig(t))
	req, _ := http.NewRequest(http.MethodOptions, ts.URL+"/config", nil)
	req.Header.Set("Origin", "tauri://localhost")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "content-type")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS /config: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("preflight status = %d, want 204", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(got, "POST") {
		t.Errorf("allow-methods = %q, want POST included", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Headers"); !strings.Contains(strings.ToLower(got), "content-type") {
		t.Errorf("allow-headers = %q, want content-type included", got)
	}
}

func TestServeRejectsNonLoopbackAddresses(t *testing.T) {
	cfg := testConfig(t)
	s := New(testEngine(t, cfg), cfg, t.TempDir(), "test-version")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for _, addr := range []string{"0.0.0.0:0", "[::]:0", ":0", "192.0.2.10:4517"} {
		if _, _, err := s.Serve(ctx, addr); err == nil {
			t.Errorf("Serve(%q) succeeded, want a loopback-only error", addr)
		}
	}
}

func TestHealth(t *testing.T) {
	ts := testServer(t, testConfig(t))
	resp, err := testGET(t, ts.URL+"/health")
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body struct {
		Status        string `json:"status"`
		Version       string `json:"version"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Status != "ok" || body.Version != "test-version" || body.SchemaVersion != event.CurrentSchemaVersion {
		t.Errorf("health = %+v", body)
	}
}

func TestConfigEndpoint(t *testing.T) {
	cfg := testConfig(t)
	ts := testServer(t, cfg)
	resp, err := testGET(t, ts.URL+"/config")
	if err != nil {
		t.Fatalf("GET /config: %v", err)
	}
	defer resp.Body.Close()
	var got config.Config
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.SpoolDir != cfg.SpoolDir || got.PrivacyMode != cfg.PrivacyMode {
		t.Errorf("config = %+v, want %+v", got, cfg)
	}
}

func TestConfigUpdateEndpoint(t *testing.T) {
	cfg := testConfig(t)
	home := t.TempDir()
	engine := testEngine(t, cfg)
	ts := httptest.NewServer(New(engine, cfg, home, "test-version").Handler())
	t.Cleanup(ts.Close)

	resp, err := testPOST(t, ts.URL+"/config", "application/json", strings.NewReader(`{"privacy_mode":"minimal"}`))
	if err != nil {
		t.Fatalf("POST /config: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	// live: GET /config reflects the new mode immediately
	get, err := testGET(t, ts.URL+"/config")
	if err != nil {
		t.Fatalf("GET /config: %v", err)
	}
	defer get.Body.Close()
	var live config.Config
	if err := json.NewDecoder(get.Body).Decode(&live); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if live.PrivacyMode != "minimal" {
		t.Errorf("live privacy = %q, want minimal", live.PrivacyMode)
	}

	// persisted: config.json under the daemon's home carries the change
	saved, err := config.Load(home)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if saved.PrivacyMode != "minimal" {
		t.Errorf("saved privacy = %q, want minimal", saved.PrivacyMode)
	}
	if saved.SpoolDir != cfg.SpoolDir {
		t.Errorf("saved spool dir = %q, want %q", saved.SpoolDir, cfg.SpoolDir)
	}

	emit, err := testPOST(t, ts.URL+"/events", "application/x-ndjson", strings.NewReader(
		`{"time":"2026-08-17T12:00:00Z","source":"generic","category":"meta","payload":{"secret":"value"}}`+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	emit.Body.Close()
	history, err := engine.Recent(1)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	if _, ok := history[0].Payload["secret"].(map[string]any); !ok {
		t.Fatalf("engine did not apply live policy update: %+v", history[0].Payload)
	}
}

func TestConfigUpdateRestartRequiredFields(t *testing.T) {
	cfg := testConfig(t)
	home := t.TempDir()
	ts := httptest.NewServer(New(testEngine(t, cfg), cfg, home, "test-version").Handler())
	t.Cleanup(ts.Close)

	newSpool := filepath.Join(home, "elsewhere")
	resp, err := testPOST(t, ts.URL+"/config", "application/json",
		strings.NewReader(`{"spool_dir":"`+newSpool+`"}`))
	if err != nil {
		t.Fatalf("POST /config: %v", err)
	}
	defer resp.Body.Close()
	var got struct {
		RestartRequired []string `json:"restart_required"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.RestartRequired) != 1 || got.RestartRequired[0] != "spool_dir" {
		t.Errorf("restart_required = %v, want [spool_dir]", got.RestartRequired)
	}
	// runtime keeps the old spool dir; disk carries the new one
	get, err := testGET(t, ts.URL+"/config")
	if err != nil {
		t.Fatalf("GET /config: %v", err)
	}
	defer get.Body.Close()
	var live config.Config
	json.NewDecoder(get.Body).Decode(&live)
	if live.SpoolDir != cfg.SpoolDir {
		t.Errorf("runtime spool dir changed without restart: %q", live.SpoolDir)
	}
	saved, _ := config.Load(home)
	if saved.SpoolDir != newSpool {
		t.Errorf("saved spool dir = %q, want %q", saved.SpoolDir, newSpool)
	}
}

func TestConfigUpdateRejectsBadMode(t *testing.T) {
	ts := testServer(t, testConfig(t))
	resp, err := testPOST(t, ts.URL+"/config", "application/json", strings.NewReader(`{"privacy_mode":"everything"}`))
	if err != nil {
		t.Fatalf("POST /config: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestConcurrentConfigUpdatesKeepPersistedAndActivePolicyOrdered(t *testing.T) {
	cfg := testConfig(t)
	home := t.TempDir()
	engine := testEngine(t, cfg)
	server := New(engine, cfg, home, "test-version")
	fullApplying := make(chan struct{})
	releaseFull := make(chan struct{})
	server.setPolicy = func(mode privacy.Mode) {
		if mode == privacy.ModeFull {
			close(fullApplying)
			<-releaseFull
		}
		engine.SetPolicy(mode)
	}
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)

	type result struct {
		resp *http.Response
		err  error
	}
	postMode := func(mode string) <-chan result {
		done := make(chan result, 1)
		go func() {
			resp, err := testPOST(t, ts.URL+"/config", "application/json",
				strings.NewReader(`{"privacy_mode":"`+mode+`"}`))
			done <- result{resp: resp, err: err}
		}()
		return done
	}
	fullDone := postMode("full")
	select {
	case <-fullApplying:
	case <-time.After(time.Second):
		t.Fatal("full update never reached policy activation")
	}
	minimalDone := postMode("minimal")
	select {
	case got := <-minimalDone:
		if got.resp != nil {
			got.resp.Body.Close()
		}
		close(releaseFull)
		<-fullDone
		t.Fatal("second config update overtook policy activation")
	case <-time.After(50 * time.Millisecond):
	}
	close(releaseFull)
	for _, done := range []<-chan result{fullDone, minimalDone} {
		got := <-done
		if got.err != nil {
			t.Fatal(got.err)
		}
		got.resp.Body.Close()
	}
	saved, err := config.Load(home)
	if err != nil || saved.PrivacyMode != "minimal" {
		t.Fatalf("saved policy = %q, %v", saved.PrivacyMode, err)
	}
	if _, err := engine.Admit(context.Background(), event.Event{
		Time: time.Now(), Source: "generic", Category: event.CategoryMeta,
		Payload: map[string]any{"secret": "value"},
	}); err != nil {
		t.Fatal(err)
	}
	history, err := engine.Recent(1)
	if err != nil || len(history) != 1 {
		t.Fatalf("history = %+v, %v", history, err)
	}
	if _, protected := history[0].Payload["secret"].(map[string]any); !protected {
		t.Fatalf("active policy diverged from persisted minimal mode: %+v", history[0].Payload)
	}
}

func TestIngestEndpointReportsOversizedSubstitutions(t *testing.T) {
	cfg := testConfig(t)
	cfg.PrivacyMode = "full"
	ts := testServer(t, cfg)
	// Both the raw and parsed strings expand when encoded into the spool.
	body := "{\"before\":true}\r\n\r\nnot json\n" +
		`{"body":"` + strings.Repeat("<", 750000) + `"}` + "\n" + `{"after":true}`
	resp, err := testPOST(t, ts.URL+"/events", "application/x-ndjson", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got struct {
		Ingested         int    `json:"ingested"`
		Substituted      int    `json:"substituted"`
		SubstitutedLines []int  `json:"substituted_lines"`
		Error            string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusRequestEntityTooLarge ||
		got.Ingested != 2 || got.Substituted != 1 || len(got.SubstitutedLines) != 1 || got.SubstitutedLines[0] != 4 || !strings.Contains(got.Error, "8 MiB") {
		t.Fatalf("want two ingested events and a substitution on input line 4, got %d %v, %v", resp.StatusCode, got, err)
	}
	events, err := capturehistory.Recent(cfg.SpoolDir, 10)
	if err != nil || len(events) != 3 || events[0].Payload["before"] != true || events[1].Name != "capture.oversized_record" || events[2].Payload["after"] != true {
		t.Fatalf("want records on both sides of the warning, got %d events, %v", len(events), err)
	}
}

func TestIngestEndpoint(t *testing.T) {
	cfg := testConfig(t)
	ts := testServer(t, cfg)
	body := `{"time":"2026-07-02T10:00:00Z","source":"my-tool","category":"shell","summary":"ran make"}` + "\n" +
		`{"custom":"thing"}` + "\n"
	resp, err := testPOST(t, ts.URL+"/events", "application/x-ndjson", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var got struct {
		Ingested int `json:"ingested"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Ingested != 2 {
		t.Errorf("ingested = %d, want 2", got.Ingested)
	}
	evs, _ := capturehistory.Recent(cfg.SpoolDir, 10)
	if len(evs) != 2 {
		t.Fatalf("spool has %d events, want 2", len(evs))
	}
}

func TestEmitCompletesAdmissionAfterRequestCancellation(t *testing.T) {
	cfg := testConfig(t)
	engine := testEngine(t, cfg)
	server := New(engine, cfg, t.TempDir(), "test-version")
	reader, writer := io.Pipe()
	requestCtx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://127.0.0.1/emit?source=generic", reader)
	if err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		server.Handler().ServeHTTP(recorder, req)
		close(done)
	}()
	if _, err := io.WriteString(writer,
		`{"time":"2026-08-17T12:00:00Z","source":"generic","category":"meta","summary":"survives shutdown"}`,
	); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("emit did not finish after request cancellation")
	}
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	history, err := engine.Recent(1)
	if err != nil || len(history) != 1 || history[0].Summary != "survives shutdown" {
		t.Fatalf("history = %+v, %v", history, err)
	}
}

func TestEmitPersistenceFailureIsServiceUnavailable(t *testing.T) {
	root := t.TempDir()
	spoolDir := filepath.Join(root, "spool")
	cfg := testConfig(t)
	cfg.SpoolDir = spoolDir
	engine := testEngine(t, cfg)
	if err := os.WriteFile(spoolDir, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(New(engine, cfg, t.TempDir(), "test-version").Handler())
	t.Cleanup(ts.Close)
	resp, err := testPOST(t, ts.URL+"/emit?source=generic", "application/json",
		strings.NewReader(`{"category":"meta","summary":"cannot persist"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

func TestIngestAppliesPrivacyMode(t *testing.T) {
	cfg := testConfig(t)
	cfg.PrivacyMode = "minimal"
	ts := testServer(t, cfg)
	body := `{"time":"2026-07-02T10:00:00Z","source":"my-tool","category":"shell","summary":"x","payload":{"secret":"hunter2"}}` + "\n"
	resp, err := testPOST(t, ts.URL+"/events", "application/x-ndjson", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST /events: %v", err)
	}
	resp.Body.Close()
	evs, _ := capturehistory.Recent(cfg.SpoolDir, 10)
	if len(evs) != 1 {
		t.Fatalf("spool has %d events, want 1", len(evs))
	}
	if _, isMap := evs[0].Payload["secret"].(map[string]any); !isMap {
		t.Errorf("minimal mode must digest payload values, got %+v", evs[0].Payload["secret"])
	}
}

func TestEmitEndpointNormalizesRawPayload(t *testing.T) {
	cfg := testConfig(t)
	ts := testServer(t, cfg)
	payload := `{"hook_event_name":"UserPromptSubmit","session_id":"s1","cwd":"/repo","prompt":"hello"}`
	resp, err := testPOST(t, ts.URL+"/emit?source=claude-code", "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatalf("POST /emit: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}
	evs, _ := capturehistory.Recent(cfg.SpoolDir, 10)
	if len(evs) != 1 || evs[0].Source != "claude-code" || evs[0].Category != event.CategoryPrompt {
		t.Fatalf("emit not normalized: %+v", evs)
	}
}

func TestEmitEndpointBadPayload(t *testing.T) {
	ts := testServer(t, testConfig(t))
	resp, err := testPOST(t, ts.URL+"/emit?source=generic", "application/json", strings.NewReader("not json"))
	if err != nil {
		t.Fatalf("POST /emit: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestRecentEvents(t *testing.T) {
	cfg := testConfig(t)
	w := capturehistory.NewAdmitter(cfg.SpoolDir)
	base := time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)
	for i := range 3 {
		if _, err := w.Append(mkEvent(i, base.Add(time.Duration(i)*time.Second))); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	ts := testServer(t, cfg)
	resp, err := testGET(t, ts.URL+"/events?limit=2")
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	defer resp.Body.Close()
	var evs []event.Event
	if err := json.NewDecoder(resp.Body).Decode(&evs); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(evs) != 2 || evs[0].ID != "ev-1" || evs[1].ID != "ev-2" {
		t.Fatalf("recent events wrong: %+v", evs)
	}
}

func TestRecentEventsBadLimit(t *testing.T) {
	ts := testServer(t, testConfig(t))
	resp, err := testGET(t, ts.URL+"/events?limit=bogus")
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", resp.StatusCode)
	}
}

func TestRecentEventsClampsMaxLimit(t *testing.T) {
	cfg := testConfig(t)
	w := capturehistory.NewAdmitter(cfg.SpoolDir)
	base := time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)
	if _, err := w.Append(mkEvent(0, base)); err != nil {
		t.Fatal(err)
	}
	ts := testServer(t, cfg)
	resp, err := testGET(t, fmt.Sprintf("%s/events?limit=%d", ts.URL, maxRecentLimit+1))
	if err != nil {
		t.Fatalf("GET /events: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200 (oversized limit clamped)", resp.StatusCode)
	}
	var evs []event.Event
	if err := json.NewDecoder(resp.Body).Decode(&evs); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(evs) != 1 || evs[0].ID != "ev-0" {
		t.Fatalf("clamped recent = %+v", evs)
	}
}
