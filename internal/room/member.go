package room

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"agentfirehose/internal/room/link"
	"agentfirehose/internal/workspacegraph"
)

const (
	// checkEvery is how often a shared repository is read, and fetchEvery how
	// often the room is, so a change is seen within 20 seconds. An unchanged
	// repository is sent every heartbeat, so that others can tell it is current.
	checkEvery = 10 * time.Second
	fetchEvery = 5 * time.Second
	heartbeat  = 60 * time.Second
	// restFactor keeps reading a large repository to a tenth of the time.
	restFactor  = 9
	longestRest = 4 * time.Minute // under staleAfter

	requestTimeout = 20 * time.Second
	// listed is how many file names `share` prints before asking.
	listed   = 100
	maxBoard = maxMembers*maxProjects*maxSnapshot + 1<<20
)

var errNotTheHost = errors.New("that machine is not the host you were invited by")

// errWithdraw marks a repository that must come off the host, not only pause.
var errWithdraw = errors.New("no longer shared")

var errRevoked = errors.New("the host no longer accepts your key; ask for a new invitation, then `firehose room leave --force`")

// remote is the host as one member sees it.
type remote struct {
	addr, key string
	where     string // how the host is reached, for messages
	http      *http.Client
	transport *http.Transport
	link      *link.Dialer        // nil unless through a relay
	have      map[string]Snapshot // by id, from the last board
}

