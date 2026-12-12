// Package workspace observes local repository and worktree identity without
// invoking Git or making network calls.
package workspace

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentfirehose/internal/event"
)

type cachedIdentity struct {
	repoID        string
	worktreeID    string
	jjRepoID      string
	jjWorkspaceID string
	rootAlias     string
	observedRoot  string
	expiresAt     time.Time
}

// Cache memoizes EnrichWithRoot filesystem observations by CWD for a bounded
// TTL, avoiding repeated EvalSymlinks and parent-directory walks during bursts.
type Cache struct {
	mu      sync.Mutex
	entries map[string]cachedIdentity
	maxSize int
	ttl     time.Duration
	now     func() time.Time
}

// NewCache constructs a bounded TTL cache for workspace identity enrichment.
func NewCache(maxSize int, ttl time.Duration) *Cache {
	return NewCacheWithClock(maxSize, ttl, time.Now)
}

// NewCacheWithClock constructs a bounded TTL cache with an injectable clock.
func NewCacheWithClock(maxSize int, ttl time.Duration, now func() time.Time) *Cache {
	if maxSize <= 0 {
		maxSize = 256
	}
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	if now == nil {
		now = time.Now
	}
	return &Cache{
		entries: make(map[string]cachedIdentity, min(maxSize, 64)),
		maxSize: maxSize,
		ttl:     ttl,
		now:     now,
	}
}

// EnrichWithRoot mirrors package-level EnrichWithRoot while memoizing local
// filesystem observations per CWD for the cache TTL.
func (c *Cache) EnrichWithRoot(ev event.Event) (event.Event, string) {
	if c == nil || ev.CWD == "" {
		return EnrichWithRoot(ev)
	}
	now := c.now()
	c.mu.Lock()
	entry, ok := c.entries[ev.CWD]
	if ok && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		return applyObservedIdentity(ev, entry), entry.observedRoot
	}
	c.mu.Unlock()

	return c.observeAndStore(ev, now)
}

