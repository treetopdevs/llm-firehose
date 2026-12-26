package room

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentfirehose/internal/filelock"
	"agentfirehose/internal/room/link"
)

// Files under ~/.agentfirehose/room, all 0600 and replaced in one step.
const (
	hostPath   = "host.json"   // the host's list of members
	memberPath = "member.json" // this person's key and shared repositories
	statePath  = "state.json"  // the room as last seen; never holds a key
)

// hostFile is who may use the room. The running host reads it for every
// request, so an invitation or revocation counts from the next one.
type hostFile struct {
	Addr string `json:"addr"`
	// Identity is the seed of the host's TLS key. Invitations carry its public
	// half, so members recognise the host whatever network they reach it over.
	Identity []byte   `json:"identity"`
	Members  []member `json:"members"`
	// Relay is how invitations reach the room, when it is not Addr.
	Relay string `json:"relay,omitempty"`
	// Revoked are the link identities of the last people revoked.
	Revoked []string `json:"revoked,omitempty"`
}

type member struct {
	// ID is new for every invitation, so a name used again inherits nothing.
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	KeyHash string    `json:"key_hash"` // SHA-256, hex
	Invited time.Time `json:"invited"`
	Link    string    `json:"link"` // the public key they show a relay
}

type memberFile struct {
	Addr   string  `json:"addr,omitempty"`  // or
	Relay  string  `json:"relay,omitempty"` // as link.ParseRelay reads it
	Host   string  `json:"host"`            // the host's public key
	Key    string  `json:"key"`
	Name   string  `json:"name"`
	Shares []share `json:"shares"`
}

type share struct {
	Root    string `json:"root"`
	Project string `json:"project"`
	// RootCommit is the repository that was agreed to. Another one put at the
	// same path is not shared.
	RootCommit string `json:"root_commit"`
	// OriginHash tells a private fork from the project it began as.
	OriginHash string `json:"origin_hash"`
}

type stateFile struct {
	FetchedAt time.Time `json:"fetched_at"`
	Board     Board     `json:"board"`
}

// Board is what the host tells a member: everyone's latest snapshots.
type Board struct {
	SchemaVersion int           `json:"schema_version"`
	You           string        `json:"you"`
	Members       []BoardMember `json:"members"`
}

type BoardMember struct {
	Name      string          `json:"name"`
	Snapshots []BoardSnapshot `json:"snapshots"`
}

type BoardSnapshot struct {
	// AgeSeconds is measured by the host, so members' clocks need not agree.
	AgeSeconds int64 `json:"age_seconds"`
	// Snapshot is left out when the member said it already has this ID. The age
	// is always sent: it changes while the content does not.
	Snapshot Snapshot `json:"snapshot,omitzero"`
	ID       string   `json:"id"`
}

var (
	memberName = regexp.MustCompile(`^[a-z0-9._-]{1,32}$`)
	keyFormat  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	commitID   = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
	snapshotID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	fileStatus = regexp.MustCompile(`^[A-Z?]$`)

	// lockTimeout outlasts the one request `run` makes while holding a lock.
	lockTimeout = requestTimeout + 10*time.Second

	errNotJoined = errors.New("not in a room: use `firehose room join` first")
)

func roomDir(home string) string { return filepath.Join(home, ".agentfirehose", "room") }

func load(dir, name string, v any) error {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
	}
	return nil
}

func save(dir, name string, v any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+name+"-*.tmp") // CreateTemp makes it 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, name))
}