func newRemote(m memberFile) *remote {
	// A proxy or a redirect would take the key and file names elsewhere.
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13,
			// No authority vouches for a room. The invitation says which key
			// the host has, and TLS proves that the other end holds it,
			// before anything is sent.
			InsecureSkipVerify: true,
			VerifyConnection: func(c tls.ConnectionState) error {
				if key, ok := c.PeerCertificates[0].PublicKey.(ed25519.PublicKey); ok && m.Host != "" && base64.RawURLEncoding.EncodeToString(key) == m.Host {
					return nil
				}
				return errNotTheHost
			},
		},
	}
	return &remote{addr: m.Addr, key: m.Key, where: m.where(), transport: transport, http: &http.Client{
		Timeout:       requestTimeout,
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (r *remote) close() {
	r.http.CloseIdleConnections()
	if r.link != nil {
		r.link.Close()
	}
}

func (r *remote) call(ctx context.Context, method, path string, body []byte) ([]byte, error) {
	if _, err := roomAddr(r.addr); err != nil { // member.json may have been edited
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://"+r.addr+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+r.key)
	if method == http.MethodGet && len(r.have) > 0 {
		req.Header.Set(haveHeader, strings.Join(slices.Sorted(maps.Keys(r.have)), ","))
	}
	resp, err := r.http.Do(req)
	if err != nil {
		if r.link != nil {
			r.link.Drop() // the path may have gone; the next starts at the relay
			return nil, fmt.Errorf("cannot reach the host %s (is it running?): %w", r.where, errors.Unwrap(err))
		}
		return nil, fmt.Errorf("cannot reach the host %s (is it running, and allowed through its firewall?): %w", r.where, errors.Unwrap(err))
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return nil, errRevoked
	case resp.StatusCode/100 != 2:
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return nil, fmt.Errorf("the host answered %d: %s", resp.StatusCode, printable(strings.TrimSpace(string(text))))
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBoard+1))
	if err != nil && r.link != nil {
		r.link.Drop()
	}
	if err == nil && len(data) > maxBoard {
		err = errors.New("the host's answer is too large")
	}
	return data, err
}

// board fetches the room. What does not check out is left out: a host is
// trusted to show who is there, not to choose what reaches Git or a terminal.
func (r *remote) board(ctx context.Context) (Board, error) {
	data, err := r.call(ctx, http.MethodGet, "/v1/board", nil)
	if err != nil {
		return Board{}, err
	}
	var b Board
	if err := json.Unmarshal(data, &b); err != nil || b.SchemaVersion != schemaVersion || !memberName.MatchString(b.You) {
		return Board{}, errors.New("the host's answer is not a room this version of Firehose knows")
	}
	b.Members = b.Members[:min(len(b.Members), maxMembers)]
	b.Members = slices.DeleteFunc(b.Members, func(m BoardMember) bool { return !memberName.MatchString(m.Name) })
	for i := range b.Members {
		m := &b.Members[i]
		m.Snapshots = m.Snapshots[:min(len(m.Snapshots), maxProjects)]
		for j, s := range m.Snapshots {
			if s.Snapshot.SchemaVersion == 0 {
				m.Snapshots[j].Snapshot = r.have[s.ID] // or nothing, which is dropped below
			}
		}
		m.Snapshots = slices.DeleteFunc(m.Snapshots, func(s BoardSnapshot) bool { return s.AgeSeconds < 0 || s.Snapshot.check() != nil })
	}
	return b, nil
}

func (r *remote) withdraw(ctx context.Context, project string) error {
	path := "/v1/snapshots"
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	_, err := r.call(ctx, http.MethodDelete, path, nil)
	return err
}

func join(env Env, args []string) error {
	if err := parse(env, flag.NewFlagSet("room join", flag.ContinueOnError), args, 0); err != nil {
		// Not repeated: an argument here is probably the invitation.
		return errors.New("run `firehose room join` on its own and paste the invitation when asked, so the key stays out of your shell history")
	}
	dir := roomDir(env.Home)
	if m, err := loadMember(dir); err == nil {
		return fmt.Errorf("already in the room %s as %s; `firehose room leave` first", m.where(), printable(m.Name))
	} else if !errors.Is(err, errNotJoined) {
		return err
	}
	fmt.Fprint(env.Stdout, "Paste the invitation: ")
	line, err := bufio.NewReader(io.LimitReader(env.Stdin, 4096)).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	m, err := parseInvitation(line)
	if err != nil {
		return err
	}
	// On the host's own machine the room is right here.
	if h, err := loadHost(dir); err == nil && len(h.Identity) == ed25519.SeedSize && hostKey(h.Identity) == m.Host {
		m.Addr, m.Relay = h.Addr, ""
	}
	host, err := connect(m, false)
	if err != nil {
		return err
	}
	defer host.close()
	b, err := host.board(context.Background())
	if errors.Is(err, errRevoked) {
		return errors.New("the host does not know that invitation; ask for a new one")
	}
	if err != nil {
		return err
	}
	m.Name = b.You
	unlock, err := lock(dir, memberPath)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := loadMember(dir); !errors.Is(err, errNotJoined) {
		return errors.New("already in a room; `firehose room leave` first")
	}
	if err := save(dir, memberPath, m); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "\nYou are %s. Nothing is shared yet.\nNext: `firehose room share PATH` for a repository, then leave `firehose room run` running.\n", m.Name)
	return nil
}

func shareRepo(env Env, args []string) error {
	fs := flag.NewFlagSet("room share", flag.ContinueOnError)
	project := fs.String("as", "", "project name (default: the main checkout's directory name)")
	yes := fs.Bool("yes", false, "share without asking")
	if err := parse(env, fs, args, 1); err != nil {
		return err
	}
	dir := roomDir(env.Home)
	m, err := loadMember(dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), previewTimeout)
	defer cancel()
	r, err := read(ctx, cmp.Or(fs.Arg(0), "."), *project, nil)
	if err != nil {
		return err
	}
	next := share{Root: r.repo.Root, Project: r.snapshot.Project, RootCommit: r.snapshot.RootCommit, OriginHash: hashKey(r.repo.Origin)}
	if next.RootCommit == "" {
		return errors.New("cannot tell which repository this is: sharing needs an origin with a main branch, fetched in full (`git fetch --unshallow`)")
	}
	add := func(m *memberFile) error {
		for _, s := range m.Shares {
			if s.Root == next.Root {
				return fmt.Errorf("already shared as %s", s.Project)
			}
			if s.Project == next.Project {
				return fmt.Errorf("%s already names another repository you share; choose a name with --as", next.Project)
			}
		}
		if len(m.Shares) == maxProjects {
			return fmt.Errorf("a member can share %d repositories", maxProjects)
		}
		m.Shares = append(m.Shares, next)
		return nil
	}
	if trial := m; add(&trial) != nil {
		return add(&trial)
	}
	fmt.Fprint(env.Stdout, fileList(r.snapshot))
	fmt.Fprintf(env.Stdout, "All of it, with who is active: firehose room preview --json --as %s %q\n\n", next.Project, printable(next.Root))
	fmt.Fprint(env.Stdout, report(r.repo, r.snapshot, r.hidden, time.Now(), false))
	fmt.Fprintf(env.Stdout, "\nSharing sends that, and later changes to it, to the host %s, for everyone in the room.\nIt covers every worktree of this repository, including ones you add later.\n", m.where())
	if !*yes {
		fmt.Fprint(env.Stdout, "Share it? [y/N] ")
		answer, _ := bufio.NewReader(io.LimitReader(env.Stdin, 64)).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("not shared")
		}
	}
	// Reading and answering took a while, so start from the current file.
	if err := editMember(dir, m.Key, add); err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Shared as %s. It is sent while `firehose room run` is running.\n", next.Project)
	return nil
}

