package workspacegraph

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Elsewhere is one file another worktree has changed.
type Elsewhere struct {
	Worktree int // index into UnmergedRepo.Worktrees
	File     UnmergedFile
}

// At is the index of the worktree whose checkout is root, or -1.
func (r UnmergedRepo) At(root string) int {
	for i, w := range r.Worktrees {
		if w.Root == root {
			return i
		}
	}
	return -1
}

// ChangedElsewhere lists what other worktrees have changed at path, a file or
// a directory relative to the checkout. Worktree self need not have changed it.
// Commits self already has do not count. When it cannot be known which commits
// two worktrees share, the change is listed: a possible one is shown rather
// than dropped.
func (r UnmergedRepo) ChangedElsewhere(self int, path string) []Elsewhere {
	var out []Elsewhere
	for i, w := range r.Worktrees {
		if i == self {
			continue
		}
		pair, side := [2]int{self, i}, 1
		if i < self {
			pair, side = [2]int{i, self}, 0
		}
		since, shared := r.Diverged[pair]
		for _, f := range w.Files {
			if Under(f.Path, path) && (f.Uncommitted || !shared || since[side][f.Path]) {
				out = append(out, Elsewhere{Worktree: i, File: f})
			}
		}
	}
	return out
}

// Under reports whether file is path or lies below it. "." holds every file.
func Under(file, path string) bool {
	return path == "." || file == path || strings.HasPrefix(file, path+"/")
}

// LocatePath finds the checkout holding path and path's name within it, with
// forward slashes. The path need not exist. A symlink is named as itself, as
// Git tracks it, unless it leads to a directory.
func LocatePath(path string) (root, rel string, err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	dir, rest := path, ""
	for {
		if info, e := os.Stat(dir); e == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", "", errors.New("not in a Git checkout")
		}
		dir, rest = parent, filepath.Join(filepath.Base(dir), rest)
	}
	if dir, err = canonical(dir); err != nil {
		return "", "", err
	}
	layout, err := locateGit(dir)
	if err != nil {
		return "", "", err
	}
	if layout.top == "" {
		return "", "", errors.New("not in a Git checkout")
	}
	rel, err = filepath.Rel(layout.top, filepath.Join(dir, rest))
	return layout.top, filepath.ToSlash(rel), err
}
