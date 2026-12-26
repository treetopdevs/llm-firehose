package room

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfirehose/internal/room/link"
)

// relayedRoom is a room that members reach only through a relay on loopback.
type relayedRoom struct {
	t     *testing.T
	home  string // the host's
	relay link.Relay
	stop  context.CancelFunc
}

func newRelayedRoom(t *testing.T) *relayedRoom {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	at := probe.Addr().(*net.TCPAddr).AddrPort()
	probe.Close()
	seed := bytes.Repeat([]byte{9}, 32)
	host := ed25519.NewKeyFromSeed(testIdentity).Public().(ed25519.PublicKey)
	r := &relayedRoom{t: t, home: t.TempDir(), relay: link.Relay{Addr: at, Key: ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)}}
	stop, err := link.Serve(seed, r.relay, []ed25519.PublicKey{host})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop() })
	if err := editHost(roomDir(r.home), func(f *hostFile) error {
		f.Addr, f.Identity, f.Relay = "127.0.0.1:1", testIdentity, r.relay.String()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	r.start()
	return r
}

// start runs the host as `room host` does.
func (r *relayedRoom) start() {
	r.t.Helper()
	l, err := link.Listen(testIdentity, r.relay, admits(roomDir(r.home)))
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	up := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		done <- newServer(roomDir(r.home)).serve(ctx, netip.MustParseAddrPort("127.0.0.1:0"), testIdentity, func(a string) { up <- a }, l)
	}()
	<-up
	r.stop = sync.OnceFunc(func() { stop(); <-done; l.Close() })
	r.t.Cleanup(r.stop)
	for end := time.Now().Add(20 * time.Second); l.Problem() != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal(l.Problem())
		}
	}
}

func (r *relayedRoom) invite(name string) string {
	r.t.Helper()
	for _, word := range strings.Fields(must(r.t, r.home, "", "invite", name)) {
		if strings.HasPrefix(word, "p2p://") {
			return word
		}
	}
	r.t.Fatal("no relayed invitation")
	return ""
}

func (r *relayedRoom) person(name string) (home string, run *runner) {
	r.t.Helper()
	home = r.t.TempDir()
	must(r.t, home, r.invite(name)+"\n", "join")
	run = newRunner(Env{Home: home, Stdout: io.Discard, Stderr: io.Discard})
	r.t.Cleanup(run.close)
	return home, run
}