// editMember changes member.json, provided it is still the same membership.
func editMember(dir, key string, edit func(*memberFile) error) error {
	unlock, err := lock(dir, memberPath)
	if err != nil {
		return err
	}
	defer unlock()
	return editLocked(dir, key, edit)
}

// editLocked is editMember for a caller that already holds the lock.
func editLocked(dir, key string, edit func(*memberFile) error) error {
	m, err := loadMember(dir)
	if err != nil {
		return err
	}
	if m.Key != key {
		return errors.New("you have joined another room meanwhile")
	}
	if err := edit(&m); err != nil {
		return err
	}
	return save(dir, memberPath, m)
}

func unshare(env Env, args []string) error {
	fs := flag.NewFlagSet("room unshare", flag.ContinueOnError)
	if err := parse(env, fs, args, 1); err != nil {
		return err
	}
	dir := roomDir(env.Home)
	m, err := loadMember(dir)
	if err != nil {
		return err
	}
	arg := cmp.Or(fs.Arg(0), ".")
	at := slices.IndexFunc(m.Shares, func(s share) bool { return s.Project == arg })
	if at < 0 {
		// A path still works when the repository itself is gone.
		if abs, err := filepath.Abs(arg); err == nil {
			if real, err := filepath.EvalSymlinks(abs); err == nil {
				abs = real
			}
			// share went by the main checkout, wherever this worktree lies.
			if root, err := workspacegraph.MainRoot(context.Background(), abs); err == nil {
				abs = root
			}
			at = slices.IndexFunc(m.Shares, func(s share) bool {
				return abs == s.Root || strings.HasPrefix(abs, s.Root+string(filepath.Separator))
			})
		}
	}
	if at < 0 {
		var names []string
		for _, s := range m.Shares {
			names = append(names, s.Project)
		}
		return fmt.Errorf("%q is not shared; shared now: %s", arg, cmp.Or(strings.Join(names, ", "), "nothing"))
	}
	gone := m.Shares[at]
	// Held until the host has answered, so that sharing again comes after.
	unlock, err := lock(dir, memberPath)
	if err != nil {
		return err
	}
	defer unlock()
	if err := editLocked(dir, m.Key, func(m *memberFile) error {
		m.Shares = slices.DeleteFunc(m.Shares, func(s share) bool { return s == gone })
		return nil
	}); err != nil {
		return err
	}
	host, err := connect(m, false)
	if err == nil {
		defer host.close()
		err = host.withdraw(context.Background(), gone.Project)
	}
	if err != nil && !errors.Is(err, errRevoked) {
		return fmt.Errorf("%s is no longer sent, but the host still has the last copy: %w. `firehose room run` removes it once the host answers; otherwise it expires within %s", gone.Project, err, age(keepFor))
	}
	fmt.Fprintf(env.Stdout, "%s is no longer shared, and the host has removed it.\n", gone.Project)
	return nil
}

