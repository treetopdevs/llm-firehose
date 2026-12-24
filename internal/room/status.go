package room

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"agentfirehose/internal/workspacegraph"
)

// staleAfter is how old someone's data may be before it is pointed out. It
// allows for a missed heartbeat and a slow repository.
const staleAfter = 5 * time.Minute

// oldFetch is how long after a git fetch merged work may well look unmerged.
const oldFetch = 24 * time.Hour

// peer is one other member's snapshot of a repository.
type peer struct {
	member     string
	age        time.Duration
	worktrees  int
	incomplete bool // some of their work was not shared or not readable
	fetched    time.Time
}

// theirs is one worktree of another member, and what of yours it touches.
type theirs struct {
	peer
	worktree Worktree
	overlaps []shared
}

// shared is one path both sides have changed.
type shared struct {
	path        string
	uncommitted int // sides on which it is uncommitted: 2, 1 or 0
	yours       []yours
}

type yours struct {
	worktree    string
	uncommitted bool
}

// others compares one local repository with everyone else's snapshots of it.
// The first commit says which those are, whatever each person calls it.
func others(ctx context.Context, repo workspacegraph.UnmergedRepo, state stateFile, now time.Time) ([]peer, []theirs, error) {
	var peers []peer
	var rows []theirs
	var worktrees []workspacegraph.UnmergedWorktree
	for _, m := range state.Board.Members {
		if m.Name == state.Board.You {
			continue
		}
		for _, b := range m.Snapshots {
			p := peer{
				member: m.Name, age: time.Duration(b.AgeSeconds)*time.Second + max(0, now.Sub(state.FetchedAt)),
				worktrees: len(b.Snapshot.Worktrees), incomplete: b.Snapshot.Partial,
			}
			if repo.RootCommit == "" || repo.RootCommit != b.Snapshot.RootCommit || p.age > keepFor {
				continue
			}
			if at := b.Snapshot.LastFetchAt; at != nil {
				p.fetched = *at
			}
			for _, w := range b.Snapshot.Worktrees {
				p.incomplete = p.incomplete || w.Partial || !w.CommittedKnown && w.Head != ""
			}
			peers = append(peers, p)
			for _, w := range b.Snapshot.Worktrees {
				rows = append(rows, theirs{peer: p, worktree: w})
				files := make([]workspacegraph.UnmergedFile, 0, len(w.Files))
				for _, f := range w.Files {
					files = append(files, workspacegraph.UnmergedFile{Path: f.Path, Status: f.Status, Committed: !f.Uncommitted, Uncommitted: f.Uncommitted})
				}
				worktrees = append(worktrees, workspacegraph.UnmergedWorktree{Branch: w.Branch, Head: w.Head, Files: files})
			}
		}
	}
	if len(rows) == 0 {
		return peers, nil, nil
	}
	own := len(repo.Worktrees)
	all, err := workspacegraph.WithOthers(ctx, repo, worktrees)
	if err != nil {
		return nil, nil, err
	}
	files := filesByPath(all)
	for i := range rows {
		byPath := map[string]*shared{}
		for a := range own {
			for path, level := range between(all, files, a, own+i) {
				hit := byPath[path]
				if hit == nil {
					hit = &shared{path: path}
					byPath[path] = hit
				}
				hit.uncommitted = max(hit.uncommitted, level)
				hit.yours = append(hit.yours, yours{name(repo.Worktrees[a]), files[a][path].Uncommitted})
			}
		}
		for _, hit := range byPath {
			rows[i].overlaps = append(rows[i].overlaps, *hit)
		}
		found := rows[i].overlaps
		sort.Slice(found, func(a, b int) bool {
			if found[a].uncommitted != found[b].uncommitted {
				return found[a].uncommitted > found[b].uncommitted
			}
			return found[a].path < found[b].path
		})
	}
	return peers, rows, nil
}

