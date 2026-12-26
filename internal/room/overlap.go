package room

import (
	"sort"

	"agentfirehose/internal/workspacegraph"
)

// overlap is one path that several worktrees have changed separately.
type overlap struct {
	Path string
	// Uncommitted is the most uncommitted sides any two of them have: 2, 1 or 0.
	Uncommitted int
	By          []participant
}

type participant struct {
	Worktree    int // index into UnmergedRepo.Worktrees
	Status      string
	Uncommitted bool
}

// overlaps finds paths that two worktrees have both changed, counting only
// work the other one does not already have. A branch stacked on another shares
// its commits, as do two branches built on the same unmerged one, and those
// shared commits are not two people changing a file. The result says "also
// changed by", never that a merge will conflict.
func overlaps(repo workspacegraph.UnmergedRepo) []overlap {
	files := filesByPath(repo)
	type found struct {
		uncommitted int
		by          map[int]bool
	}
	byPath := map[string]*found{}
	for a := range repo.Worktrees {
		for b := a + 1; b < len(repo.Worktrees); b++ {
			for path, level := range between(repo, files, a, b) {
				hit := byPath[path]
				if hit == nil {
					hit = &found{by: map[int]bool{}}
					byPath[path] = hit
				}
				hit.uncommitted = max(hit.uncommitted, level)
				hit.by[a], hit.by[b] = true, true
			}
		}
	}
	out := make([]overlap, 0, len(byPath))
	for path, hit := range byPath {
		o := overlap{Path: path, Uncommitted: hit.uncommitted}
		for i := range repo.Worktrees {
			if hit.by[i] {
				o.By = append(o.By, participant{Worktree: i, Status: files[i][path].Status, Uncommitted: files[i][path].Uncommitted})
			}
		}
		out = append(out, o)
	}
	// A file many worktrees touch is usually shared paperwork, so it goes last
	// among equals.
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Uncommitted != b.Uncommitted {
			return a.Uncommitted > b.Uncommitted
		}
		if len(a.By) != len(b.By) {
			return len(a.By) < len(b.By)
		}
		return a.Path < b.Path
	})
	return out
}

func filesByPath(repo workspacegraph.UnmergedRepo) []map[string]workspacegraph.UnmergedFile {
	files := make([]map[string]workspacegraph.UnmergedFile, len(repo.Worktrees))
	for i, w := range repo.Worktrees {
		files[i] = map[string]workspacegraph.UnmergedFile{}
		for _, f := range w.Files {
			files[i][f.Path] = f
		}
	}
	return files
}

// between finds the paths worktrees a and b, a < b, have both changed, and on
// how many of the two sides each is uncommitted. Without shared commits, or
// when the pair could not be read, every changed file counts: a possible
// overlap is shown rather than dropped.
func between(repo workspacegraph.UnmergedRepo, files []map[string]workspacegraph.UnmergedFile, a, b int) map[string]int {
	out := map[string]int{}
	since, shared := repo.Diverged[[2]int{a, b}]
	for path, fa := range files[a] {
		fb, ok := files[b][path]
		if !ok || shared && !(fa.Uncommitted || since[0][path]) || shared && !(fb.Uncommitted || since[1][path]) {
			continue
		}
		level := 0
		if fa.Uncommitted {
			level++
		}
		if fb.Uncommitted {
			level++
		}
		out[path] = level
	}
	return out
}