func leave(env Env, args []string) error {
	fs := flag.NewFlagSet("room leave", flag.ContinueOnError)
	force := fs.Bool("force", false, "forget the room even if the host cannot be told")
	if err := parse(env, fs, args, 0); err != nil {
		return err
	}
	dir := roomDir(env.Home)
	// Held to the end: nothing may be shared, sent or joined half way.
	unlock, err := lock(dir, memberPath)
	if err != nil {
		return err
	}
	defer unlock()
	m, err := loadMember(dir)
	if err != nil {
		return err
	}
	if err := editLocked(dir, m.Key, func(m *memberFile) error { m.Shares = []share{}; return nil }); err != nil {
		return err
	}
	host, told := connect(m, false)
	if told == nil {
		defer host.close()
		told = host.withdraw(context.Background(), "")
	}
	if told != nil && !errors.Is(told, errRevoked) && !*force {
		return fmt.Errorf("nothing is sent any more, but the host still has the last copy: %w. Try again when it answers, or use --force and let it expire within %s", told, age(keepFor))
	}
	if err := errors.Join(forget(dir, memberPath), forget(dir, statePath)); err != nil {
		return err
	}
	if told != nil && !errors.Is(told, errRevoked) {
		fmt.Fprintf(env.Stdout, "You have left. The host could not be told, so it shows your last copy for up to %s.\n", age(keepFor))
		return nil
	}
	fmt.Fprintln(env.Stdout, "You have left, and the host has removed what you shared.")
	return nil
}

// runner keeps one member and the host up to date.
type runner struct {
	env  Env
	dir  string
	now  func() time.Time
	sent map[string]sent   // by project
	last map[string]string // problems found by the last send, by project
	// as is the membership last used, needed to clean up after leaving.
	as   memberFile
	open *remote // to the host of as; a relayed one takes seconds to set up
	// cleared are projects that may be on the host: this run has read them, and
	// they were what was agreed to since. A failure to withdraw one is retried
	// by every fetch, even when the repository can no longer be read.
	cleared map[string]bool
	due     map[string]time.Time // when to read each project again
	have    map[string]Snapshot  // the last board, which the host need not repeat

	agents   activity
	agentsAt time.Time
}

type sent struct {
	body string
	at   time.Time
}

func newRunner(env Env) *runner {
	return &runner{env: env, dir: roomDir(env.Home), now: func() time.Time { return time.Now().Round(0) }, sent: map[string]sent{}, cleared: map[string]bool{}, due: map[string]time.Time{}}
}

// host is the connection to the room, kept between rounds.
func (r *runner) host() (*remote, error) {
	if r.open == nil {
		open, err := connect(r.as, true)
		if err != nil {
			return nil, err
		}
		r.open = open
	}
	return r.open, nil
}

func (r *runner) close() {
	if r.open != nil {
		r.open.close()
		r.open = nil
	}
}

// path says how a relayed room is being reached, or "" for any other.
func (r *runner) path() string {
	if r.open == nil || r.open.link == nil {
		return ""
	}
	return r.open.link.Path()
}

