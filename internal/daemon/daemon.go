// Package daemon exposes the capture engine over a local HTTP API so clients
// (TUI, desktop shell, CLI) read and write events through one boundary
// instead of touching spool files directly.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentfirehose/internal/adapters/generic"
	"agentfirehose/internal/adapters/push"
	"agentfirehose/internal/capture"
	"agentfirehose/internal/config"
	"agentfirehose/internal/event"
	"agentfirehose/internal/privacy"
	"agentfirehose/internal/workspacegraph"
)

const (
	defaultRecentLimit = 500
	maxRecentLimit     = 10000
)

// Server adapts an injected capture engine to the local API.
type Server struct {
	graph           graphHost
	worktrees       worktreeStates
	graphResponseMu sync.RWMutex
	mu              sync.RWMutex // guards cfg
	cfg             config.Config
	home            string
	version         string
	bootID          string
	engine          *capture.Engine
	forwarder       *otelForwarder
	snapshotCache   responseCache
	setPolicy       func(privacy.Mode)
	shutdown        chan struct{}
	shutdownOnce    sync.Once

	// Environ is the process environment consulted by install handlers;
	// injectable for tests so host telemetry variables cannot leak in.
	Environ []string
}

func New(engine *capture.Engine, cfg config.Config, home, version string) *Server {
	server := &Server{
		graph:     graphHost{service: workspacegraph.New(engine.Policy())},
		cfg:       cfg,
		home:      home,
		version:   version,
		bootID:    event.NewID()[:8],
		engine:    engine,
		setPolicy: engine.SetPolicy,
		shutdown:  make(chan struct{}),
		Environ:   os.Environ(),
	}
	server.forwarder = newOTelForwarder(home, func() string {
		if addr := server.config().DaemonAddr; addr != "" {
			return addr
		}
		return config.DefaultDaemonAddr
	}, server.shutdown, server.warnForwardFailure)
	server.loadGraphRoots()
	server.loadWorktreeStates()
	return server
}

// allowedOrigins are the browser origins that may read the local API: the
// Tauri desktop shell and its vite dev server. Arbitrary web origins are
// deliberately excluded — a random website must not read the event feed.
var allowedOrigins = map[string]bool{
	"tauri://localhost":       true, // tauri webview (macOS/Linux)
	"http://tauri.localhost":  true, // tauri webview (Windows)
	"https://tauri.localhost": true,
	"http://localhost:1420":   true, // vite dev server (tauri dev)
}

