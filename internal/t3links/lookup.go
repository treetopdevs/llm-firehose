package t3links

import (
	"bytes"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Lookup is an explicit desktop action. Return only a unique, source-qualified
// destination. No data from the provider logs enters capture or the spool.
func Lookup(base, source, session string) string {
	if !uuidPattern.MatchString(session) || (source != "codex" && source != "claude-code") {
		return ""
	}
	data := filepath.Join(base, "userdata")
	raw, err := os.ReadFile(filepath.Join(data, "environment-id"))
	env := strings.TrimSpace(string(raw))
	if err != nil || !uuidPattern.MatchString(env) {
		return ""
	}
	dir := filepath.Join(data, "logs", "provider")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	needle := []byte(session)
	var thread string
	for _, e := range entries {
		key := family(e.Name())
		if key == "" || key == "_global" || !e.Type().IsRegular() {
			continue
		}
		ambiguous := false
		scanFile(filepath.Join(dir, e.Name()), needle, func(line []byte) bool {
			var match string
			if source == "codex" {
				if uuidPattern.MatchString(key) && codexTurn(line, session) {
					match = key
				}
			} else if l, ok := parseLine(line, key); ok && l.SessionID == session {
				match = l.ThreadID
			}
			if match != "" {
				if thread != "" && match != thread {
					ambiguous = true
				}
				thread = match
			}
			return true
		})
		if ambiguous {
			return ""
		}
	}
	if thread == "" || thread == "." || thread == ".." {
		return ""
	}
	return "t3code://threads/" + env + "/" + url.QueryEscape(thread)
}

// Codex uses a shared provider instance. Only a decoded native turn in a
// UUID-named T3 log identifies both sides. Never infer a thread from a slug.
func codexTurn(line []byte, session string) bool {
	if !bytes.Contains(line, []byte("turn/started")) {
		return false
	}
	_, body, ok := bytes.Cut(line, []byte(": "))
	if !ok {
		return false
	}
	var record struct {
		Provider, Protocol, Kind string
		Event                    struct {
			Direction, Stage string
			Payload          struct {
				Method string
				Params struct{ ThreadID string }
			}
		}
	}
	if json.Unmarshal(body, &record) != nil {
		return false
	}
	e := record.Event
	return record.Provider == "codex" && record.Protocol == "codex.app-server" && record.Kind == "protocol" &&
		e.Direction == "incoming" && e.Stage == "decoded" && e.Payload.Method == "turn/started" && e.Payload.Params.ThreadID == session
}
