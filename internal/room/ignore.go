package room

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"agentfirehose/internal/workspacegraph"
)

// IgnoreFile names the file that keeps paths out of a room. It is read from
// the main checkout and from each worktree, and both apply.
const IgnoreFile = ".firehose-room-ignore"

const maxIgnoreBytes = 64 << 10

// errIgnore marks an ignore file that cannot be applied. What it meant to hide
// is then unknown, so nothing of the repository may be shared.
var errIgnore = errors.New("ignore file")

type ignoreRules []*regexp.Regexp

func (r ignoreRules) match(path string) bool {
	for _, rule := range r {
		if rule.MatchString(path) {
			return true
		}
	}
	return false
}

// parseIgnore reads a small part of the gitignore syntax: comments, "*", "**",
// a leading "/" and a trailing "/". Anything else is an error, because a rule
// that silently did not match would share what the user meant to hide.
// Matching ignores case, so a rule errs towards hiding.
func parseIgnore(text string) (ignoreRules, error) {
	var rules ignoreRules
	for n, line := range strings.Split(strings.TrimPrefix(text, "\ufeff"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if line != strings.TrimSpace(line) {
			return nil, fmt.Errorf("line %d: %q: remove the spaces around it", n+1, line)
		}
		if strings.HasPrefix(line, "!") || strings.ContainsAny(line, `?[]\`) {
			return nil, fmt.Errorf("line %d: %q: only *, ** and / are supported", n+1, line)
		}
		body, dirOnly := strings.CutSuffix(line, "/")
		anchored := strings.Contains(body, "/")
		body = strings.TrimPrefix(body, "/")
		if body == "" {
			return nil, fmt.Errorf("line %d: %q matches nothing", n+1, line)
		}
		pattern := "(?is)^"
		if !anchored {
			pattern += "(?:.*/)?"
		}
		pattern += globBody(body)
		if dirOnly {
			pattern += "/.*$"
		} else {
			pattern += "(?:/.*)?$"
		}
		rule, err := regexp.Compile(pattern)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", n+1, err)
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func globBody(glob string) string {
	var b strings.Builder
	for i := 0; i < len(glob); {
		switch {
		case strings.HasPrefix(glob[i:], "**/") && (i == 0 || glob[i-1] == '/'):
			b.WriteString("(?:.*/)?")
			i += 3
		case strings.HasPrefix(glob[i:], "**"):
			b.WriteString(".*")
			i += 2
		case glob[i] == '*':
			b.WriteString("[^/]*")
			i++
		default:
			end := i + 1
			for end < len(glob) && glob[end] != '*' {
				end++
			}
			b.WriteString(regexp.QuoteMeta(glob[i:end]))
			i = end
		}
	}
	return b.String()
}

// loadIgnore reads the ignore file of one directory. A missing file is no
// rules; one that cannot be read or parsed is an error, never no rules.
func loadIgnore(dir string) (ignoreRules, error) {
	path := filepath.Join(dir, IgnoreFile)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		if _, e := os.Lstat(path); errors.Is(e, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: broken link", path)
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxIgnoreBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIgnoreBytes {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, maxIgnoreBytes)
	}
	rules, err := parseIgnore(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rules, nil
}

// hide returns repo without the ignored files, and how many each worktree
// (by root) lost.
func hide(repo workspacegraph.UnmergedRepo) (workspacegraph.UnmergedRepo, map[string]int, error) {
	shared, err := loadIgnore(repo.Root)
	if err != nil {
		return repo, nil, fmt.Errorf("%w: %w", errIgnore, err)
	}
	hidden := map[string]int{}
	worktrees := make([]workspacegraph.UnmergedWorktree, len(repo.Worktrees))
	for i, w := range repo.Worktrees {
		rules := shared
		if w.Root != repo.Root {
			own, err := loadIgnore(w.Root)
			if err != nil {
				return repo, nil, fmt.Errorf("%w: %w", errIgnore, err)
			}
			rules = append(append(ignoreRules{}, shared...), own...)
		}
		files := w.Files
		w.Files = nil
		for _, f := range files {
			if rules.match(f.Path) {
				hidden[w.Root]++
			} else {
				w.Files = append(w.Files, f)
			}
		}
		worktrees[i] = w
	}
	repo.Worktrees = worktrees
	return repo, hidden, nil
}
