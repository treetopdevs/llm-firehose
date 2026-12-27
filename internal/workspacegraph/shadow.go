package workspacegraph

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// gitStatus runs `git status` for a worktree without ever reading the repo's
// live config. Status is the one read-only command that can run
// config-defined programs (clean filters), and checking config before running
// it leaves a window in which the repo can rewrite itself. Instead status runs
// against a private git dir that shares objects, refs, HEAD, the index and
// info/exclude with the real one but has a config we wrote from inert keys,
// so no filter driver exists to run. Submodules are ignored because their
// status would run in a child repo with its own config.
func gitStatus(ctx context.Context, root string) (string, error) {
	status, _, _, err := gitDirtyState(ctx, root, false)
	return status, err
}

// gitDirtyState (and the session's dirtyState behind it) returns `git status` output and, when stats is set and status
// found changes, `git diff --numstat -z HEAD` output, both from the same
// shadow git dir (see gitStatus). detail is the status with untracked
// directories expanded to their files (equal to status when none is folded);
// only the structured changes use it, the legacy changed_files keep status.
// The diff is read-only in the strict sense: diff.autoRefreshIndex=false stops `git diff` from rewriting the real index
// (it does so by default, even with GIT_OPTIONAL_LOCKS=0), and --no-ext-diff
// --no-textconv --ignore-submodules=all keep any configured driver or child
// repository out of it. Numstat is best effort: a failure returns no numstat
// (changes then carry path and status only), never an error.
func gitDirtyState(ctx context.Context, root string, stats bool) (status, detail, numstat string, err error) {
	layout, err := locateGit(root)
	if err != nil {
		return "", "", "", err
	}
	g, err := openGitSession(ctx, layout)
	if err != nil {
		return "", "", "", err
	}
	defer g.cleanup()
	return g.dirtyState(ctx, root, stats)
}

func (g *gitSession) dirtyState(ctx context.Context, root string, stats bool) (status, detail, numstat string, err error) {
	env, cleanup, err := g.checkoutEnv(ctx, root)
	if err != nil {
		return "", "", "", err
	}
	defer cleanup()
	status, err = runEnv(ctx, root, "git", env, "status", "--porcelain=v1", "-z", "--untracked-files=normal", "--ignore-submodules=all")
	if err != nil || !stats || status == "" {
		return status, status, "", err
	}
	// The default status folds a new directory into one `?? dir/` entry. The
	// structured changes list each file, so ask again only when a directory is
	// folded; a failure keeps the folded entries (best effort, never an error).
	detail = status
	if hasUntrackedDirectory(status) {
		if all, e := runEnv(ctx, root, "git", env, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=all"); e == nil {
			detail = all
		}
	}
	if hasTrackedChanges(status) {
		if out, e := runEnv(ctx, root, "git", env, "-c", "diff.autoRefreshIndex=false", "diff", "--numstat", "-z", "-M", "--no-ext-diff", "--no-textconv", "--ignore-submodules=all", "HEAD", "--"); e == nil {
			numstat = out
		}
	}
	return status, detail, numstat, nil
}

// checkoutEnv returns the environment one checkout is inspected in: its shadow
// git dir, or none (the live repository) once its config has been accepted.
func (g *gitSession) checkoutEnv(ctx context.Context, root string) ([]string, func(), error) {
	env, cleanup, err := g.checkoutShadow(root)
	if err == nil {
		return env, cleanup, nil
	}
	// No symlinks (e.g. Windows) or an unusual layout: fall back to the
	// checked live repo, which keeps only the narrow check-then-run window.
	if e := guardGitConfig(ctx, root); e != nil {
		return nil, nil, e
	}
	return nil, func() {}, nil
}

// hasTrackedChanges reports whether a `status --porcelain=v1 -z` listing
// contains any tracked (non-untracked, non-ignored) entry. Worktrees with only
// untracked files have an empty `git diff HEAD`, so skipping numstat avoids
// spawning an extra git process per untracked-only worktree.
func hasTrackedChanges(status string) bool {
	for _, f := range strings.Split(status, "\x00") {
		if len(f) < 3 {
			continue
		}
		if (f[0] == '?' && f[1] == '?') || (f[0] == '!' && f[1] == '!') {
			continue
		}
		return true
	}
	return false
}

// hasUntrackedDirectory reports whether a `status -z` listing folds an
// untracked directory into a single trailing-slash entry.
func hasUntrackedDirectory(status string) bool {
	for _, f := range strings.Split(status, "\x00") {
		if strings.HasPrefix(f, "?? ") && strings.HasSuffix(f, "/") {
			return true
		}
	}
	return false
}

// checkoutShadow builds the private git dir one checkout's status runs
// against: that checkout's HEAD and index over the repository's shared objects
// and refs, with the session's sanitized config. It reads files only.
func (g *gitSession) checkoutShadow(root string) ([]string, func(), error) {
	if g.shadow == "" {
		return nil, nil, errors.New("no sanitized config")
	}
	gitDir, err := worktreeGitDir(root)
	if err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp("", "firehose-shadow-*")
	if err != nil {
		return nil, nil, err
	}
	cleanup := func() { os.RemoveAll(dir) }
	if e := populateShadow(dir, gitDir, g.layout.common, g.config, false); e != nil {
		cleanup()
		return nil, nil, e
	}
	return []string{"GIT_DIR=" + dir, "GIT_WORK_TREE=" + root, "GIT_INDEX_FILE=" + filepath.Join(gitDir, "index")}, cleanup, nil
}

// shadowConfigValue reports whether a local config entry may be copied into
// the shadow config. Both the key and its value must be known: status needs
// only a few settings, each with a closed set of meanings, so anything
// outside that (an unknown extension, an odd value) is simply not copied and
// the shadow config falls back to git's defaults. core.worktree and
// core.bare are never copied; they are set explicitly.
func shadowConfigValue(key, val string) bool {
	val = strings.ToLower(val)
	isBool := val == "true" || val == "false" || val == "yes" || val == "no" || val == "on" || val == "off" || val == "1" || val == "0"
	switch key {
	case "core.repositoryformatversion":
		return val == "0" || val == "1"
	case "core.filemode", "core.ignorecase", "core.precomposeunicode", "core.symlinks",
		"core.longpaths", "core.protectntfs", "core.hidedotfiles", "core.trustctime",
		"core.quotepath", "core.preloadindex", "extensions.worktreeconfig":
		return isBool
	case "core.untrackedcache":
		return isBool || val == "keep"
	case "core.autocrlf":
		return isBool || val == "input"
	case "core.safecrlf":
		return isBool || val == "warn"
	case "core.eol":
		return val == "lf" || val == "crlf" || val == "native"
	case "extensions.objectformat":
		return val == "sha1" || val == "sha256"
	}
	return false
}
