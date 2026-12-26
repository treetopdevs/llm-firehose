package room

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"agentfirehose/internal/client"
	"agentfirehose/internal/config"
	"agentfirehose/internal/workspacegraph"
)

const (
	usage = `usage: firehose room COMMAND

On your own machine, with no network:
  preview [--as NAME] [--json] [--all] [PATH]
                            files changed in several of your worktrees, and what a room would see

In a room:
  join                      join with an invitation, pasted when asked
  share [--as NAME] [--yes] [PATH]
                            show what a repository would send, then share it
  run                       keep the room up to date (leave it running)
  status [--all]            who else has changed files that you have changed
  unshare [PATH|NAME]       stop sharing a repository and remove it from the host
  leave [--force]           stop sharing everything and forget the room

As its host:
  host [--addr IP:PORT] [--relay RELAY]
                            run the room on this machine: on a Tailscale address,
                            or through a relay for people without Tailscale
  invite NAME               print an invitation for one person on one machine
  revoke NAME               withdraw it and remove what they shared
  members                   list who has an invitation

On a server with a public address, for rooms without Tailscale:
  relay --addr IP:PORT [--for KEY]
                            pass connections to those rooms, unable to read them`

	// previewTimeout bounds one reading; each Git command has its own limit.
	previewTimeout = 60 * time.Second
	// activityTimeout bounds the daemon request: who is active is a detail.
	activityTimeout = 15 * time.Second
	// recentActivity is how long an agent still counts as active in a worktree.
	recentActivity = 24 * time.Hour
	// shownGroups and shownFiles bound the list without --all.
	shownGroups = 10
	shownFiles  = 5
)

// sourceName is what an agent source may look like. Imported events can claim
// any source, including one that is really a path.
var sourceName = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)

