package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"agentfirehose/internal/capture"
	"agentfirehose/internal/install"
)

// Session, FileArtifact and ErrorSignature are served straight from the derived index; the
// JSON shapes are part of the local API contract.
type (
	Session        = capture.Session
	FileArtifact   = capture.FileArtifact
	ErrorSignature = capture.ErrorSignature
)

func (s *Server) handleSessions(w http.ResponseWriter, r *http.Request) {
	s.serveCachedJSON(w, r, "sessions", s.projectionETag(), func() any {
		return s.engine.Sessions()
	})
}

// handleErrors serves derived Error Signature summaries, optionally limited to
// signatures that include one session (counts stay global).
func (s *Server) handleErrors(w http.ResponseWriter, r *http.Request) {
	session := r.URL.Query().Get("session")
	cacheKey := ""
	if session == "" {
		cacheKey = "errors"
	}
	s.serveCachedJSON(w, r, cacheKey, s.projectionETag(), func() any {
		return s.engine.ErrorSignatures(session)
	})
}

func (s *Server) handleSessionByID(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// Validate the view before touching the spool so a typo never scans.
	view := r.URL.Query().Get("view")
	if view != "" && view != "full" && view != "timeline" && view != "correlation" && view != "transcript" {
		http.Error(w, fmt.Sprintf("unknown view %q (want full, timeline, correlation or transcript)", view), http.StatusBadRequest)
		return
	}
	source := r.URL.Query().Get("source")
	if view == "transcript" && source == "" {
		http.Error(w, "transcript requires a source", http.StatusBadRequest)
		return
	}
	evs, err := s.engine.SessionContext(r.Context(), id)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(err, capture.ErrNotFound) {
			http.Error(w, fmt.Sprintf("no events for session %q", id), http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if view == "transcript" {
		writeJSON(w, capture.Transcript(evs, source))
		return
	}
	if view == "timeline" || view == "correlation" {
		for i := range evs {
			if view == "correlation" {
				evs[i] = capture.CorrelationView(evs[i])
			} else {
				evs[i] = capture.TimelineView(evs[i])
			}
		}
	}
	writeJSON(w, evs)
}

func (s *Server) handleTraceByID(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	evs, err := s.engine.TraceContext(r.Context(), id)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(err, capture.ErrNotFound) {
			http.Error(w, fmt.Sprintf("no events for trace %q", id), http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, evs)
}

func (s *Server) handleArtifactFiles(w http.ResponseWriter, r *http.Request) {
	s.serveCachedJSON(w, r, "artifacts/files", s.projectionETag(), func() any {
		return s.engine.Files()
	})
}

func (s *Server) handleDoctor(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, install.Doctor(s.config(), s.home))
}

// handleInstall wires an adapter the same way `firehose install` does, so
// desktop onboarding can drive installation through the API.
func (s *Server) handleInstall(w http.ResponseWriter, r *http.Request) {
	adapter := r.PathValue("adapter")
	var detail string
	bin, err := os.Executable()
	if err != nil {
		bin = "firehosed"
	}
	var opts struct {
		Replace bool `json:"replace"`
		Forward bool `json:"forward"`
	}
	if adapter == "claude-otel" {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&opts); err != nil && !errors.Is(err, io.EOF) {
			http.Error(w, "invalid install options: "+err.Error(), http.StatusBadRequest)
			return
		}
		if opts.Replace && opts.Forward {
			http.Error(w, "replace and forward are mutually exclusive", http.StatusBadRequest)
			return
		}
	}
	// Only claude-otel needs the daemon address; the other installers must not
	// wait on the config lock.
	var daemonAddr string
	if adapter == "claude-otel" {
		daemonAddr = s.config().DaemonAddr
	}
	out, err := install.Run(s.home, adapter, install.Options{
		Bin: bin, DaemonAddr: daemonAddr, Environ: s.Environ,
		Replace: opts.Replace, Forward: opts.Forward,
	})
	if err != nil {
		status := http.StatusInternalServerError
		msg := err.Error()
		switch {
		case errors.Is(err, install.ErrUnknownAdapter):
			status = http.StatusNotFound
			msg = fmt.Sprintf("unknown adapter %q (want antigravity, claude-code, claude-otel, codex, or opencode)", adapter)
		case errors.Is(err, install.ErrClaudeOTelConflict):
			status = http.StatusConflict
		}
		http.Error(w, msg, status)
		return
	}
	switch adapter {
	case "claude-code":
		detail = "hooks merged into ~/.claude/settings.json (backup: settings.json.bak); restart running Claude Code sessions"
	case "claude-otel":
		detail = "supplemental Claude OTLP/HTTP JSON enabled for the local daemon; restart running Claude Code sessions"
		if out.ForwardKept {
			detail += "; your existing collector keeps receiving telemetry through Firehose"
		}
		if out.Backup != "" {
			detail += " (backup: " + out.Backup + ")"
		}
	case "opencode":
		detail = "plugin written to " + out.Path + "; restart OpenCode to load it"
	case "codex":
		detail = "Codex hooks configured in ~/.codex/hooks.json (backup: hooks.json.bak); review and trust them in Codex /hooks, then start a fresh task"
	case "antigravity":
		detail = "Antigravity hooks merged into ~/.gemini/config/hooks.json (backup: hooks.json.bak); start a fresh agy conversation to pick them up"
	}
	writeJSON(w, map[string]any{"ok": true, "detail": detail})
}

type exportWriteTracker struct {
	http.ResponseWriter
	wrote bool
}

func (t *exportWriteTracker) Write(p []byte) (int, error) {
	if len(p) > 0 {
		t.wrote = true
	}
	return t.ResponseWriter.Write(p)
}

func (s *Server) handleExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Firehose-Export-Version", fmt.Sprint(capture.ExportVersion))
	tw := &exportWriteTracker{ResponseWriter: w}
	if _, err := s.engine.Export(tw); err != nil {
		if !tw.wrote {
			w.Header().Del("Content-Type")
			w.Header().Del("X-Firehose-Export-Version")
			http.Error(w, "could not export history", http.StatusInternalServerError)
			return
		}
		// Partial NDJSON records were already written; abort the HTTP transfer
		// so clients receive a transport error instead of a clean truncated 200.
		panic(http.ErrAbortHandler)
	}
}

