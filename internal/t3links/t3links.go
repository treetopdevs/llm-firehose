// Package t3links reads which T3 Code thread ran which Claude session, from
// T3 Code's provider logs. It is a lookup, not a capture source.
package t3links

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// maxLine bounds memory; a longer line is discarded. It is 16 times the longest
// line observed in real logs.
const maxLine = 1 << 20

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// A thread id is printed to a terminal inside a command, so nothing else passes.
	threadPattern = regexp.MustCompile(`^[A-Za-z0-9:%._-]{1,512}$`)
)

// Link says that a T3 thread opened a native session.
type Link struct {
	ThreadID   string    `json:"thread_id"`
	Source     string    `json:"source"` // always "claude-code"
	SessionID  string    `json:"session_id"`
	Evidence   string    `json:"evidence"`    // "sessionId" or "resume", of the latest open
	ObservedAt time.Time `json:"observed_at"` // latest query.open for this pair
}

// Result is everything one read of the logs found.
type Result struct {
	Links          []Link `json:"links"` // never null
	SkippedRecords int    `json:"skipped_records"`
}

type pair struct{ thread, session string }

// Read returns the links in the provider log directory dir, newest first. A
// missing or unreadable directory or file contributes nothing.
func Read(dir string) Result {
	res := Result{Links: []Link{}}
	latest := map[pair]Link{}
	// ReadDir returns what it could list alongside any error.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		// Type does not follow symlinks, so they are not regular.
		if key := family(e.Name()); key != "" && key != "_global" && e.Type().IsRegular() {
			res.SkippedRecords += readFile(filepath.Join(dir, e.Name()), key, latest)
		}
	}
	for _, l := range latest {
		res.Links = append(res.Links, l)
	}
	slices.SortFunc(res.Links, func(a, b Link) int {
		return cmp.Or(b.ObservedAt.Compare(a.ObservedAt), cmp.Compare(a.ThreadID, b.ThreadID), cmp.Compare(a.SessionID, b.SessionID))
	})
	return res
}

// family returns <key> of events.<key>.log[.N], or "" for any other name.
func family(name string) string {
	if suffix := filepath.Ext(name); suffix != ".log" {
		n, err := strconv.ParseUint(strings.TrimPrefix(suffix, "."), 10, 32)
		if err != nil || n == 0 || "."+strconv.FormatUint(n, 10) != suffix {
			return ""
		}
		name = strings.TrimSuffix(name, suffix)
	}
	key, prefixed := strings.CutPrefix(name, "events.")
	key, suffixed := strings.CutSuffix(key, ".log")
	if !prefixed || !suffixed {
		return ""
	}
	return key
}

// readFile adds the links of one log to latest and returns how many opens it
// had to skip. Only newline-terminated lines are read: a partial last line
// belongs to a writer that is still writing.
func readFile(path, key string, latest map[pair]Link) (skipped int) {
	return scanFile(path, nil, func(line []byte) bool {
		l, ok := parseLine(line, key)
		if !ok || l.ThreadID == "" {
			return ok
		}
		k := pair{l.ThreadID, l.SessionID}
		if old, seen := latest[k]; !seen || l.ObservedAt.After(old.ObservedAt) {
			latest[k] = l
		}
		return true
	})
}

func scanFile(path string, needle []byte, visit func([]byte) bool) (skipped int) {
	f, err := openRegular(path)
	if err != nil {
		return 0 // rotated away, or not ours to read
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, maxLine)
	tooLong := false
	for {
		line, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			tooLong = true
			continue
		}
		if err != nil {
			return skipped // end of file, or a read error
		}
		if tooLong {
			tooLong = false // the tail of the discarded line
			continue
		}
		if bytes.Contains(line, needle) && !visit(line) {
			skipped++
		}
	}
}

