package room

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"agentfirehose/internal/room/link"
)

// A room can also be reached through a relay, for people who share no private
// network. The TLS, keys and requests are the same as without one.

const (
	relayPath   = "relay.json" // a relay's own identity and the hosts it serves
	defaultHere = "127.0.0.1:" + defaultPort
	maxRevoked  = 32
)

// relayFile is what `room relay` needs to be the same relay again.
type relayFile struct {
	Identity []byte   `json:"identity"`
	Addr     string   `json:"addr"`
	Hosts    []string `json:"hosts"`
}

// linkSeed is the identity a member shows the relay and the host. The host
// works it out when it makes the invitation, so it can turn strangers away
// before they reach the room. It does not reveal the invitation's key.
func linkSeed(key string) []byte {
	seed, err := hkdf.Key(sha256.New, []byte(key), nil, "firehose room link identity", ed25519.SeedSize)
	if err != nil {
		panic(err) // only for impossible lengths
	}
	return seed
}

func linkKey(key string) string {
	return link.FormatKey(ed25519.NewKeyFromSeed(linkSeed(key)).Public().(ed25519.PublicKey))
}

// admits lets in whoever holds an invitation, and those whose invitation was
// revoked: the room then tells them so, and they stop trying.
func admits(dir string) func(ed25519.PublicKey) link.Access {
	return func(k ed25519.PublicKey) link.Access {
		file, err := loadHost(dir)
		id := link.FormatKey(k)
		switch {
		case err != nil || len(k) == 0:
			return link.Stranger
		case slices.ContainsFunc(file.Members, func(m member) bool { return m.Link == id }):
			return link.Member
		case slices.Contains(file.Revoked, id):
			return link.Former
		}
		return link.Stranger
	}
}

// connect prepares to call the host that m names. stay says that the caller
// keeps running, which makes looking for a direct path worthwhile.
func connect(m memberFile, stay bool) (*remote, error) {
	if m.Relay == "" {
		return newRemote(m), nil
	}
	relay, err := link.ParseRelay(m.Relay)
	if err != nil {
		return nil, err
	}
	host, err := link.ParseKey(m.Host)
	if err != nil {
		return nil, err
	}
	d, err := link.NewDialer(linkSeed(m.Key), relay, host, stay)
	if err != nil {
		return nil, err
	}
	// The address is only what the request says. Every connection is the dialer's.
	r := newRemote(memberFile{Addr: defaultHere, Host: m.Host, Key: m.Key})
	r.link, r.where = d, m.where()
	r.transport.TLSHandshakeTimeout = 10 * time.Second
	r.transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		return d.Dial(ctx)
	}
	return r, nil
}

// where says how a member reaches the host, for people to read.
func (m memberFile) where() string {
	if m.Relay == "" {
		return "at " + m.Addr
	}
	addr, _, _ := strings.Cut(m.Relay, "/")
	return "through the relay at " + printable(addr)
}

// followRelay tells the host's owner whether members can get in.
func followRelay(ctx context.Context, w io.Writer, l *link.Listener, relay link.Relay, self string) {
	last := ""
	for began := time.Now(); ; {
		text := fmt.Sprintf("Members can reach the room through the relay at %s.", relay.Addr)
		if err := l.Problem(); errors.Is(err, link.ErrNotServed) {
			text = "The relay does not serve this room yet. Where it runs: firehose room relay --for " + self
		} else if err != nil {
			text = "Members cannot reach the room through the relay: " + err.Error()
		}
		// Connecting takes a moment, which is not worth a line.
		if text != last && (l.Problem() == nil || errors.Is(l.Problem(), link.ErrNotServed) || time.Since(began) > 10*time.Second) {
			fmt.Fprintln(w, printableLines(text))
			last = text
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// relaySettings is what the relay last used, changed by what is given now.
func relaySettings(dir, addr, hosts string) (relayFile, error) {
	unlock, err := lock(dir, relayPath)
	if err != nil {
		return relayFile{}, err
	}
	defer unlock()
	var f relayFile
	if err := load(dir, relayPath, &f); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return f, err
	}
	if len(f.Identity) == 0 {
		f.Identity = make([]byte, ed25519.SeedSize)
		rand.Read(f.Identity) // never fails
	}
	if len(f.Identity) != ed25519.SeedSize {
		return f, errors.New("the relay's identity is damaged")
	}
	if f.Addr = cmp.Or(addr, f.Addr); f.Addr == "" {
		return f, errors.New("say how others reach this machine: firehose room relay --addr PUBLIC_IP:4001")
	}
	if _, err := link.ParseRelay(f.Addr + "/" + hostKey(f.Identity)); err != nil {
		return f, fmt.Errorf("%q: use the IP:PORT that others reach this machine at", f.Addr)
	}
	if hosts != "" {
		f.Hosts = strings.Split(hosts, ",")
	}
	for _, h := range f.Hosts {
		if _, err := link.ParseKey(h); err != nil {
			return f, fmt.Errorf("--for %q: %w; `firehose room host --relay` prints it", h, err)
		}
	}
	return f, save(dir, relayPath, f)
}

func relayRoom(env Env, args []string) error {
	flags := flag.NewFlagSet("room relay", flag.ContinueOnError)
	addr := flags.String("addr", "", "the public IP:PORT of this machine (default: the last one used)")
	hosts := flags.String("for", "", "the rooms to serve, by host key, with commas between (default: the last ones)")
	if err := parse(env, flags, args, 0); err != nil {
		return err
	}
	dir := roomDir(env.Home)
	only, err := lockWithin(dir, "relaying", time.Second, "this machine is already running a relay; stop it first")
	if err != nil {
		return err
	}
	defer only()
	f, err := relaySettings(dir, *addr, *hosts)
	if err != nil {
		return err
	}
	at, err := link.ParseRelay(f.Addr + "/" + hostKey(f.Identity))
	if err != nil {
		return err
	}
	var serve []ed25519.PublicKey
	for _, h := range f.Hosts {
		k, _ := link.ParseKey(h) // checked above
		serve = append(serve, k)
	}
	stop, err := link.Serve(f.Identity, at, serve)
	if err != nil {
		return err
	}
	defer stop()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	fmt.Fprintf(env.Stdout, "Relaying for %s. Open port %d for UDP and TCP, and leave this running; Ctrl-C stops it.\n", count(len(serve), "room"), at.Addr.Port())
	fmt.Fprintf(env.Stdout, "On the host's machine: firehose room host --relay %s\n", at)
	if len(serve) == 0 {
		fmt.Fprintln(env.Stdout, "That prints the room's key. Then start this again with --for KEY.")
	}
	<-ctx.Done()
	return nil
}

// listenThrough opens the room to the relay, if it has one.
func listenThrough(relay string, file hostFile, dir string) (*link.Listener, link.Relay, error) {
	at, err := link.ParseRelay(relay)
	if err != nil {
		return nil, at, err
	}
	l, err := link.Listen(file.Identity, at, admits(dir))
	return l, at, err
}

// hostAddr is where the host listens itself. With a relay, others need not
// reach it, so this machine is enough.
func hostAddr(given, last, relay string) (netip.AddrPort, error) {
	if relay != "" {
		last = cmp.Or(last, defaultHere)
	}
	want := cmp.Or(given, last)
	if want == "" {
		return netip.AddrPort{}, errors.New("say where to listen: firehose room host --addr \"$(tailscale ip -4):" + defaultPort + "\", or --relay with the address `firehose room relay` printed")
	}
	return roomAddr(want)
}