func round(t *testing.T, run *runner) []string {
	t.Helper()
	problems, err := run.tick(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

func TestARoomThroughARelay(t *testing.T) {
	t.Parallel()
	r := newRelayedRoom(t)
	nick, nickRun := r.person("nick")
	sam, samRun := r.person("sam")
	mine := clone(t)
	hers := filepath.Join(t.TempDir(), "hers")
	git(t, filepath.Dir(hers), "clone", filepath.Join(filepath.Dir(mine), "origin"), hers)
	for home, repo := range map[string]string{nick: mine, sam: hers} {
		write(t, repo, "both.go", "x")
		must(t, home, "", "share", "--yes", "--as", "p", repo)
	}
	for _, run := range []*runner{nickRun, samRun, nickRun} {
		if problems := strings.Join(round(t, run), ""); problems != "" {
			t.Errorf("problems: %s", problems)
		}
	}
	if out := must(t, nick, "", "status"); !strings.Contains(out, "Also changed by you: both.go") {
		t.Errorf("status:\n%s", out)
	}
	want(t, nickRun.path(), "through the relay")

	// unshare is another process with the same identity, while run is up.
	must(t, sam, "", "unshare", "p")
	round(t, nickRun)
	if out := must(t, nick, "", "status"); strings.Contains(out, "both.go") {
		t.Errorf("unshared, but status says:\n%s", out)
	}
	round(t, samRun)

	// A revoked member is told so, rather than left to keep trying.
	must(t, r.home, "", "revoke", "sam")
	if _, err := samRun.tick(t.Context()); !errors.Is(err, errRevoked) {
		t.Errorf("revoked while connected: %v", err)
	}
	again := newRunner(Env{Home: sam})
	defer again.close()
	if _, err := again.tick(t.Context()); !errors.Is(err, errRevoked) {
		t.Errorf("revoked, on a new connection: %v", err)
	}
	must(t, nick, "", "leave")
}

func TestARelayedRoomSurvivesAHostRestart(t *testing.T) {
	t.Parallel()
	r := newRelayedRoom(t)
	home, run := r.person("nick")
	must(t, home, "", "share", "--yes", "--as", "p", clone(t))
	round(t, run)
	r.stop()
	if problems := strings.Join(round(t, run), "\n"); !strings.Contains(problems, "through the relay") {
		t.Errorf("host gone: %q", problems)
	}
	r.start()
	for end := time.Now().Add(40 * time.Second); ; time.Sleep(time.Second) {
		if strings.Join(round(t, run), "") == "" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("never recovered")
		}
	}
}

// Someone who knows the relay and the host, but holds no invitation, does not
// get as far as the room's TLS.
func TestAStrangerDoesNotReachARelayedRoom(t *testing.T) {
	t.Parallel()
	r := newRelayedRoom(t)
	m, err := parseInvitation(r.invite("nick"))
	if err != nil {
		t.Fatal(err)
	}
	m.Key = randomID()
	host, err := connect(m, false)
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	if _, err := host.board(t.Context()); err == nil || errors.Is(err, errRevoked) {
		t.Errorf("a stranger was answered: %v", err)
	}
}

// The room's own TLS check does not lean on libp2p's: whoever answers with
// another key is refused, before a request is sent.
func TestARelayedMemberChecksTheHostsTLSKey(t *testing.T) {
	t.Parallel()
	r := newRelayedRoom(t)
	r.stop()
	m, err := parseInvitation(r.invite("nick"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := link.Listen(testIdentity, r.relay, admits(roomDir(r.home)))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	other := &http.Server{TLSConfig: tlsFor(t, bytes.Repeat([]byte{8}, 32)), Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a request reached the wrong host")
	})}
	go other.ServeTLS(l, "", "")
	defer other.Close()
	for l.Problem() != nil {
		time.Sleep(20 * time.Millisecond)
	}
	host, err := connect(m, false)
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	if _, err := host.board(t.Context()); !errors.Is(err, errNotTheHost) {
		t.Errorf("wrong TLS key: %v", err)
	}
}

// A path can be good enough to begin an answer and too slow to finish it.
func TestAnUnfinishedAnswerStartsAfresh(t *testing.T) {
	t.Parallel()
	r := newRelayedRoom(t)
	r.stop()
	m, err := parseInvitation(r.invite("nick"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := link.Listen(testIdentity, r.relay, admits(roomDir(r.home)))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	stalls := &http.Server{TLSConfig: tlsFor(t, testIdentity), Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("{"))
	}), ErrorLog: log.New(io.Discard, "", 0)}
	go stalls.ServeTLS(l, "", "")
	defer stalls.Close()
	for l.Problem() != nil {
		time.Sleep(20 * time.Millisecond)
	}
	host, err := connect(m, false)
	if err != nil {
		t.Fatal(err)
	}
	defer host.close()
	if _, err := host.board(t.Context()); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("half an answer: %v", err)
	}
	want(t, host.link.Path(), "")
}

