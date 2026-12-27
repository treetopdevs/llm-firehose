package room

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"agentfirehose/internal/room/link"
)

const (
	defaultPort = "4518"
	maxMembers  = 8
	maxProjects = 8 // per member
	// keepFor is how long a silent member's last snapshot is shown. Work stays
	// unmerged while a laptop sleeps, so this is days and not minutes.
	keepFor = 72 * time.Hour
)

// server is the room. Snapshots live in memory only, and file names are never
// logged.
type server struct {
	dir string
	now func() time.Time

	busy chan struct{} // one entry per upload being decoded
	mu   sync.Mutex
	held map[string]map[string]heldSnapshot // member id, project
	// removals counts each member's deletions. An upload that began before one
	// must not be stored after it.
	removals map[string]int
}

type heldSnapshot struct {
	at       time.Time
	snapshot Snapshot
	id       string // of its content
}

// uploads bounds how many snapshots are decoded at once.
const uploads = 4

func newServer(dir string) *server {
	return &server{
		dir: dir,
		// Round drops the monotonic clock, which stops while a laptop sleeps.
		now:      func() time.Time { return time.Now().Round(0) },
		held:     map[string]map[string]heldSnapshot{},
		busy:     make(chan struct{}, uploads),
		removals: map[string]int{},
	}
}

func (s *server) handler() http.Handler { return guardSource(s.throughLink()) }

// throughLink is the room for connections that a relay or a direct link
// brought: whose they are was checked before they were accepted.
func (s *server) throughLink() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/board", s.withMember(s.board))
	mux.HandleFunc("PUT /v1/snapshot", s.put)
	// Without a project, everything the caller shares.
	mux.HandleFunc("DELETE /v1/snapshots", s.withMember(func(r *http.Request, m member, _ hostFile) *Board {
		s.removals[m.ID]++
		if q := r.URL.Query(); q.Has("project") {
			delete(s.held[m.ID], q.Get("project"))
		} else {
			delete(s.held, m.ID)
		}
		return nil
	}))
	return guardRequests(mux)
}