// cors echoes the Origin header for allowlisted origins and answers their
// preflights. Non-browser clients (no Origin header) are untouched.
func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && !allowedOrigins[origin] {
			http.Error(w, "browser origin is not allowed", http.StatusForbidden)
			return
		}
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "ETag")
			w.Header().Set("Vary", "Origin")
			if r.Method == http.MethodOptions {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, If-None-Match")
				w.Header().Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// localHost reports whether a request's Host names this machine: "localhost"
// or a loopback IP literal, with or without a port.
func localHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	if strings.EqualFold(strings.TrimSuffix(host, "."), "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// requireLocalHost rejects requests addressed to any other hostname. The
// Origin check cannot do this alone: a page whose hostname is rebound to
// 127.0.0.1 is same-origin with the daemon, so browsers send no Origin.
func requireLocalHost(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !localHost(r.Host) {
			http.Error(w, "request host is not local", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Handler returns the daemon's HTTP API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /workspace-graph/repos", s.graphResponse(s.handleGraphRepos))
	mux.HandleFunc("POST /workspace-graph/repos", s.graphResponse(s.handleGraphRegister))
	mux.HandleFunc("GET /workspace-graph", s.graphResponse(s.handleGraph))
	mux.HandleFunc("GET /workspace-graph/compare", s.graphResponse(s.handleGraphCompare))
	mux.HandleFunc("GET /workspace-graph/timeline", s.graphResponse(s.handleGraphTimeline))
	mux.HandleFunc("GET /workspace-graph/activity", s.graphResponse(s.handleGraphActivity))
	mux.HandleFunc("GET /worktrees", s.graphResponse(s.handleWorktrees))
	mux.HandleFunc("GET /worktrees/{id}", s.graphResponse(s.handleWorktreeByID))
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /config", s.handleConfig)
	mux.HandleFunc("POST /config", s.handleConfigUpdate)
	mux.HandleFunc("GET /events", s.handleRecent)
	mux.HandleFunc("GET /events/stream", s.handleStream)
	mux.HandleFunc("POST /events", s.handleIngest)
	mux.HandleFunc("POST /emit", s.handleEmit)
	mux.HandleFunc("POST /v1/logs", s.handleOTLPLogs)
	mux.HandleFunc("POST /v1/metrics", s.handleOTLPMetrics)
	mux.HandleFunc("GET /attention", s.handleAttention)
	mux.HandleFunc("GET /attention/event", s.handleEventByID)
	mux.HandleFunc("GET /sessions", s.handleSessions)
	mux.HandleFunc("GET /sessions/{id}", s.handleSessionByID)
	mux.HandleFunc("GET /sessions/{id}/autopsy", s.handleAutopsy)
	mux.HandleFunc("GET /errors", s.handleErrors)
	mux.HandleFunc("GET /errors/sessions", s.handleErrorSessions)
	mux.HandleFunc("GET /traces/{id}", s.handleTraceByID)
	mux.HandleFunc("GET /artifacts/files", s.handleArtifactFiles)
	mux.HandleFunc("GET /artifacts/file-sessions", s.handleFileSessions)
	mux.HandleFunc("GET /doctor", s.handleDoctor)
	mux.HandleFunc("POST /install/{adapter}", s.handleInstall)
	mux.HandleFunc("POST /export", s.handleExport)
	return requireLocalHost(cors(mux))
}

// Serve listens on addr and serves the API until ctx is canceled. It returns
// the bound address (useful with ":0"), and a channel that yields the serve
// error (nil on clean shutdown). Open event streams are closed on shutdown so
// the daemon can always restart independently of its clients.
func (s *Server) Serve(ctx context.Context, addr string) (string, <-chan error, error) {
	if err := validateLoopbackAddr(addr); err != nil {
		return "", nil, err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr)
	if err != nil {
		return "", nil, err
	}
	tcpAddr, ok := l.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.IP == nil || !tcpAddr.IP.IsLoopback() {
		_ = l.Close()
		return "", nil, fmt.Errorf("daemon address %q resolved outside loopback", addr)
	}
	srv := &http.Server{
		Handler:           s.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		// WriteTimeout intentionally unset: SSE /events/stream is long-lived.
	}
	bgCtx, bgCancel := context.WithCancel(ctx)
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		bgCancel()
		s.closeStreams()
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
	}()
	var bgWG sync.WaitGroup
	bgWG.Add(2)
	go func() {
		defer bgWG.Done()
		s.runGraphDiscovery(bgCtx)
	}()
	go func() {
		defer bgWG.Done()
		s.runGraphChanges(bgCtx)
	}()
	done := make(chan error, 1)
	go func() {
		defer s.closeStreams()
		err := srv.Serve(l)
		bgCancel()
		if errors.Is(err, http.ErrServerClosed) {
			<-shutdownDone
			err = nil
		}
		bgWG.Wait()
		done <- err
	}()
	return l.Addr().String(), done, nil
}

func (s *Server) closeStreams() {
	s.shutdownOnce.Do(func() { close(s.shutdown) })
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("daemon address %q: %w", addr, err)
	}
	if host == "localhost" {
		// The actual listener address is checked again after bind, so a
		// nonstandard hosts-file mapping is still rejected without DNS here.
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("daemon address %q must use localhost or a loopback IP", addr)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"status":         "ok",
		"version":        s.version,
		"schema_version": event.CurrentSchemaVersion,
	})
}

// config returns a snapshot of the effective runtime configuration.
func (s *Server) config() config.Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.config())
}

