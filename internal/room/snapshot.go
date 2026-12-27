// Package room works out what a person's unmerged work overlaps with, and what
// a shared room is told about it, and runs that room: a host on one member's
// machine and a client on each. Connections go to the local daemon and, once a
// person has joined a room, to that room's host. The capture engine and daemon
// never import it.
package room

import (
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"agentfirehose/internal/workspacegraph"
)

const schemaVersion = 1

// Limits on one Snapshot. What does not fit is left out and marked partial.
const (
	maxWorktrees   = 64
	maxFiles       = 500 // per worktree
	maxPathBytes   = 1024
	maxBranchBytes = 200
	maxAgents      = 8 // per worktree
	maxProject     = 64
	maxSnapshot    = 1 << 20 // encoded bytes
)

// Snapshot is everything a room would receive from one member about one
// repository. It is built field by field from Git and never embeds an event, a
// session or a daemon response: event summaries can hold prompt text. Adding a
// field changes what leaves the machine, so a test pins every JSON key.
type Snapshot struct {
	SchemaVersion int        `json:"schema_version"`
	Project       string     `json:"project"`
	RootCommit    string     `json:"root_commit,omitempty"`
	LastFetchAt   *time.Time `json:"last_fetch_at,omitempty"`
	Worktrees     []Worktree `json:"worktrees"`
	// Partial is true when worktrees were left out.
	Partial bool `json:"partial,omitempty"`
}

type Worktree struct {
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	Base   string `json:"base,omitempty"`
	Files  []File `json:"files"`
	// FilesTotal counts the files left after the ignore file was applied.
	FilesTotal int `json:"files_total"`
	// CommittedKnown is false when only uncommitted files could be read.
	CommittedKnown bool `json:"committed_known"`
	// Partial is true when files were hidden, cut or could not be listed.
	Partial bool `json:"partial,omitempty"`
	// AgentsKnown is false when no local daemon could say who is active.
	AgentsKnown bool    `json:"agents_known"`
	Agents      []Agent `json:"agents,omitempty"`
}

type File struct {
	Path        string `json:"path"`
	Status      string `json:"status"`
	Uncommitted bool   `json:"uncommitted"`
}

type Agent struct {
	Source       string    `json:"source"`
	LastActivity time.Time `json:"last_activity"`
}

// activity is recent agents by absolute checkout path; nil means unknown.
type activity map[string][]Agent

var projectName = regexp.MustCompile(`^[a-z0-9._-]{0,63}[a-z0-9_-]$`)

var errProject = errors.New("project names use a-z, 0-9, dot, dash and underscore, up to 64 characters, and do not end in a dot")

// defaultProject derives a project name from a directory name.
func defaultProject(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSuffix(name, ".git")) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	out := b.String()
	if len(out) > maxProject {
		out = out[:maxProject]
	}
	if out = strings.TrimRight(out, "."); out == "" {
		return "project"
	}
	return out
}

// newSnapshot builds what would be shared. repo must already have the ignore
// file applied (see hide); hidden counts what that removed, by worktree root.
//
// One that is too large to send has its longest file lists cut, evenly.
func newSnapshot(repo workspacegraph.UnmergedRepo, project string, hidden map[string]int, active activity) (Snapshot, error) {
	for files := maxFiles; ; files /= 2 {
		s, err := buildSnapshot(repo, project, hidden, active, files)
		if err != nil {
			return s, err
		}
		if data, err := json.Marshal(s); err != nil || len(data) <= maxSnapshot || files == 0 {
			return s, err
		}
	}
}

func buildSnapshot(repo workspacegraph.UnmergedRepo, project string, hidden map[string]int, active activity, files int) (Snapshot, error) {
	if !projectName.MatchString(project) {
		return Snapshot{}, errProject
	}
	s := Snapshot{SchemaVersion: schemaVersion, Project: project, RootCommit: repo.RootCommit, Worktrees: []Worktree{}}
	if !repo.LastFetch.IsZero() {
		at := repo.LastFetch.UTC().Truncate(time.Second)
		s.LastFetchAt = &at
	}
	for _, w := range repo.Worktrees {
		if w.Err != nil {
			s.Partial = true
			continue
		}
		// A worktree with nothing to report is left out, unless something was
		// held back or unknown: silence would then read as "no overlap".
		known := w.CommittedKnown || w.Head == ""
		if len(w.Files) == 0 && hidden[w.Root] == 0 && !w.Partial && known {
			continue
		}
		if len(s.Worktrees) == maxWorktrees {
			s.Partial = true
			break
		}
		s.Worktrees = append(s.Worktrees, newWorktree(w, hidden[w.Root], active, files))
	}
	return s, nil
}

func newWorktree(w workspacegraph.UnmergedWorktree, hidden int, active activity, limit int) Worktree {
	out := Worktree{
		Head: w.Head, Base: w.Base, Files: []File{}, FilesTotal: len(w.Files),
		CommittedKnown: w.CommittedKnown, Partial: w.Partial || hidden > 0, AgentsKnown: active != nil,
	}
	if shareable(w.Branch, maxBranchBytes) {
		out.Branch = w.Branch
	} else if w.Branch != "" {
		out.Partial = true
	}
	files := append([]workspacegraph.UnmergedFile{}, w.Files...)
	// Uncommitted work is the likeliest to collide, so it survives the cap.
	sort.SliceStable(files, func(i, j int) bool { return files[i].Uncommitted && !files[j].Uncommitted })
	for _, f := range files {
		if len(out.Files) == limit || !shareable(f.Path, maxPathBytes) {
			out.Partial = true
			continue
		}
		out.Files = append(out.Files, File{Path: f.Path, Status: f.Status, Uncommitted: f.Uncommitted})
	}
	agents := active[w.Root]
	if len(agents) > maxAgents {
		agents = agents[:maxAgents]
	}
	out.Agents = append(out.Agents, agents...)
	return out
}

// shareable reports whether a name can be sent exactly as it is. A name that
// is too long, is not UTF-8 or holds control or format characters is left out
// rather than altered, because an altered path would match the wrong file.
func shareable(s string, limit int) bool {
	if s == "" || len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	return strings.IndexFunc(s, hiddenRune) < 0
}

func hiddenRune(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// printable makes a name safe to print in a terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if hiddenRune(r) {
			return unicode.ReplacementChar
		}
		return r
	}, strings.ToValidUTF8(s, string(unicode.ReplacementChar)))
}