// The ids say what a room holds, to anyone who can guess the content.
func TestAnotherRoomIsNotToldWhatTheLastOneHeld(t *testing.T) {
	t.Parallel()
	_, home, _, _ := sharing(t)
	run := newRunner(Env{Home: home, Stdout: io.Discard, Stderr: io.Discard})
	defer run.close()
	round(t, run)
	round(t, run)
	if len(run.have) != 1 {
		t.Fatalf("has %d snapshots", len(run.have))
	}
	told := make(chan string, 1)
	next := fakeHost(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			told <- r.Header.Get(haveHeader)
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	next.Name, next.Key = "nick", randomID()
	if err := save(roomDir(home), memberPath, next); err != nil {
		t.Fatal(err)
	}
	if _, err := run.tick(t.Context()); !errors.Is(err, errRevoked) {
		t.Fatal(err)
	}
	want(t, <-told, "")
}

func TestARelayedHostSaysHowToDoWithoutTailscale(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := editHost(roomDir(home), func(f *hostFile) error { f.Addr = "100.64.0.9:4518"; return nil }); err != nil {
		t.Fatal(err)
	}
	out, err := as(home, "", "host", "--relay", "127.0.0.1:1/"+strings.Repeat("A", 43))
	if err == nil || !strings.Contains(err.Error(), "--addr "+defaultHere) {
		t.Errorf("%v\n%s", err, out)
	}
}

// A relay that is running keeps its settings, whatever a second one is told.
func TestASecondRelayChangesNothing(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	first, err := relaySettings(roomDir(home), "8.8.8.8:4001", strings.Repeat("A", 43))
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := lockWithin(roomDir(home), "relaying", time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := as(home, "", "relay", "--for", strings.Repeat("B", 42)+"A"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("%v\n%s", err, out)
	}
	unlock()
	again, err := relaySettings(roomDir(home), "", "")
	if err != nil {
		t.Fatal(err)
	}
	want(t, again, first)
}

func TestTheHostJoinsItsOwnRoomDirectly(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	relay := link.Relay{Addr: netip.MustParseAddrPort("192.0.2.1:4001"), Key: make([]byte, 32)}
	if err := editHost(roomDir(r.home), func(f *hostFile) error { f.Relay = relay.String(); return nil }); err != nil {
		t.Fatal(err)
	}
	text, _ := r.invite("nick")
	must(t, r.home, text+"\n", "join")
	m, err := loadMember(roomDir(r.home))
	if err != nil {
		t.Fatal(err)
	}
	want(t, m.Relay, "")
	want(t, m.Addr, r.http.Listener.Addr().String())
}

func TestRelayedInvitations(t *testing.T) {
	t.Parallel()
	key := strings.Repeat("A", 43)
	good := "p2p://8.8.8.8:4001/" + key + "#" + key + "." + key
	m, err := parseInvitation(good)
	if err != nil {
		t.Fatal(err)
	}
	want(t, m.invitation(), good)
	for _, bad := range []string{
		"https://8.8.8.8:4001/" + key + "#" + key + "." + key, // the relay form needs its own scheme
		"p2p://100.70.1.2:4518/#" + key + "." + key,
		"p2p://relay.example:4001/" + key + "#" + key + "." + key,
		"p2p://8.8.8.8:4001/" + key + "?x#" + key + "." + key,
		"p2p://8.8.8.8:4001/" + key,
	} {
		if _, err := parseInvitation(bad); err == nil {
			t.Errorf("accepted %s", bad)
		} else if strings.Contains(err.Error(), key) {
			t.Errorf("the error repeats a key: %v", err)
		}
	}
	// The identity a member shows comes from the key, and does not reveal it.
	seed := linkSeed(key)
	if len(seed) != ed25519.SeedSize || bytes.Contains(seed, []byte(key[:8])) || bytes.Equal(seed, linkSeed(key+"x")) {
		t.Errorf("seed %x", seed)
	}
}

func TestRelayCommandRemembers(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	key := strings.Repeat("A", 43)
	first, err := relaySettings(roomDir(home), "8.8.8.8:4001", key)
	if err != nil {
		t.Fatal(err)
	}
	again, err := relaySettings(roomDir(home), "", "")
	if err != nil {
		t.Fatal(err)
	}
	want(t, again, first)
	want(t, again.Hosts, []string{key})
	info, err := os.Stat(filepath.Join(roomDir(home), relayPath))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("%v, %v", info, err)
	}
	for _, bad := range [][2]string{{"0.0.0.0:4001", key}, {"relay.example:4001", key}, {"8.8.8.8:4001", "short"}} {
		if _, err := relaySettings(roomDir(t.TempDir()), bad[0], bad[1]); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
	if _, err := relaySettings(roomDir(t.TempDir()), "", ""); err == nil {
		t.Error("a relay needs an address")
	}
}

func TestRevokedIdentitiesAreForgottenInTime(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	for range maxRevoked + 3 {
		r.invite("sam")
		must(t, r.home, "", "revoke", "sam")
	}
	file, err := loadHost(roomDir(r.home))
	if err != nil {
		t.Fatal(err)
	}
	want(t, len(file.Revoked), maxRevoked)
	data, _ := json.Marshal(file)
	want(t, strings.Contains(string(data), `"sam"`), false)
}

func TestWhoMayReachTheHost(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, key := r.invite("sam")
	access := func(key string) link.Access {
		return admits(roomDir(r.home))(ed25519.NewKeyFromSeed(linkSeed(key)).Public().(ed25519.PublicKey))
	}
	want(t, access(key), link.Member)
	want(t, access(randomID()), link.Stranger)
	must(t, r.home, "", "revoke", "sam")
	want(t, access(key), link.Former)
	want(t, admits(roomDir(r.home))(nil), link.Stranger)
	if err := os.WriteFile(filepath.Join(roomDir(r.home), hostPath), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, access(key), link.Stranger)
}