// openRegular opens path only if it is itself a regular file. The directory
// listing is already old by now, so the opened file must be the one that Lstat
// sees: an entry swapped for a symlink is not followed out of the directory.
func openRegular(path string) (*os.File, error) {
	entry, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !entry.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if opened, err := f.Stat(); err != nil || !os.SameFile(entry, opened) {
		f.Close()
		return nil, errors.New("file changed while opening")
	}
	return f, nil
}

// parseLine decodes one record of the log family key. A record that is not a
// Claude query.open gives a zero Link; ok is false for one that should have
// given a link and did not. It decodes one level at a time, so that nothing
// past the discriminating fields is read from unrelated records, and only the
// ids, the evidence and the time leave it.
func parseLine(line []byte, key string) (link Link, ok bool) {
	if !bytes.Contains(line, []byte("query.open")) {
		return Link{}, true
	}
	line = bytes.TrimSpace(line)
	var prefix []byte
	body := line
	if len(line) > 0 && line[0] == '[' {
		var found bool
		if prefix, body, found = bytes.Cut(line, []byte(": ")); !found {
			return Link{}, false
		}
	}
	var row struct {
		Provider, Protocol, Kind string
		ProviderSessionID        json.RawMessage
		Event                    json.RawMessage
	}
	if json.Unmarshal(body, &row) != nil {
		return Link{}, false
	}
	if row.Provider != "claudeAgent" || row.Protocol != "claude-agent-sdk.query" || row.Kind != "protocol" {
		return Link{}, true
	}
	var record struct {
		Direction, Stage string
		Payload          json.RawMessage
	}
	if json.Unmarshal(row.Event, &record) != nil {
		return Link{}, false
	}
	if record.Direction != "outgoing" || record.Stage != "decoded" {
		return Link{}, true
	}
	var payload struct {
		Type    string
		Options json.RawMessage
	}
	if json.Unmarshal(record.Payload, &payload) != nil {
		return Link{}, false
	}
	if payload.Type != "query.open" {
		return Link{}, true
	}
	// Raw, so that an empty or null key still counts as present.
	var opts struct{ SessionID, Resume json.RawMessage }
	if json.Unmarshal(payload.Options, &opts) != nil || (opts.SessionID == nil) == (opts.Resume == nil) {
		return Link{}, false
	}
	raw, evidence := opts.SessionID, "sessionId"
	if raw == nil {
		raw, evidence = opts.Resume, "resume"
	}
	var session string
	if json.Unmarshal(raw, &session) != nil || !uuidPattern.MatchString(session) {
		return Link{}, false
	}
	thread, ok := threadFor(key, row.ProviderSessionID)
	if !ok {
		return Link{}, false
	}
	stamp, _, closed := bytes.Cut(prefix, []byte("]"))
	if !closed {
		return Link{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, string(stamp[1:]))
	if err != nil {
		return Link{}, false
	}
	return Link{ThreadID: thread, Source: "claude-code", SessionID: session, Evidence: evidence, ObservedAt: at.UTC()}, true
}

// threadFor picks the thread of a record in the log family key. A UUID key is
// the thread id, unless the record names another thread. Any other key is a
// lossy slug, so only the record can say.
func threadFor(key string, providerSessionID json.RawMessage) (string, bool) {
	named, ok := recordThread(providerSessionID)
	if uuidPattern.MatchString(key) {
		return key, !ok || named == key
	}
	return named, ok
}

// recordThread reads the thread id out of
// provider-session:provider-instance:<instance>:thread:<encoded id>:<uuid>.
func recordThread(providerSessionID json.RawMessage) (string, bool) {
	var s string
	if json.Unmarshal(providerSessionID, &s) != nil {
		return "", false
	}
	parts := strings.Split(s, ":")
	if len(parts) != 6 || parts[0] != "provider-session" || parts[1] != "provider-instance" ||
		parts[2] == "" || parts[3] != "thread" || !uuidPattern.MatchString(parts[5]) {
		return "", false
	}
	id, err := url.PathUnescape(parts[4])
	if err != nil || !threadPattern.MatchString(id) {
		return "", false
	}
	return id, true
}
