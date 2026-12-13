package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

type cachedResponse struct {
	etag string
	body []byte
}

// responseCache caches the latest serialized JSON body per snapshot endpoint
// keyed by ETag, avoiding redundant projection copies, sorts, and multi-MB JSON
// marshaling across high-frequency polling clients.
type responseCache struct {
	mu      sync.RWMutex
	entries map[string]cachedResponse
}

func (c *responseCache) get(key, etag string) ([]byte, bool) {
	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok || entry.etag != etag {
		return nil, false
	}
	return entry.body, true
}

func (c *responseCache) put(key, etag string, body []byte) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]cachedResponse, 8)
	}
	c.entries[key] = cachedResponse{etag: etag, body: body}
	c.mu.Unlock()
}

func (s *Server) projectionETag() string {
	return fmt.Sprintf(`W/"%s-g%d"`, s.bootID, s.engine.ProjectionGeneration())
}

func (s *Server) worktreesETag() string {
	return fmt.Sprintf(`W/"%s-g%d-w%d-r%d-p%s"`,
		s.bootID,
		s.engine.ProjectionGeneration(),
		s.worktrees.gen.Load(),
		len(s.graph.service.Repositories()),
		s.currentPrivacyMode(),
	)
}

// serveCachedJSON serves a snapshot endpoint with ETag / If-None-Match (304),
// Cache-Control: no-store, and single-entry response caching when cacheKey is
// non-empty.
func (s *Server) serveCachedJSON(w http.ResponseWriter, r *http.Request, cacheKey, etag string, build func() any) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", etag)
	if ifNoneMatchMatches(r.Header.Values("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if cacheKey != "" {
		if body, ok := s.snapshotCache.get(cacheKey, etag); ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(body)
			return
		}
	}
	data, err := json.Marshal(build())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	data = append(data, '\n')
	if cacheKey != "" {
		s.snapshotCache.put(cacheKey, etag, data)
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

func ifNoneMatchMatches(headers []string, etag string) bool {
	if len(headers) == 0 || etag == "" {
		return false
	}
	target := stripWeakPrefix(strings.TrimSpace(etag))
	for _, header := range headers {
		for _, part := range splitETagList(header) {
			cand := strings.TrimSpace(part)
			if cand == "*" {
				return true
			}
			if cand != "" && stripWeakPrefix(cand) == target {
				return true
			}
		}
	}
	return false
}

// splitETagList splits an If-None-Match header on commas outside quoted entity
// tags (RFC 9110 §8.8.3 / §13.1.2). Entity-tags have no backslash escape
// mechanism, so every '"' toggles quote state cleanly.
func splitETagList(header string) []string {
	var parts []string
	inQuote := false
	start := 0
	for i := 0; i < len(header); i++ {
		switch header[i] {
		case '"':
			inQuote = !inQuote
		case ',':
			if !inQuote {
				parts = append(parts, header[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, header[start:])
	return parts
}

func stripWeakPrefix(tag string) string {
	return strings.TrimPrefix(tag, "W/")
}
