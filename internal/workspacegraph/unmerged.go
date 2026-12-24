package workspacegraph

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// ErrGitOnly means the directory is a JJ repository without a Git checkout.
var ErrGitOnly = errors.New("only Git repositories are supported")

// UnmergedFile is one path a worktree has changed relative to the remote
// default branch. Committed and Uncommitted can both be true. A rename is two
// files: the old path deleted, the new one added.
type UnmergedFile struct {
	Path        string
	Status      string // FileChange status letters; the uncommitted one wins
	Committed   bool
	Uncommitted bool
}

// UnmergedWorktree is the work in one checkout that the remote default branch
// does not have yet.
type UnmergedWorktree struct {
	Root    string // absolute checkout path
	Primary bool
	Branch  string // short name, "" when detached
	Head    string // "" when unborn
	Base    string // merge base with the remote default branch, "" when unknown
	Files   []UnmergedFile
	// Commits are the commits of Head that the remote default branch lacks.
	Commits []string
	// CommittedKnown is false when there is no remote default branch or no
	// merge base with it; Files then holds uncommitted files only.
	CommittedKnown bool
	// Partial is true when Git could not list every untracked file.
	Partial bool
	// Err is why the checkout could not be read. Files is then empty.
	Err error
}

// UnmergedRepo is a disposable reading of every worktree of one repository.
type UnmergedRepo struct {
	Root       string // main checkout, or the git dir of a bare repository
	DefaultRef string // for example "origin/main", "" when there is none
	// DefaultCommit is what DefaultRef pointed to when this was read.
	DefaultCommit string
	RootCommit    string // first commit of DefaultRef, "" when unknown or shallow
	// Origin is the configured URL of origin. It can hold a password.
	Origin string
	// LastFetch is when any checkout last fetched from any remote, zero when
	// unknown.
	LastFetch time.Time
	Worktrees []UnmergedWorktree
	// Diverged is keyed by the indexes of two worktrees, lower first, that
	// share unmerged commits. It holds the paths each side has committed since
	// their common history. A pair that shares some but is missing here could
	// not be read.
	Diverged map[[2]int][2]map[string]bool
}

// Unmerged reads what every worktree of root's repository has changed relative
// to the remote default branch, measured from the merge base. The local main
// is never used: it is often hundreds of commits old, and everything merged
// since would look like work in progress. Nothing is fetched or written.
func Unmerged(ctx context.Context, root string) (UnmergedRepo, error) {
	root, err := canonical(root)
	if err != nil {
		return UnmergedRepo{}, err
	}
	layout, err := locateGit(root)
	if err != nil {
		if _, e := locateJJ(root); e == nil {
			return UnmergedRepo{}, ErrGitOnly
		}
		return UnmergedRepo{}, err
	}
	g, err := openGitSession(ctx, layout)
	if err != nil {
		return UnmergedRepo{}, err
	}
	defer g.cleanup()

	repo := UnmergedRepo{Root: cmp.Or(g.main, layout.anchor), LastFetch: lastFetch(layout.common)}
	if repo.Origin, err = configValue(ctx, layout.common, "remote.origin.url"); err != nil {
		return UnmergedRepo{}, err
	}
	ref, target := g.remoteDefault(ctx)
	repo.DefaultRef, repo.DefaultCommit = strings.TrimPrefix(ref, "refs/remotes/"), target
	if target != "" && !shallow(layout.common) {
		// Following first parents keeps the answer stable after another
		// history is merged in.
		if out, e := g.run(ctx, "rev-list", "--first-parent", "--max-parents=0", target, "--"); e == nil {
			repo.RootCommit = strings.TrimSpace(out)
		}
	}
	if repo.Worktrees, err = g.checkouts(ctx); err != nil {
		return UnmergedRepo{}, err
	}

	inParallel(len(repo.Worktrees), func(i int) { g.readUnmerged(ctx, target, &repo.Worktrees[i]) })
	repo.Diverged = g.diverged(ctx, repo.Worktrees, func(a, b int) bool { return true })
	if err := ctx.Err(); err != nil {
		return UnmergedRepo{}, err
	}
	return repo, nil
}