func (s *Server) handleAttention(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.serveCachedJSON(w, r, "attention", s.projectionETag(), func() any {
		return s.engine.Attention()
	})
}

func (s *Server) handleEventByID(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ev, err := s.engine.Event(r.Context(), r.URL.Query().Get("id"))
	if err != nil {
		if r.Context().Err() != nil {
			return // client aborted; the scan stopped with it
		}
		if errors.Is(err, capture.ErrNotFound) {
			http.Error(w, "captured event unavailable", http.StatusNotFound)
		} else {
			http.Error(w, "could not read captured evidence", http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, ev)
}

func (s *Server) handleErrorSessions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.Error(w, "invalid query", http.StatusBadRequest)
		return
	}
	for _, name := range []string{"key", "offset", "limit"} {
		if len(q[name]) > 1 {
			http.Error(w, "duplicate "+name, http.StatusBadRequest)
			return
		}
	}
	offset, limit := 0, 50
	for _, param := range []struct {
		name string
		dst  *int
	}{{"offset", &offset}, {"limit", &limit}} {
		if q.Has(param.name) {
			raw := q.Get(param.name)
			if raw == "" || strings.IndexFunc(raw, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
				http.Error(w, "invalid "+param.name, http.StatusBadRequest)
				return
			}
			n, err := strconv.Atoi(raw)
			if err != nil {
				http.Error(w, "invalid "+param.name, http.StatusBadRequest)
				return
			}
			*param.dst = n
		}
	}
	page, err := s.engine.ErrorSessions(q.Get("key"), offset, limit)
	if err != nil {
		status, message := http.StatusInternalServerError, "could not read error sessions"
		if errors.Is(err, capture.ErrInvalidErrorSessionsQuery) {
			status, message = http.StatusBadRequest, "invalid error sessions query"
		} else if errors.Is(err, capture.ErrNotFound) {
			status, message = http.StatusNotFound, "error signature not found"
		}
		http.Error(w, message, status)
		return
	}
	writeJSON(w, page)
}

func (s *Server) handleFileSessions(w http.ResponseWriter, r *http.Request) {
	s.serveCachedJSON(w, r, "artifacts/file-sessions", s.projectionETag(), func() any {
		return s.engine.FileSessions()
	})
}