func status(env Env, args []string) error {
	flags := flag.NewFlagSet("room status", flag.ContinueOnError)
	all := flags.Bool("all", false, "list every worktree and file")
	if err := parse(env, flags, args, 0); err != nil {
		return err
	}
	dir := roomDir(env.Home)
	m, err := loadMember(dir)
	if err != nil {
		return err
	}
	var state stateFile
	if err := load(dir, statePath, &state); errors.Is(err, fs.ErrNotExist) {
		return errors.New("nothing heard from the room yet: start `firehose room run` and leave it running")
	} else if err != nil {
		return err
	}
	now := time.Now()
	if now.Sub(state.FetchedAt) > keepFor {
		return errors.Join(forgetOld(dir, now), fmt.Errorf("the last copy of the room was over %s old and is gone: start `firehose room run`", age(keepFor)))
	}
	if old := now.Sub(state.FetchedAt); old > staleAfter {
		fmt.Fprintf(env.Stdout, "Last heard from the room %s ago. Is `firehose room run` running, and the host awake?\n\n", age(old))
	}
	if len(m.Shares) == 0 {
		fmt.Fprintln(env.Stdout, "You share nothing, so there is nothing to compare: `firehose room share PATH`.")
	}
	ctx, cancel := context.WithTimeout(context.Background(), previewTimeout)
	defer cancel()
	for _, s := range m.Shares {
		repo, err := workspacegraph.Unmerged(ctx, s.Root)
		if err != nil {
			fmt.Fprintf(env.Stdout, "%s: %s\n\n", s.Project, printable(err.Error()))
			continue
		}
		if repo.RootCommit != s.RootCommit {
			fmt.Fprintf(env.Stdout, "%s: %s is not the repository you agreed to share.\n\n", s.Project, printable(s.Root))
			continue
		}
		peers, rows, err := others(ctx, repo, state, now)
		if err != nil {
			return err
		}
		unread := 0
		for _, w := range repo.Worktrees {
			if w.Err != nil || w.Partial || !w.CommittedKnown && w.Head != "" {
				unread++
			}
		}
		fmt.Fprintln(env.Stdout, statusText(s.Project, peers, rows, unread, repo.LastFetch, now, *all))
	}
	return nil
}

// forgetOld removes a copy of the room that has expired, unless a newer one has
// been saved meanwhile.
func forgetOld(dir string, now time.Time) error {
	unlock, err := lock(dir, memberPath)
	if err != nil {
		return err
	}
	defer unlock()
	var state stateFile
	if err := load(dir, statePath, &state); err != nil || now.Sub(state.FetchedAt) <= keepFor {
		return nil
	}
	return forget(dir, statePath)
}

// statusText describes one repository. unread counts your own worktrees that
// could not be read in full.
func statusText(project string, peers []peer, rows []theirs, unread int, fetched, now time.Time, all bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("%s", project)
	if len(peers) == 0 {
		line("  Nobody else shares this repository yet.")
	}
	quiet := 0
	for _, r := range rows {
		w := r.worktree
		if len(r.overlaps) == 0 && !all {
			quiet++
			continue
		}
		about := []string{r.member, printable(w.Branch)}
		if w.Branch == "" {
			about[1] = "unnamed branch"
		}
		for _, a := range w.Agents {
			about = append(about, fmt.Sprintf("%s active %s ago", printable(a.Source), age(max(0, now.Sub(a.LastActivity)))))
		}
		line("  %s", strings.Join(about, " · "))
		for i, o := range r.overlaps {
			if i == shownFiles && !all {
				line("    ... and %s, listed with --all", count(len(r.overlaps)-i, "more file"))
				break
			}
			var mine []string
			for _, y := range o.yours {
				state := "committed"
				if y.uncommitted {
					state = "uncommitted"
				}
				mine = append(mine, state+" on "+y.worktree)
			}
			line("    Also changed by you: %s (you: %s)", printable(o.path), strings.Join(mine, ", "))
		}
	}
	if quiet > 0 {
		line("  %s from others with nothing you have changed too", count(quiet, "worktree"))
	}
	// These hold whether or not there was an overlap to list.
	for _, p := range peers {
		if p.worktrees == 0 && !p.incomplete {
			line("  %s has no unmerged work here.", p.member)
		}
		if p.incomplete {
			line("  Some of %s's files were not shared or could not be read, so an overlap may be missing.", p.member)
		}
		if p.age > staleAfter {
			line("  Last heard from %s %s ago.", p.member, age(p.age))
		}
		if old := now.Sub(p.fetched); !p.fetched.IsZero() && old > oldFetch {
			line("  %s last ran git fetch %s ago, so work merged since may still be listed.", p.member, age(old))
		}
	}
	if old := now.Sub(fetched); !fetched.IsZero() && old > oldFetch {
		line("  You last ran git fetch %s ago, so work merged since may still be listed.", age(old))
	}
	if unread > 0 {
		line("  %s of yours could not be read in full, so an overlap may be missing.", count(unread, "worktree"))
	}
	return b.String()
}