var commitID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// WithOthers appends worktrees read in other clones of the same repository to
// repo, and compares each with repo's own. When this clone has the commit
// another one is on, its committed files are checked again here: what has been
// merged since is no longer unmerged, and shared commits are recognised. When
// it does not, every committed file they list counts. Both sides are measured
// against the default branch as repo saw it, even if a fetch has moved it since.
// Nothing is fetched.
func WithOthers(ctx context.Context, repo UnmergedRepo, others []UnmergedWorktree) (UnmergedRepo, error) {
	layout, err := locateGit(repo.Root)
	if err != nil {
		return UnmergedRepo{}, err
	}
	g, err := openGitSession(ctx, layout)
	if err != nil {
		return UnmergedRepo{}, err
	}
	defer g.cleanup()
	own := len(repo.Worktrees)
	all := append(append([]UnmergedWorktree{}, repo.Worktrees...), others...)
	inParallel(len(others), func(i int) { g.recheck(ctx, repo.DefaultCommit, &all[own+i]) })
	repo.Worktrees = all
	repo.Diverged = g.diverged(ctx, all, func(a, b int) bool { return a < own && b >= own })
	return repo, ctx.Err()
}

func (g *gitSession) recheck(ctx context.Context, target string, w *UnmergedWorktree) {
	w.Commits = nil
	// The id came from someone else, and must never read as an option.
	if target == "" || !commitID.MatchString(w.Head) {
		return
	}
	if _, err := g.run(ctx, "rev-parse", "--verify", "--quiet", w.Head+"^{commit}"); err != nil {
		return
	}
	committed, _, commits, ok := g.committed(ctx, w.Head, target)
	if !ok {
		return
	}
	w.Commits = commits
	still := map[string]bool{}
	for _, c := range committed {
		still[c.path] = true
	}
	var files []UnmergedFile
	for _, f := range w.Files {
		if f.Uncommitted || still[f.Path] {
			files = append(files, f)
		}
	}
	w.Files = files
}

// MainRoot is the Root that Unmerged would report for a path.
func MainRoot(ctx context.Context, path string) (string, error) {
	path, err := canonical(path)
	if err != nil {
		return "", err
	}
	layout, err := locateGit(path)
	if err != nil {
		return "", err
	}
	g, err := openGitSession(ctx, layout)
	if err != nil {
		return "", err
	}
	defer g.cleanup()
	return cmp.Or(g.main, layout.anchor), nil
}

// inParallel calls do for 0..n-1 on a bounded number of goroutines.
func inParallel(n int, do func(int)) {
	jobs := make(chan int)
	var wg sync.WaitGroup
	for range min(dirtyWorkerCount(), n) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				do(i)
			}
		}()
	}
	for i := range n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

// remoteDefault finds origin's default branch among the refs already present.
func (g *gitSession) remoteDefault(ctx context.Context) (ref, commit string) {
	var candidates []string
	if out, e := g.run(ctx, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); e == nil {
		if r := strings.TrimSpace(out); strings.HasPrefix(r, "refs/remotes/origin/") {
			candidates = append(candidates, r)
		}
	}
	candidates = append(candidates, "refs/remotes/origin/main", "refs/remotes/origin/master")
	for _, r := range candidates {
		if out, e := g.run(ctx, "rev-parse", "--verify", "--quiet", r+"^{commit}"); e == nil {
			return r, strings.TrimSpace(out)
		}
	}
	return "", ""
}