// guardSource turns away other networks before a key is read.
func guardSource(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil || !privateAddr(from.Addr()) {
			http.Error(w, "address is not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// guardRequests turns away browsers. A web page cannot use the room even if its hostname is made to point here,
// because Host must be an address and not a name.
func guardRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := roomAddr(r.Host); err != nil || r.Header.Get("Origin") != "" {
			http.Error(w, "request is not allowed", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// admit identifies the caller and drops what is no longer allowed to be held.
// s.mu must be held.
func (s *server) admit(w http.ResponseWriter, r *http.Request) (member, hostFile, bool) {
	var file hostFile
	if err := load(s.dir, hostPath, &file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		http.Error(w, "the host cannot read its member list", http.StatusInternalServerError)
		return member{}, file, false
	}
	s.purge(file)
	key, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	hash := []byte(hashKey(key))
	var caller member
	for _, m := range file.Members {
		if subtle.ConstantTimeCompare(hash, []byte(m.KeyHash)) == 1 {
			caller = m
		}
	}
	if caller.ID == "" {
		http.Error(w, "unknown key", http.StatusUnauthorized)
		return caller, file, false
	}
	return caller, file, true
}

// purge drops the snapshots of people no longer invited, and old ones. s.mu
// must be held.
func (s *server) purge(file hostFile) {
	for id, projects := range s.held {
		if !slices.ContainsFunc(file.Members, func(m member) bool { return m.ID == id }) {
			delete(s.held, id)
			continue
		}
		for name, h := range projects {
			if s.now().Sub(h.at) > keepFor {
				delete(projects, name)
			}
		}
	}
}

// purgeEvery purges without waiting for a request, so that revoked and expired
// data leaves memory even when everyone else is away.
func (s *server) purgeEvery(ctx context.Context, d time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(d):
		}
		s.mu.Lock()
		if file, err := loadHost(s.dir); err == nil {
			s.purge(file)
		}
		s.mu.Unlock()
	}
}

// withMember runs do for a known caller, and answers with the board it returns,
// if any. The answer is written after s.mu is released: a slow reader must not
// hold up the room.
func (s *server) withMember(do func(*http.Request, member, hostFile) *Board) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		m, file, ok := s.admit(w, r)
		var b *Board
		if ok {
			b = do(r, m, file)
		}
		s.mu.Unlock()
		if !ok {
			return
		}
		if b == nil {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		data, err := json.Marshal(b)
		if err != nil {
			http.Error(w, "cannot encode the room", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(data)
	}
}

func (s *server) put(w http.ResponseWriter, r *http.Request) {
	// The key is checked before the body is read, and again when it is stored:
	// a revocation in between must win.
	s.mu.Lock()
	m, _, ok := s.admit(w, r)
	began := s.removals[m.ID]
	s.mu.Unlock()
	if !ok {
		return
	}
	var snapshot Snapshot
	select {
	case s.busy <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	defer func() { <-s.busy }()
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSnapshot))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&snapshot); err != nil {
		status := http.StatusBadRequest
		if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		http.Error(w, "snapshot refused: it is too large, or from another version of Firehose", status)
		return
	}
	if _, err := dec.Token(); err != io.EOF {
		http.Error(w, "one snapshot at a time", http.StatusBadRequest)
		return
	}
	if err := snapshot.check(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	// JSON can be written shorter than it is sent on, so measure it as sent.
	data, err := json.Marshal(snapshot)
	if err != nil || len(data) > maxSnapshot {
		http.Error(w, "snapshot is too large", http.StatusRequestEntityTooLarge)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, _, ok = s.admit(w, r); !ok {
		return
	}
	if s.removals[m.ID] != began {
		http.Error(w, "sharing changed during the upload", http.StatusConflict)
		return
	}
	mine := s.held[m.ID]
	if mine == nil {
		mine = map[string]heldSnapshot{}
		s.held[m.ID] = mine
	}
	if _, known := mine[snapshot.Project]; !known && len(mine) == maxProjects {
		http.Error(w, "too many repositories", http.StatusInsufficientStorage)
		return
	}
	mine[snapshot.Project] = heldSnapshot{s.now(), snapshot, hashKey(string(data))[:32]}
	w.WriteHeader(http.StatusNoContent)
}

// haveHeader lists the ids of the snapshots a member already has.
const haveHeader = "Firehose-Have"

func (s *server) board(r *http.Request, you member, file hostFile) *Board {
	have := strings.Split(r.Header.Get(haveHeader), ",")
	b := Board{SchemaVersion: schemaVersion, You: you.Name, Members: []BoardMember{}}
	for _, m := range file.Members {
		row := BoardMember{Name: m.Name, Snapshots: []BoardSnapshot{}}
		for _, project := range slices.Sorted(maps.Keys(s.held[m.ID])) {
			h := s.held[m.ID][project]
			b := BoardSnapshot{AgeSeconds: int64(s.now().Sub(h.at).Seconds()), ID: h.id}
			if !slices.Contains(have, h.id) {
				b.Snapshot = h.snapshot
			}
			row.Snapshots = append(row.Snapshots, b)
		}
		b.Members = append(b.Members, row)
	}
	return &b
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// hostTLS is the host's certificate, made from its identity. Members check the
// public key alone, so nothing else in the certificate matters.
func hostTLS(identity []byte) (*tls.Config, error) {
	if len(identity) != ed25519.SeedSize {
		return nil, errors.New("the host's identity is damaged")
	}
	key := ed25519.NewKeyFromSeed(identity)
	about := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<32, 0)}
	cert, err := x509.CreateCertificate(rand.Reader, about, about, key.Public(), key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}, nil
}

func hostKey(identity []byte) string {
	return base64.RawURLEncoding.EncodeToString(ed25519.NewKeyFromSeed(identity).Public().(ed25519.PublicKey))
}

// serve runs the room on addr, and on links if there are any, until ctx ends.
// ready gets the bound address.
func (s *server) serve(ctx context.Context, addr netip.AddrPort, identity []byte, ready func(string), links ...net.Listener) error {
	config, err := hostTLS(identity)
	if err != nil {
		return err
	}
	l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", addr.String())
	if err != nil {
		return err
	}
	bound, err := roomAddr(l.Addr().String())
	if err != nil {
		l.Close()
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1+len(links))
	start := func(l net.Listener, h http.Handler) {
		srv := &http.Server{
			Handler:           h,
			TLSConfig:         config.Clone(),
			ErrorLog:          log.New(io.Discard, "", 0), // one line per failed handshake
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      30 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    8 << 10,
		}
		context.AfterFunc(ctx, func() { srv.Close() })
		go func() { ended <- srv.ServeTLS(l, "", "") }()
	}
	start(l, s.handler())
	for _, l := range links {
		start(l, s.throughLink())
	}
	go s.purgeEvery(ctx, 10*time.Second)
	ready(bound.String())
	// Without one of its ways in, the room is not what was asked for.
	err = <-ended
	cancel()
	for range links {
		<-ended
	}
	if !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func hostRoom(env Env, args []string) error {
	fs := flag.NewFlagSet("room host", flag.ContinueOnError)
	flagAddr := fs.String("addr", "", "Tailscale IP:PORT to listen on (default: the last one used)")
	flagRelay := fs.String("relay", "", "let members in through this relay, as `firehose room relay` prints it; \"off\" stops that (default: the last one used)")
	if err := parse(env, fs, args, 0); err != nil {
		return err
	}
	dir := roomDir(env.Home)
	file, err := loadHost(dir)
	if err != nil {
		return err
	}
	relay := cmp.Or(*flagRelay, file.Relay)
	if relay == "off" {
		relay = ""
	} else if relay != "" {
		if _, err := link.ParseRelay(relay); err != nil {
			return err
		}
	}
	addr, err := hostAddr(*flagAddr, file.Addr, relay)
	if err != nil {
		return err
	}
	if err := editHost(dir, func(f *hostFile) error {
		if len(f.Identity) == 0 {
			f.Identity = make([]byte, ed25519.SeedSize)
			rand.Read(f.Identity) // never fails
		}
		file = *f
		return nil
	}); err != nil {
		return err
	}
	only, err := lockWithin(dir, "hosting", time.Second, "this machine is already hosting the room")
	if err != nil {
		return err
	}
	defer only()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var links []net.Listener
	if relay != "" {
		l, at, err := listenThrough(relay, file, dir)
		if err != nil {
			return err
		}
		defer l.Close()
		links = append(links, l)
		go followRelay(ctx, env.Stdout, l, at, hostKey(file.Identity))
	}
	var saved error
	err = newServer(dir).serve(ctx, addr, file.Identity, func(bound string) {
		if saved = editHost(dir, func(f *hostFile) error { f.Addr, f.Relay = bound, relay; return nil }); saved != nil {
			stop()
			return
		}
		fmt.Fprintf(env.Stdout, "Hosting a room on %s with %s. Leave this running; Ctrl-C stops it.\n", bound, count(len(file.Members), "member"))
		fmt.Fprintln(env.Stdout, "Invite each person, yourself included, from another terminal: firehose room invite NAME")
		if addr.Addr().IsLoopback() {
			return // no firewall is in the way of this machine itself
		}
		go warnIfBlocked(ctx, env.Stderr, memberFile{Addr: bound, Host: hostKey(file.Identity)})
	}, links...)
	if errors.Is(err, syscall.EADDRNOTAVAIL) && relay != "" {
		err = fmt.Errorf("%w\nIf Tailscale is off, add --addr %s to use only the relay", err, defaultHere)
	}
	return errors.Join(saved, err)
}

// warnIfBlocked calls the room the way a member would. A firewall that has not
// been told about this program accepts the connection and then says nothing,
// which members would only see as a timeout.
func warnIfBlocked(ctx context.Context, w io.Writer, self memberFile) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := newRemote(self).call(ctx, http.MethodGet, "/v1/board", nil)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || err != nil && !errors.Is(err, errRevoked) && ctx.Err() == nil {
		fmt.Fprintln(w, "This machine cannot reach the room at its own address, so others probably cannot either. If it has a firewall, allow incoming connections for firehose (on a Mac: System Settings > Network > Firewall > Options).")
	}
}

func loadHost(dir string) (hostFile, error) {
	var file hostFile
	err := load(dir, hostPath, &file)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return file, err
}

func editHost(dir string, edit func(*hostFile) error) error {
	unlock, err := lock(dir, hostPath)
	if err != nil {
		return err
	}
	defer unlock()
	file, err := loadHost(dir)
	if err != nil {
		return err
	}
	if err := edit(&file); err != nil {
		return err
	}
	return save(dir, hostPath, file)
}

func invite(env Env, args []string) error {
	fs := flag.NewFlagSet("room invite", flag.ContinueOnError)
	if err := parse(env, fs, args, 1); err != nil {
		return err
	}
	name := fs.Arg(0)
	if !memberName.MatchString(name) {
		return errors.New("name the person with a-z, 0-9, dot, dash and underscore, up to 32 characters: firehose room invite sam")
	}
	key, id := randomID(), randomID()
	var text string
	err := editHost(roomDir(env.Home), func(f *hostFile) error {
		switch {
		case f.Addr == "" || len(f.Identity) != ed25519.SeedSize:
			return errors.New("start the room first, with `firehose room host`")
		case slices.ContainsFunc(f.Members, func(m member) bool { return m.Name == name }):
			return fmt.Errorf("%s already has an invitation; revoke it to make a new one", name)
		case len(f.Members) == maxMembers:
			return fmt.Errorf("a room holds %d people", maxMembers)
		}
		f.Members = append(f.Members, member{ID: id, Name: name, KeyHash: hashKey(key), Link: linkKey(key), Invited: time.Now().UTC().Truncate(time.Second)})
		text = memberFile{Addr: f.Addr, Relay: f.Relay, Host: hostKey(f.Identity), Key: key}.invitation()
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "Send this to %s privately. It is their key, shown once, for one machine:\n\n  %s\n\nThey run `firehose room join` and paste it.\n", name, text)
	return nil
}

func revoke(env Env, args []string) error {
	fs := flag.NewFlagSet("room revoke", flag.ContinueOnError)
	if err := parse(env, fs, args, 1); err != nil {
		return err
	}
	name := fs.Arg(0)
	err := editHost(roomDir(env.Home), func(f *hostFile) error {
		before := len(f.Members)
		for _, m := range f.Members {
			if m.Name == name && m.Link != "" {
				f.Revoked = append(f.Revoked, m.Link)
				f.Revoked = f.Revoked[max(0, len(f.Revoked)-maxRevoked):]
			}
		}
		f.Members = slices.DeleteFunc(f.Members, func(m member) bool { return m.Name == name })
		if len(f.Members) == before {
			return fmt.Errorf("no member is called %q", name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s can no longer use the room, and what they shared leaves the host within 10 seconds. Copies others already saw cannot be taken back.\n", name)
	return nil
}

func members(env Env, args []string) error {
	if err := parse(env, flag.NewFlagSet("room members", flag.ContinueOnError), args, 0); err != nil {
		return err
	}
	file, err := loadHost(roomDir(env.Home))
	if err != nil {
		return err
	}
	fmt.Fprintf(env.Stdout, "%s\n", count(len(file.Members), "member"))
	for _, m := range file.Members {
		fmt.Fprintf(env.Stdout, "  %s, invited %s\n", printable(m.Name), m.Invited.Local().Format("2006-01-02 15:04"))
	}
	return nil
}

func randomID() string {
	b := make([]byte, 32)
	rand.Read(b) // never fails
	return base64.RawURLEncoding.EncodeToString(b)
}