// send reads every shared repository that is due and sends what changed. A
// problem is worth telling the user about but may pass; an error is final.
func (r *runner) send(ctx context.Context) (problems map[string]string, err error) {
	problems = map[string]string{}
	m, err := loadMember(r.dir)
	if err != nil {
		return nil, err
	}
	if r.as.Key != m.Key {
		r.close()
		r.have = nil // another room must not learn what the last one held
	}
	r.as = m
	host, err := r.host()
	if err != nil {
		return nil, err
	}
	defer host.http.CloseIdleConnections()
	if r.now().Sub(r.agentsAt) >= heartbeat {
		r.agents, r.agentsAt = recentAgents(ctx, r.env.Config, r.now()), r.now()
	}
	for _, s := range m.Shares {
		if r.now().Before(r.due[s.Project]) {
			problems[s.Project] = r.last[s.Project]
			continue
		}
		started := time.Now()
		body, err := r.encode(ctx, s)
		r.due[s.Project] = r.now().Add(rest(time.Since(started)))
		if err != nil {
			problems[s.Project] = err.Error()
			// A repository that cannot be read now keeps its last snapshot. One
			// that is no longer what was agreed to share must not.
			if errors.Is(err, errIgnore) || errors.Is(err, errWithdraw) {
				delete(r.cleared, s.Project)
			}
			continue
		}
		r.cleared[s.Project] = true
		if last := r.sent[s.Project]; last.body == body && r.now().Sub(last.at) < heartbeat {
			continue
		}
		if err := r.upload(ctx, host, s, body); errors.Is(err, errWithdraw) {
			continue
		} else if errors.Is(err, errRevoked) {
			return problems, r.revoked()
		} else if err != nil {
			problems[s.Project] = err.Error()
			delete(r.due, s.Project)
			continue
		}
		r.sent[s.Project] = sent{body, r.now()}
	}
	r.last = problems
	return problems, nil
}

// upload sends one snapshot if it is still shared. It holds the lock until the
// host has answered, so unshare and leave, which take it before they ask the
// host to forget, always come after.
func (r *runner) upload(ctx context.Context, host *remote, s share, body string) error {
	unlock, err := lock(r.dir, memberPath)
	if err != nil {
		return err
	}
	defer unlock()
	if m, err := loadMember(r.dir); err != nil || m.Key != r.as.Key || !slices.Contains(m.Shares, s) {
		return errWithdraw
	}
	_, err = host.call(ctx, http.MethodPut, "/v1/snapshot", []byte(body))
	return err
}

// fetch saves the room for `status` and takes back what is no longer shared.
func (r *runner) fetch(ctx context.Context) (problems []string, err error) {
	host, err := r.host()
	if err != nil {
		return nil, err
	}
	defer host.http.CloseIdleConnections()
	host.have = r.have
	b, err := host.board(ctx)
	if errors.Is(err, errRevoked) {
		return problems, r.revoked()
	}
	if err != nil {
		return append(problems, err.Error()), nil
	}
	r.have = map[string]Snapshot{}
	for _, m := range b.Members {
		for _, s := range m.Snapshots {
			if snapshotID.MatchString(s.ID) {
				r.have[s.ID] = s.Snapshot
			}
		}
	}
	unlock, err := lock(r.dir, memberPath)
	if err != nil {
		return append(problems, err.Error()), nil
	}
	now, err := loadMember(r.dir)
	if err == nil && now.Key == r.as.Key {
		err = save(r.dir, statePath, stateFile{r.now().UTC(), b})
	} else if err == nil {
		err = errNotJoined
	}
	// Held while taking things off the host: sharing again comes after.
	defer unlock()
	if errors.Is(err, errNotJoined) {
		// Left by force while the host was away: it can be told now.
		return problems, errors.Join(host.withdraw(ctx, ""), errNotJoined)
	}
	if err != nil {
		return problems, err
	}
	// What unshare could not take off the host comes off now, and so does what
	// this run may no longer vouch for.
	onHost := map[string]bool{}
	for _, row := range b.Members {
		if row.Name != b.You {
			continue
		}
		for _, held := range row.Snapshots {
			project := held.Snapshot.Project
			shared := slices.ContainsFunc(now.Shares, func(s share) bool { return s.Project == project && r.cleared[project] })
			if onHost[project] = shared; !shared {
				if err := host.withdraw(ctx, project); err != nil {
					problems = append(problems, err.Error())
				}
			}
		}
	}
	for project := range r.sent {
		if !onHost[project] { // the host restarted, or it was withdrawn
			delete(r.sent, project)
			delete(r.due, project)
		}
	}
	return problems, nil
}

