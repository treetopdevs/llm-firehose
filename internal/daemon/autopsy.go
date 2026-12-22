package daemon

import (
	"errors"
	"fmt"
	"net/http"

	"agentfirehose/internal/capture"
)

// handleAutopsy serves one session's report, derived per request.
func (s *Server) handleAutopsy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	report, err := s.engine.Autopsy(r.Context(), id, r.URL.Query().Get("source"))
	// A client that went away gets no response and no partial report.
	if r.Context().Err() != nil {
		return
	}
	switch {
	case errors.Is(err, capture.ErrNotFound):
		http.Error(w, fmt.Sprintf("no events for session %q", id), http.StatusNotFound)
	case errors.Is(err, capture.ErrAutopsyAmbiguousSource):
		http.Error(w, err.Error(), http.StatusBadRequest)
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	default:
		writeJSON(w, report)
	}
}