func (c *Cache) observeAndStore(ev event.Event, now time.Time) (event.Event, string) {
	probe, root := EnrichWithRoot(event.Event{CWD: ev.CWD})
	entry := cachedIdentity{
		repoID:        probe.RepoID,
		worktreeID:    probe.WorktreeID,
		jjRepoID:      probe.JJRepoID,
		jjWorkspaceID: probe.JJWorkspaceID,
		rootAlias:     probe.RootAlias,
		observedRoot:  root,
		expiresAt:     now.Add(c.ttl),
	}
	c.mu.Lock()
	if len(c.entries) >= c.maxSize {
		for k, v := range c.entries {
			if !now.Before(v.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxSize {
			clear(c.entries)
		}
	}
	c.entries[ev.CWD] = entry
	c.mu.Unlock()
	return applyObservedIdentity(ev, entry), entry.observedRoot
}

func applyObservedIdentity(ev event.Event, obs cachedIdentity) event.Event {
	ev.RootAlias = obs.rootAlias
	if obs.repoID != "" && obs.worktreeID != "" {
		ev.RepoID = obs.repoID
		ev.WorktreeID = obs.worktreeID
	}
	if obs.jjRepoID != "" && obs.jjWorkspaceID != "" {
		ev.JJRepoID = obs.jjRepoID
		ev.JJWorkspaceID = obs.jjWorkspaceID
	}
	return ev
}

// Enrich replaces unverified identity when cwd makes the local Git identity
// observable, otherwise preserving any historical identity already present.
func Enrich(ev event.Event) event.Event {
	ev, _ = EnrichWithRoot(ev)
	return ev
}

// EnrichWithRoot also returns the root actually observed from CWD. Historical
// caller-supplied identity may be preserved on ev, but is never a discovery hint.
func EnrichWithRoot(ev event.Event) (event.Event, string) {
	observedRoot := ""
	// Only a local observation may set the alias, so a caller cannot use the
	// field to persist text.
	ev.RootAlias = ""
	repoID, worktreeID := Observe(ev.CWD)
	if repoID != "" && worktreeID != "" {
		ev.RepoID = repoID
		ev.WorktreeID = worktreeID
		observedRoot = worktreeID
	}
	if repoID, workspaceID := ObserveJJ(ev.CWD); repoID != "" && workspaceID != "" {
		ev.JJRepoID = repoID
		ev.JJWorkspaceID = workspaceID
		observedRoot = strings.TrimPrefix(workspaceID, "jj:")
	}
	// Activity maps the alias onto the Git worktree when there is one.
	aliasRoot := observedRoot
	if worktreeID != "" && repoID != "" {
		aliasRoot = worktreeID
	}
	ev.RootAlias = rootAlias(ev.CWD, aliasRoot)
	return ev, observedRoot
}

// Observe returns canonical local paths identifying the Git common directory
// and containing worktree. Empty results mean the identity was not observable.
func Observe(cwd string) (repoID, worktreeID string) {
	if cwd == "" {
		return "", ""
	}
	current, err := filepath.Abs(cwd)
	if err != nil {
		return "", ""
	}
	if resolved, resolveErr := filepath.EvalSymlinks(current); resolveErr == nil {
		current = resolved
	}
	if info, statErr := os.Stat(current); statErr != nil || !info.IsDir() {
		return "", ""
	}

	for {
		dotGit := filepath.Join(current, ".git")
		if info, statErr := os.Stat(dotGit); statErr == nil {
			gitDir := dotGit
			if !info.IsDir() {
				data, readErr := ReadMetadata(dotGit)
				if readErr != nil {
					return "", ""
				}
				value := strings.TrimSpace(string(data))
				if !strings.HasPrefix(value, "gitdir:") {
					return "", ""
				}
				gitDir = strings.TrimSpace(strings.TrimPrefix(value, "gitdir:"))
				if !filepath.IsAbs(gitDir) {
					gitDir = filepath.Join(current, gitDir)
				}
			}
			gitDir = canonical(gitDir)
			if info, statErr := os.Stat(gitDir); statErr != nil || !info.IsDir() {
				return "", ""
			}
			commonDir := gitDir
			if data, readErr := ReadMetadata(filepath.Join(gitDir, "commondir")); readErr == nil {
				value := strings.TrimSpace(string(data))
				if value != "" {
					if filepath.IsAbs(value) {
						commonDir = value
					} else {
						commonDir = filepath.Join(gitDir, value)
					}
				}
			}
			commonDir = canonical(commonDir)
			if info, statErr := os.Stat(commonDir); statErr != nil || !info.IsDir() {
				return "", ""
			}
			return commonDir, canonical(current)
		}

		parent := filepath.Dir(current)
		if parent == current {
			return "", ""
		}
		current = parent
	}
}

func canonical(path string) string {
	path = filepath.Clean(path)
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return path
}

// rootAlias returns root as spelled through cwd, or "" when that spelling is
// the canonical root or cannot be derived. A symlink below the root leaves no
// spelling of the root in cwd, and matching text alone can name another
// directory, so the candidate must itself resolve to root.
func rootAlias(cwd, root string) string {
	if root == "" {
		return ""
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return ""
	}
	rel, err := filepath.Rel(root, canonical(abs))
	if err != nil {
		return ""
	}
	fold := runtime.GOOS == "windows"
	alias := abs
	if rel != "." {
		var ok bool
		if alias, ok = trimPathSuffix(abs, string(filepath.Separator)+rel, fold); !ok {
			return ""
		}
	}
	if samePath(alias, root, fold) || !samePath(canonical(alias), root, fold) {
		return ""
	}
	return alias
}

// trimPathSuffix removes suffix from path. Fold matches Windows, where
// EvalSymlinks normalises letter case. Folded case pairs can differ in UTF-8
// length, so a folded match finds its boundary by counting runes.
func trimPathSuffix(path, suffix string, fold bool) (string, bool) {
	cut := len(path) - len(suffix)
	if fold {
		cut = len(path)
		for range utf8.RuneCountInString(suffix) {
			if cut == 0 {
				return "", false
			}
			_, size := utf8.DecodeLastRuneInString(path[:cut])
			cut -= size
		}
	}
	if cut < 0 || !samePath(path[cut:], suffix, fold) {
		return "", false
	}
	return path[:cut], true
}

func samePath(a, b string, fold bool) bool {
	if fold {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// maxMetadata bounds every VCS pointer file read (.git, commondir, HEAD,
// .jj/repo, git_target): real ones are a path or a ref, far below this.
const maxMetadata = 32768

// ReadMetadata reads a small VCS metadata file. Repositories are discovered
// from agent activity and may be hostile, so the target must be a regular file
// (a symlink to a device or pipe is refused before it is opened) and the read
// is bounded, whatever size the file claims.
func ReadMetadata(path string) ([]byte, error) {
	if info, err := os.Stat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMetadata+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxMetadata {
		return nil, errors.New("metadata file too large")
	}
	return data, nil
}