func (r *runner) revoked() error {
	unlock, err := lock(r.dir, memberPath)
	if err != nil {
		return errors.Join(err, errRevoked)
	}
	defer unlock()
	if m, err := loadMember(r.dir); err == nil && m.Key != r.as.Key {
		return errRevoked // the file is about another room by now
	}
	return errors.Join(forget(r.dir, statePath), errRevoked)
}

func (r *runner) encode(ctx context.Context, s share) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, previewTimeout)
	defer cancel()
	got, err := read(ctx, s.Root, s.Project, func() activity { return r.agents })
	if err != nil {
		return "", err
	}
	if got.repo.Root != s.Root || got.snapshot.RootCommit != s.RootCommit || hashKey(got.repo.Origin) != s.OriginHash {
		return "", fmt.Errorf("%w: %s is not the repository you agreed to share; use unshare and share again", errWithdraw, s.Root)
	}
	data, err := json.Marshal(got.snapshot)
	return string(data), err
}

// rest is how long to leave a repository alone after a read that took so long.
func rest(took time.Duration) time.Duration {
	return min(max(checkEvery, restFactor*took), longestRest)
}

func runRoom(env Env, args []string) error {
	if err := parse(env, flag.NewFlagSet("room run", flag.ContinueOnError), args, 0); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	r := newRunner(env)
	defer r.close()
	m, err := loadMember(r.dir)
	if err != nil {
		return err
	}
	only, err := lockWithin(r.dir, "running", time.Second, "`firehose room run` is already running")
	if err != nil {
		return err
	}
	defer only()
	fmt.Fprintf(env.Stdout, "In the room %s as %s, sharing %s. Leave this running; Ctrl-C stops it.\n", m.where(), printable(m.Name), count(len(m.Shares), "project"))
	last, path := "", ""
	for {
		var problems []string
		sending, err := r.send(ctx)
		if err == nil {
			problems, err = r.fetch(ctx)
		}
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		if now := r.path(); now != "" && now != path {
			fmt.Fprintf(env.Stdout, "%s Connected to the host %s.\n", r.now().Format("15:04:05"), now)
			path = now
		}
		// Say each problem once, not every few seconds.
		for project, problem := range sending {
			if problem != "" {
				problems = append(problems, project+": "+problem)
			}
		}
		slices.Sort(problems)
		if text := strings.Join(slices.Compact(problems), "\n"); text != last {
			fmt.Fprintf(env.Stderr, "%s %s\n", r.now().Format("15:04:05"), printableLines(cmp.Or(text, "all well again")))
			last = text
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(fetchEvery):
		}
	}
}

func printableLines(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = printable(lines[i])
	}
	return strings.Join(lines, "\n")
}

// fileList names what a snapshot shares, for the person agreeing to it.
func fileList(s Snapshot) string {
	var b strings.Builder
	total, shown := 0, 0
	for _, w := range s.Worktrees {
		total += len(w.Files)
		if len(w.Files) == 0 || shown == listed {
			continue
		}
		fmt.Fprintf(&b, "  %s\n", cmp.Or(printable(w.Branch), "unnamed branch"))
		for _, f := range w.Files[:min(len(w.Files), listed-shown)] {
			fmt.Fprintf(&b, "    %s\n", printable(f.Path))
			shown++
		}
	}
	if total == 0 {
		return "No unmerged file names to share yet.\n\n"
	}
	if total > shown {
		fmt.Fprintf(&b, "  ... and %s, listed by the command below\n", count(total-shown, "more name"))
	}
	return "These file names would be shared:\n" + b.String() + "\n"
}