// handleConfigUpdate persists a partial config update. Only privacy_mode is
// applied to the running engine; other fields take effect on restart.
func (s *Server) handleConfigUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxOTLPBodyBytes)
	var patch config.Config
	if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if patch.PrivacyMode != "" {
		if _, err := privacy.ParseMode(patch.PrivacyMode); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	}

	s.graphResponseMu.Lock()
	defer s.graphResponseMu.Unlock()
	s.mu.Lock()
	merged := s.cfg
	var restart []string
	if patch.PrivacyMode != "" {
		merged.PrivacyMode = patch.PrivacyMode
	}
	if patch.SpoolDir != "" && patch.SpoolDir != merged.SpoolDir {
		merged.SpoolDir = patch.SpoolDir
		restart = append(restart, "spool_dir")
	}
	if patch.CodexDir != "" && patch.CodexDir != merged.CodexDir {
		merged.CodexDir = patch.CodexDir
		restart = append(restart, "codex_sessions_dir")
	}
	if patch.DaemonAddr != "" && patch.DaemonAddr != merged.DaemonAddr {
		merged.DaemonAddr = patch.DaemonAddr
		restart = append(restart, "daemon_addr")
	}
	if err := config.Save(s.home, merged); err != nil {
		s.mu.Unlock()
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.cfg.PrivacyMode = merged.PrivacyMode
	if patch.PrivacyMode != "" {
		mode, _ := privacy.ParseMode(patch.PrivacyMode)
		s.setPolicy(mode)
		s.graph.service.SetPrivacy(mode)
		s.graph.mu.Lock()
		s.graph.lastRefreshSig = nil
		s.graph.mu.Unlock()
	}
	s.mu.Unlock()

	if restart == nil {
		restart = []string{}
	}
	writeJSON(w, map[string]any{"config": merged, "restart_required": restart})
}

func (s *Server) handleRecent(w http.ResponseWriter, r *http.Request) {
	limit := defaultRecentLimit
	if q := r.URL.Query().Get("limit"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n <= 0 {
			http.Error(w, "limit must be a positive integer", http.StatusBadRequest)
			return
		}
		limit = n
	}
	if limit > maxRecentLimit {
		limit = maxRecentLimit
	}
	evs, err := s.engine.Recent(limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if evs == nil {
		evs = []event.Event{}
	}
	writeJSON(w, evs)
}

func (s *Server) handleIngest(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxOTLPBodyBytes)
	scanner := bufio.NewScanner(r.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	var n, lineNumber int
	var substitutedLines []int
	for scanner.Scan() {
		lineNumber++ // Physical NDJSON lines, including blanks and invalid input.
		if len(scanner.Bytes()) == 0 {
			continue
		}
		observation, err := generic.Parse(scanner.Bytes())
		if err != nil {
			continue
		}
		result, err := s.engine.AdmitWithResult(context.WithoutCancel(r.Context()), observation)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if result.Substituted {
			substitutedLines = append(substitutedLines, lineNumber)
			continue
		}
		n++
	}
	if err := scanner.Err(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if len(substitutedLines) > 0 {
		// An older importer must see a failed request even if it ignores
		// the new counts. Other records in the batch have already committed.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		json.NewEncoder(w).Encode(map[string]any{
			"ingested":          n,
			"substituted":       len(substitutedLines),
			"substituted_lines": substitutedLines,
			"error":             "Incomplete import. Records exceeding 8 MiB were replaced with warnings. Correct and retry only the listed input lines.",
		})
		return
	}
	writeJSON(w, map[string]int{"ingested": n})
}

func (s *Server) handleEmit(w http.ResponseWriter, r *http.Request) {
	source := r.URL.Query().Get("source")
	if source == "" {
		source = "generic"
	}
	// `event` is an additive, optional parameter: sources whose payloads
	// carry no event-name field (antigravity) supply the native hook event
	// name here; every other source ignores it.
	eventName := r.URL.Query().Get("event")
	// `id` is additive too: the id the hook client will reuse if it gives up
	// on this request and writes locally. A malformed one is ignored, not
	// refused: the client treats a 4xx as final, which would lose the capture.
	id := r.URL.Query().Get("id")
	if !event.ValidID(id) {
		id = ""
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxOTLPBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	observation, err := push.ParseAs(source, eventName, id, raw)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if observation != nil {
		result, err := s.engine.AdmitWithResult(context.WithoutCancel(r.Context()), *observation)
		if err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if result.Substituted {
			w.Header().Set("Firehose-Substituted", "1")
			http.Error(w, "Record exceeded 8 MiB. Firehose stored a warning instead. Keep the original input.", http.StatusRequestEntityTooLarge)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