func forget(dir, name string) error {
	if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func loadMember(dir string) (memberFile, error) {
	var m memberFile
	err := load(dir, memberPath, &m)
	if errors.Is(err, fs.ErrNotExist) {
		return m, errNotJoined
	}
	return m, err
}

// lock keeps other firehose processes from changing one of the files below
// while it is read, changed and saved. The caller must call the result.
func lock(dir, name string) (func(), error) {
	return lockWithin(dir, name, lockTimeout, "another firehose room command is busy; try again")
}

func lockWithin(dir, name string, wait time.Duration, busy string) (func(), error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(20 * time.Millisecond) {
		ok, err := filelock.TryLock(f)
		if ok {
			return func() { filelock.Unlock(f); f.Close() }, nil
		}
		if err == nil && time.Now().After(deadline) {
			err = errors.New(busy)
		}
		if err != nil {
			f.Close()
			return nil, err
		}
	}
}

// Tailscale gives every machine an address in these ranges. Holding to them
// keeps a room off the local network and the internet. It does not prove who
// is at the other end, since other networks use the first range too: the
// host's TLS key does that.
var tailscale = []netip.Prefix{netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("fd7a:115c:a1e0::/48")}

func privateAddr(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() {
		return true
	}
	for _, p := range tailscale {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// roomAddr accepts only the IP:PORT of a loopback or Tailscale address. Names
// are refused: what a name points to can change after it was checked.
func roomAddr(s string) (netip.AddrPort, error) {
	a, err := netip.ParseAddrPort(s)
	if err != nil || !privateAddr(a.Addr()) {
		return netip.AddrPort{}, fmt.Errorf("%q: use the IP:PORT of a Tailscale address (100.64.0.0/10 or fd7a:115c:a1e0::/48) or loopback; `tailscale ip` prints yours", s)
	}
	return a, nil
}

// An invitation is a URL whose fragment is the member's key and the host's
// public key. It names the host's address, or the relay's with the relay's key.
func (m memberFile) invitation() string {
	if m.Relay != "" {
		return "p2p://" + m.Relay + "#" + m.Key + "." + m.Host
	}
	return "https://" + m.Addr + "/#" + m.Key + "." + m.Host
}

func parseInvitation(s string) (memberFile, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	bad := err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Scheme != "p2p" && (u.Scheme != "https" || strings.Trim(u.Path, "/") != "")
	var key, host string
	if !bad {
		key, host, _ = strings.Cut(u.Fragment, ".")
	}
	if !keyFormat.MatchString(key) || !keyFormat.MatchString(host) {
		// The input may hold a key, so it is not repeated.
		return memberFile{}, errors.New("that is not an invitation; it looks like https://100.x.y.z:4518/#... or p2p://203.0.113.7:4001/...")
	}
	if u.Scheme == "p2p" {
		relay, err := link.ParseRelay(u.Host + u.Path)
		if err != nil {
			return memberFile{}, errors.New("that invitation does not name a relay by its IP address and key")
		}
		return memberFile{Relay: relay.String(), Host: host, Key: key, Shares: []share{}}, nil
	}
	if _, err := roomAddr(u.Host); err != nil {
		return memberFile{}, err
	}
	return memberFile{Addr: u.Host, Host: host, Key: key, Shares: []share{}}, nil
}

// check reports why a snapshot from someone else cannot be used. The host and
// every member apply it: names reach terminals and commit ids reach Git.
func (s Snapshot) check() error {
	bad := func(what string) error { return errors.New("invalid snapshot: " + what) }
	id := func(s string) bool { return s == "" || commitID.MatchString(s) }
	switch {
	case s.SchemaVersion != schemaVersion:
		return bad("schema_version")
	case !projectName.MatchString(s.Project):
		return bad("project")
	case !commitID.MatchString(s.RootCommit):
		return bad("root_commit")
	case len(s.Worktrees) > maxWorktrees:
		return bad("too many worktrees")
	}
	for _, w := range s.Worktrees {
		switch {
		case w.Branch != "" && !shareable(w.Branch, maxBranchBytes):
			return bad("branch")
		case !id(w.Head) || !id(w.Base):
			return bad("commit id")
		case len(w.Files) > maxFiles || w.FilesTotal < len(w.Files):
			return bad("file count")
		case len(w.Agents) > maxAgents:
			return bad("too many agents")
		}
		for _, f := range w.Files {
			if !shareable(f.Path, maxPathBytes) || !fileStatus.MatchString(f.Status) {
				return bad("file")
			}
		}
		for _, a := range w.Agents {
			if !sourceName.MatchString(a.Source) {
				return bad("agent")
			}
		}
	}
	return nil
}