// Env is what a command may use of the machine it runs on.
type Env struct {
	Config         config.Config
	Home           string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Command runs `firehose room`.
func Command(env Env, args []string) error {
	commands := map[string]func(Env, []string) error{
		"preview": preview,
		"join":    join, "share": shareRepo, "run": runRoom, "status": status, "unshare": unshare, "leave": leave,
		"host": hostRoom, "invite": invite, "revoke": revoke, "members": members, "relay": relayRoom,
	}
	if len(args) > 0 {
		if run := commands[args[0]]; run != nil {
			if err := run(env, args[1:]); !errors.Is(err, flag.ErrHelp) {
				return err
			}
			return nil
		}
	}
	return errors.New(usage)
}

// parse reads flags and at most limit arguments.
func parse(env Env, fs *flag.FlagSet, args []string, limit int) error {
	fs.SetOutput(env.Stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > limit {
		return errors.New(usage)
	}
	return nil
}

func preview(env Env, args []string) error {
	fs := flag.NewFlagSet("room preview", flag.ContinueOnError)
	project := fs.String("as", "", "project name (default: the main checkout's directory name)")
	asJSON := fs.Bool("json", false, "print exactly what a room would receive")
	all := fs.Bool("all", false, "list every overlapping file")
	if err := parse(env, fs, args, 1); err != nil {
		return err
	}
	path := cmp.Or(fs.Arg(0), ".")
	ctx, cancel := context.WithTimeout(context.Background(), previewTimeout)
	defer cancel()
	now := time.Now()
	// Only --json shows who is active, and a daemon with a long history can
	// take seconds to answer, so it is asked then and while Git runs.
	var active func() activity
	if *asJSON {
		active = func() activity { return recentAgents(ctx, env.Config, now) }
	}
	r, err := read(ctx, path, *project, active)
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(env.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(r.snapshot)
	}
	_, err = io.WriteString(env.Stdout, report(r.repo, r.snapshot, r.hidden, now, *all))
	return err
}

// reading is one repository with its ignore file applied, and what would be
// shared of it.
type reading struct {
	repo     workspacegraph.UnmergedRepo
	hidden   map[string]int
	snapshot Snapshot
}

// read is the only way a Snapshot is made, so a preview and a room cannot
// differ. active is asked while Git runs; nil means unknown.
func read(ctx context.Context, path, project string, active func() activity) (reading, error) {
	agents := make(chan activity, 1)
	if active != nil {
		go func() { agents <- active() }()
	} else {
		agents <- nil
	}
	repo, err := workspacegraph.Unmerged(ctx, path)
	if err != nil {
		return reading{}, err
	}
	repo, hidden, err := hide(repo)
	if err != nil {
		return reading{}, err
	}
	if project == "" {
		name := repo.Root
		if filepath.Base(name) == ".git" {
			name = filepath.Dir(name)
		}
		project = defaultProject(filepath.Base(name))
	}
	snapshot, err := newSnapshot(repo, project, hidden, <-agents)
	return reading{repo, hidden, snapshot}, err
}

// recentAgents asks a loopback daemon which agents were lately active in which
// checkout. It takes the source and the time and nothing else. nil is unknown.
func recentAgents(ctx context.Context, cfg config.Config, now time.Time) activity {
	host, _, err := net.SplitHostPort(cfg.DaemonAddr)
	if err != nil {
		return nil
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, activityTimeout)
	defer cancel()
	worktrees, err := client.New("http://" + cfg.DaemonAddr).Worktrees(ctx)
	if err != nil {
		return nil
	}
	return agentsByRoot(worktrees, now)
}

func agentsByRoot(worktrees []client.Worktree, now time.Time) activity {
	out := activity{}
	for _, w := range worktrees {
		if w.Label == "" {
			continue
		}
		latest := map[string]time.Time{}
		for _, a := range out[w.Label] {
			latest[a.Source] = a.LastActivity
		}
		for _, s := range w.Sessions {
			if !sourceName.MatchString(s.Source) || now.Sub(s.LastTime) > recentActivity {
				continue
			}
			if at := s.LastTime.UTC().Truncate(time.Second); at.After(latest[s.Source]) {
				latest[s.Source] = at
			}
		}
		if len(latest) == 0 {
			continue
		}
		agents := make([]Agent, 0, len(latest))
		for source, at := range latest {
			agents = append(agents, Agent{Source: source, LastActivity: at})
		}
		sort.Slice(agents, func(i, j int) bool {
			if !agents[i].LastActivity.Equal(agents[j].LastActivity) {
				return agents[i].LastActivity.After(agents[j].LastActivity)
			}
			return agents[i].Source < agents[j].Source
		})
		out[w.Label] = agents
	}
	return out
}

func report(repo workspacegraph.UnmergedRepo, s Snapshot, hidden map[string]int, now time.Time, all bool) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }

	files, uncommitted, held := 0, 0, 0
	for _, w := range s.Worktrees {
		files += len(w.Files)
		for _, f := range w.Files {
			if f.Uncommitted {
				uncommitted++
			}
		}
	}
	for _, n := range hidden {
		held += n
	}
	line("%s: %s with unmerged work, of %d", s.Project, count(len(s.Worktrees), "worktree"), len(repo.Worktrees))
	if repo.DefaultRef == "" {
		line("  No origin/main here, so committed work is unknown. Only uncommitted files are compared.")
	} else if repo.LastFetch.IsZero() {
		line("  Compared with %s, last git fetch unknown", printable(repo.DefaultRef))
	} else {
		line("  Compared with %s, last git fetch %s ago", printable(repo.DefaultRef), age(now.Sub(repo.LastFetch)))
	}
	for _, w := range repo.Worktrees {
		switch {
		case w.Err != nil:
			line("  Could not read %s: %s", printable(w.Root), printable(w.Err.Error()))
		case w.Partial:
			line("  Some untracked files in %s could not be listed", printable(w.Root))
		case repo.DefaultRef != "" && !w.CommittedKnown && w.Head != "":
			line("  %s shares no known history with %s, so its commits are unknown", printable(w.Root), printable(repo.DefaultRef))
		}
	}
	line("")

	found := overlaps(repo)
	if len(found) == 0 {
		line("No file is changed in more than one worktree, as far as this can see.")
	} else {
		line("Changed in more than one worktree: %s", count(len(found), "file"))
		groups := groupBySharers(found)
		for i, group := range groups {
			if i == shownGroups && !all {
				line("  ... and %s, listed with --all", count(len(groups)-i, "more group"))
				break
			}
			var names []string
			for _, p := range group[0].By {
				names = append(names, name(repo.Worktrees[p.Worktree]))
			}
			line("  %s", strings.Join(names, "  +  "))
			for j, o := range group {
				if j == shownFiles && !all {
					line("    ... and %s, listed with --all", count(len(group)-j, "more file"))
					break
				}
				line("    %s (%s)", printable(o.Path), sides(o))
			}
		}
		line("This means changed separately, not that a merge will conflict.")
	}
	line("")
	line("A room would receive %s (%d uncommitted), branch names, commit ids and which agents were active.", count(files, "file name"), uncommitted)
	if held > 0 {
		line("%s kept back by %s.", count(held, "file name"), IgnoreFile)
	}
	line("Nothing was sent. See the exact data with `firehose room preview --json`.")
	return b.String()
}

// groupBySharers puts files changed by the same worktrees together, keeping the
// order of the first file of each group.
func groupBySharers(found []overlap) [][]overlap {
	var groups [][]overlap
	at := map[string]int{}
	for _, o := range found {
		key := ""
		for _, p := range o.By {
			key += fmt.Sprint(p.Worktree, " ")
		}
		i, ok := at[key]
		if !ok {
			i = len(groups)
			at[key] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], o)
	}
	return groups
}

// sides says how much of an overlap is still uncommitted.
func sides(o overlap) string {
	uncommitted := 0
	for _, p := range o.By {
		if p.Uncommitted {
			uncommitted++
		}
	}
	switch uncommitted {
	case 0:
		return "committed"
	case len(o.By):
		return "uncommitted"
	}
	return fmt.Sprintf("uncommitted in %d of %d", uncommitted, len(o.By))
}

// name is how a person tells their own worktrees apart.
func name(w workspacegraph.UnmergedWorktree) string {
	dir := printable(filepath.Base(w.Root))
	if w.Branch == "" {
		return "detached HEAD in " + dir
	}
	return printable(w.Branch) + " in " + dir
}

func count(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d days", int(d.Hours()/24))
}