// checkouts lists the worktrees that exist on disk. One that cannot be
// trusted to belong to this repository is listed with Err set.
func (g *gitSession) checkouts(ctx context.Context) ([]UnmergedWorktree, error) {
	// The shadow always says it is not bare, so ask the repository itself.
	setting, err := configValue(ctx, g.layout.common, "core.bare", "--type=bool")
	if err != nil {
		return nil, err
	}
	bareRepo := setting == "true"
	out, err := g.run(ctx, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var all []UnmergedWorktree
	for n, record := range strings.Split(out, "\x00\x00") {
		w := UnmergedWorktree{}
		bare := n == 0 && bareRepo
		for _, f := range strings.Split(record, "\x00") {
			switch {
			case strings.HasPrefix(f, "worktree "):
				w.Root = strings.TrimPrefix(f, "worktree ")
			case strings.HasPrefix(f, "HEAD "):
				if head := strings.TrimPrefix(f, "HEAD "); strings.Trim(head, "0") != "" {
					w.Head = head
				}
			case strings.HasPrefix(f, "branch "):
				w.Branch = strings.TrimPrefix(strings.TrimPrefix(f, "branch "), "refs/heads/")
			case f == "bare":
				bare = true
			}
		}
		if n == 0 {
			w.Primary = true
			// Through the shadow the main checkout is reported as the shadow
			// itself; its real path is known, or empty for a bare repository.
			if g.shadow != "" {
				w.Root = g.main
			}
			if w.Root == "" && !bare {
				w.Root, w.Err = g.layout.common, errors.New("main checkout not found")
				all = append(all, w)
				continue
			}
		}
		if w.Root == "" || bare {
			continue
		}
		if _, e := os.Lstat(w.Root); errors.Is(e, fs.ErrNotExist) {
			continue // removed from disk and not pruned yet
		}
		if c, e := canonical(w.Root); e == nil {
			w.Root = c
		}
		// Another repository may have been put where a worktree used to be.
		if l, e := locateGit(w.Root); e != nil {
			w.Err = e
		} else if l.common != g.layout.common {
			w.Err = errors.New("belongs to another repository")
		}
		all = append(all, w)
	}
	return all, nil
}

func (g *gitSession) readUnmerged(ctx context.Context, target string, w *UnmergedWorktree) {
	if w.Err != nil {
		return
	}
	uncommitted, partial, err := g.uncommitted(ctx, w.Root)
	if err != nil {
		w.Err = err
		return
	}
	w.Partial = partial
	files := map[string]UnmergedFile{}
	if w.Head != "" && target != "" {
		if committed, base, commits, ok := g.committed(ctx, w.Head, target); ok {
			w.CommittedKnown, w.Base, w.Commits = true, base, commits
			for _, c := range committed {
				files[c.path] = UnmergedFile{Path: c.path, Status: c.status, Committed: true}
			}
		}
	}
	for _, c := range uncommitted {
		f := files[c.path]
		f.Path, f.Status, f.Uncommitted = c.path, c.status, true
		files[c.path] = f
	}
	for _, f := range files {
		w.Files = append(w.Files, f)
	}
	sort.Slice(w.Files, func(i, j int) bool { return w.Files[i].Path < w.Files[j].Path })
}

// uncommitted lists staged, unstaged and untracked files. Entries for whole
// directories are dropped: with every untracked file listed they are nested
// repositories, and otherwise the result is partial.
func (g *gitSession) uncommitted(ctx context.Context, root string) (files []rawChange, partial bool, err error) {
	env, cleanup, err := g.checkoutEnv(ctx, root)
	if err != nil {
		return nil, false, err
	}
	defer cleanup()
	// The shadow drops the repository's own core.excludesFile. Its value is
	// only a list of patterns, and without it files the repository ignores
	// would be reported.
	excludes, err := configValue(ctx, root, "core.excludesFile")
	if err != nil {
		return nil, false, err
	}
	var config []string
	if excludes != "" {
		config = []string{"-c", "core.excludesFile=" + excludes}
	}
	status := func(untracked string) (string, error) {
		return runEnv(ctx, root, "git", env, append(config, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files="+untracked, "--ignore-submodules=all")...)
	}
	out, err := status("all")
	if err != nil {
		// A huge untracked directory can pass the output or time limit.
		if out, err = status("normal"); err != nil {
			return nil, false, err
		}
		partial = true
	}
	for _, c := range parsePorcelainChanges(out) {
		if !strings.HasSuffix(c.path, "/") {
			files = append(files, c)
		}
	}
	return files, partial, nil
}

// committed lists the files that differ between head and its merge base with
// target, and the commits target lacks. ok is false when that is unknown.
func (g *gitSession) committed(ctx context.Context, head, target string) (files []rawChange, base string, commits []string, ok bool) {
	out, err := g.run(ctx, "merge-base", head, target)
	if err != nil {
		return nil, "", nil, false
	}
	base = strings.TrimSpace(out)
	if base == head {
		return nil, base, nil, true
	}
	out, err = g.run(ctx, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--raw", "-z", base, head, "--")
	if err != nil {
		return nil, "", nil, false
	}
	files = parseRawChanges(out)
	out, err = g.run(ctx, "rev-list", head, "^"+target, "--")
	if err != nil {
		return nil, "", nil, false
	}
	return files, base, strings.Fields(out), true
}

// diverged reads, for every two worktrees that share unmerged commits and have
// a changed path in common, what each has committed since their merge base.
// Two that share none need no reading: all their committed files are their own.
func (g *gitSession) diverged(ctx context.Context, worktrees []UnmergedWorktree, wanted func(a, b int) bool) map[[2]int][2]map[string]bool {
	commits := make([]map[string]bool, len(worktrees))
	paths := make([]map[string]bool, len(worktrees))
	for i, w := range worktrees {
		commits[i], paths[i] = map[string]bool{}, map[string]bool{}
		for _, id := range w.Commits {
			commits[i][id] = true
		}
		for _, f := range w.Files {
			paths[i][f.Path] = true
		}
	}
	var pairs [][2]int
	for a := range worktrees {
		for b := a + 1; b < len(worktrees); b++ {
			if wanted(a, b) && intersects(commits[a], commits[b]) && intersects(paths[a], paths[b]) {
				pairs = append(pairs, [2]int{a, b})
			}
		}
	}
	read := make([]*[2]map[string]bool, len(pairs))
	inParallel(len(pairs), func(i int) {
		a, b := worktrees[pairs[i][0]].Head, worktrees[pairs[i][1]].Head
		out, err := g.run(ctx, "merge-base", a, b)
		if err != nil {
			return
		}
		var sides [2]map[string]bool
		for n, head := range []string{a, b} {
			sides[n] = map[string]bool{}
			if base := strings.TrimSpace(out); base != head {
				diff, err := g.run(ctx, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--raw", "-z", base, head, "--")
				if err != nil {
					return
				}
				for _, c := range parseRawChanges(diff) {
					sides[n][c.path] = true
				}
			}
		}
		read[i] = &sides
	})
	all := map[[2]int][2]map[string]bool{}
	for i, sides := range read {
		if sides != nil {
			all[pairs[i]] = *sides
		}
	}
	return all
}

func intersects(a, b map[string]bool) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func shallow(common string) bool {
	info, err := os.Stat(filepath.Join(common, "shallow"))
	return err == nil && info.Size() > 0
}

// configValue reads the effective value of one setting, "" when it is unset.
func configValue(ctx context.Context, dir, key string, options ...string) (string, error) {
	out, err := run(ctx, dir, "git", append(append([]string{"config"}, options...), "-z", "--get", key)...)
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", nil
	}
	return strings.TrimSuffix(out, "\x00"), err
}

// lastFetch is the newest FETCH_HEAD, from any remote: each checkout writes
// its own, while the remote refs they update are shared.
func lastFetch(common string) time.Time {
	dirs := []string{common}
	entries, _ := os.ReadDir(filepath.Join(common, "worktrees"))
	for _, e := range entries {
		dirs = append(dirs, filepath.Join(common, "worktrees", e.Name()))
	}
	var newest time.Time
	for _, dir := range dirs {
		if info, err := os.Stat(filepath.Join(dir, "FETCH_HEAD")); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime()
		}
	}
	return newest
}
