// Package link carries the connections of a room over libp2p, for people who
// share no private network. A relay that one of them runs introduces the host
// and a member. They then connect directly if their routers allow it, and stay
// on the relay if not. What is carried is the room's own TLS, which the relay
// cannot read.
//
// There is no discovery of any kind: a node talks to the relay it was given and
// to the peers that Listen admits or Dial names, and to nothing else.
package link

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/control"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/pb"
	"github.com/libp2p/go-libp2p/p2p/protocol/holepunch"
	quic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

const protocolID = "/firehose/room/1"

// Relay is where a relay listens, on UDP and TCP, and the key it proves to have.
type Relay struct {
	Addr netip.AddrPort
	Key  ed25519.PublicKey
}

// ParseRelay reads IP:PORT/KEY. A name is refused: what it points to can change.
func ParseRelay(s string) (Relay, error) {
	addr, key, _ := strings.Cut(s, "/")
	a, err := netip.ParseAddrPort(addr)
	if err != nil || a.Port() == 0 || a.Addr().IsUnspecified() || a.Addr().IsMulticast() || a.Addr().Zone() != "" {
		return Relay{}, fmt.Errorf("%q is not a relay; it looks like 203.0.113.7:4001/KEY, as `firehose room relay` prints it", s)
	}
	k, err := ParseKey(key)
	if err != nil {
		return Relay{}, fmt.Errorf("%q is not a relay: %w", s, err)
	}
	return Relay{netip.AddrPortFrom(a.Addr().Unmap(), a.Port()), k}, nil
}

func (r Relay) String() string { return r.Addr.String() + "/" + FormatKey(r.Key) }

// ParseKey reads a public key as rooms write them.
func ParseKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("a key is 43 letters, digits, dashes and underscores")
	}
	return b, nil
}

func FormatKey(k ed25519.PublicKey) string { return base64.RawURLEncoding.EncodeToString(k) }

func (r Relay) info() (peer.AddrInfo, error) {
	id, err := idOf(r.Key)
	if err != nil {
		return peer.AddrInfo{}, err
	}
	udp, err := manet.FromNetAddr(net.UDPAddrFromAddrPort(r.Addr))
	if err != nil {
		return peer.AddrInfo{}, err
	}
	overTCP, err := manet.FromNetAddr(net.TCPAddrFromAddrPort(r.Addr))
	if err != nil {
		return peer.AddrInfo{}, err
	}
	return peer.AddrInfo{ID: id, Addrs: []ma.Multiaddr{udp.Encapsulate(ma.StringCast("/quic-v1")), overTCP}}, nil
}

func idOf(k ed25519.PublicKey) (peer.ID, error) {
	key, err := crypto.UnmarshalEd25519PublicKey(k)
	if err != nil {
		return "", err
	}
	return peer.IDFromPublicKey(key)
}

func keyOf(id peer.ID) ed25519.PublicKey {
	if k, err := id.ExtractPublicKey(); err == nil && k.Type() == crypto.Ed25519 {
		raw, _ := k.Raw()
		return raw
	}
	return nil
}

// base are the options every node has. Whatever libp2p would add by itself and
// a room does not need is left out: other transports, metrics and ping.
func base(seed []byte) ([]libp2p.Option, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("the identity is damaged")
	}
	// quic-go would print advice about kernel settings that rooms do not need.
	os.Setenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING", "true")
	key, err := crypto.UnmarshalEd25519PrivateKey(ed25519.NewKeyFromSeed(seed))
	if err != nil {
		return nil, err
	}
	return []libp2p.Option{
		libp2p.Identity(key),
		libp2p.Transport(quic.NewTransport),
		libp2p.Transport(tcp.NewTCPTransport),
		libp2p.EnableRelay(), // the client side; serving others is another option
		libp2p.DisableMetrics(),
		libp2p.Ping(false),
		libp2p.UserAgent("firehose"),
		libp2p.MultiaddrResolver(noNames{}),
		// libp2p stops trying UDP or IPv6 for minutes after enough failures. A
		// relay that was away must be found again as soon as it is back.
		libp2p.UDPBlackHoleSuccessCounter(nil),
		libp2p.IPv6BlackHoleSuccessCounter(nil),
	}, nil
}

// noNames finds no address for any name. Rooms use none, and another person must
// not be able to make this machine look one up.
type noNames struct{}

func (noNames) ResolveDNSAddr(context.Context, peer.ID, ma.Multiaddr, int, int) ([]ma.Multiaddr, error) {
	return nil, nil
}

func (noNames) ResolveDNSComponent(context.Context, ma.Multiaddr, int) ([]ma.Multiaddr, error) {
	return nil, nil
}

// private are the options of a host or member, who must not tell anyone about
// the networks they are on.
func private(seed []byte, gate gater) ([]libp2p.Option, error) {
	options, err := base(seed)
	if err != nil {
		return nil, err
	}
	limits, err := newLimits()
	return append(options,
		libp2p.ResourceManager(limits),
		libp2p.ForceReachabilityPrivate(), // rather than asking others to find out
		libp2p.ConnectionGater(gate),
		libp2p.AddrsFactory(func(all []ma.Multiaddr) []ma.Multiaddr {
			return slices.DeleteFunc(slices.Clone(all), func(a ma.Multiaddr) bool { return !relayed(a) })
		}),
	), err
}

// punching lets a node listen, on UDP only, and try for a direct connection
// to the peers that filter names.
func punching(filter publicOnly) libp2p.Option {
	return libp2p.ChainOptions(
		libp2p.ListenAddrStrings("/ip4/0.0.0.0/udp/0/quic-v1"),
		libp2p.EnableHolePunching(holepunch.WithAddrFilter(filter)),
	)
}

// limits are libp2p's own, but those on one address apply only to who connects to
// us from it. Everyone who comes through the relay would otherwise count as one
// person, and so would our own attempts to find a relay that is away.
type limits struct{ network.ResourceManager }

// unlimited is an address that libp2p does not count.
var unlimited = ma.StringCast("/ip4/127.0.0.1")

func (l limits) OpenConnection(dir network.Direction, usefd bool, at ma.Multiaddr) (network.ConnManagementScope, error) {
	if dir == network.DirOutbound || relayed(at) {
		at = unlimited
	}
	return l.ResourceManager.OpenConnection(dir, usefd, at)
}

func newLimits() (limits, error) {
	scaled := rcmgr.DefaultLimits
	libp2p.SetDefaultServiceLimits(&scaled)
	m, err := rcmgr.NewResourceManager(rcmgr.NewFixedLimiter(scaled.AutoScale()), rcmgr.WithMetricsDisabled())
	return limits{m}, err
}

func relayed(a ma.Multiaddr) bool {
	_, err := a.ValueForProtocol(ma.P_CIRCUIT)
	return err == nil
}

// nat64 addresses stand for IPv4 ones, which may be private. libp2p calls them public.
var nat64 = netip.MustParsePrefix("64:ff9b::/32")

// public is false for names, and for private and Tailscale networks.
func public(a ma.Multiaddr) bool {
	ip, err := manet.ToIP(a)
	if err != nil {
		return false
	}
	addr, _ := netip.AddrFromSlice(ip)
	return manet.IsPublicAddr(a) && !nat64.Contains(addr)
}

// publicOnly keeps addresses on private networks out of a hole punch, both our
// own, which are nobody's business, and those another person might name.
// Without an address to give, libp2p gives up the attempt.
type publicOnly struct {
	with func(peer.ID) bool
	hold time.Duration // before answering the other side
}

// holdHost is how long a member waits before it answers a host that wants to
// connect directly. The host times the answer and sends its first packets half
// that time after telling the member to start, so they leave a second later than
// they would. One mobile network blocked the path for good if packets arrived on
// it before the member had sent any, and could take 0.5 s to deliver that word.
const holdHost = 2 * time.Second

func (p publicOnly) FilterLocal(id peer.ID, all []ma.Multiaddr) []ma.Multiaddr {
	return slices.DeleteFunc(slices.Clone(all), func(a ma.Multiaddr) bool { return !public(a) || !p.with(id) })
}

func (p publicOnly) FilterRemote(id peer.ID, all []ma.Multiaddr) []ma.Multiaddr {
	time.Sleep(p.hold) // libp2p calls this between the question and the answer
	return p.FilterLocal(id, all)
}

// gater refuses every peer but the relay and those that admit names, and any
// connection past the relay except with those that direct names.
type gater struct {
	relay         peer.AddrInfo
	admit, direct func(peer.ID) bool
}

func (g gater) allowed(p peer.ID) bool { return p == g.relay.ID || g.admit(p) }

func (g gater) InterceptPeerDial(p peer.ID) bool { return g.allowed(p) }

func (g gater) InterceptAddrDial(p peer.ID, a ma.Multiaddr) bool {
	if p == g.relay.ID {
		return slices.ContainsFunc(g.relay.Addrs, a.Equal)
	}
	return relayed(a) || public(a) && g.direct(p)
}

func (g gater) InterceptAccept(network.ConnMultiaddrs) bool { return true }

func (g gater) InterceptSecured(_ network.Direction, p peer.ID, c network.ConnMultiaddrs) bool {
	return p == g.relay.ID || g.admit(p) && (relayed(c.RemoteMultiaddr()) || g.direct(p))
}

func (g gater) InterceptUpgraded(network.Conn) (bool, control.DisconnectReason) { return true, 0 }

// conn is a stream as a net.Conn.
type conn struct{ network.Stream }

type addr string

func (addr) Network() string  { return "libp2p" }
func (a addr) String() string { return string(a) }

func (c conn) LocalAddr() net.Addr  { return addr(c.Conn().LocalPeer().String()) }
func (c conn) RemoteAddr() net.Addr { return addr(c.Conn().RemotePeer().String()) }

// Listener accepts what members open to the host.
type Listener struct {
	node  host.Host
	conns chan net.Conn
	ctx   context.Context
	stop  context.CancelFunc

	mu      sync.Mutex
	problem error
}

// Access is what the host lets a peer do.
type Access int

const (
	Stranger Access = iota // cut off once they have shown their key
	Former                 // may connect to be told so, but never directly
	Member
)

// Listen makes the holder of seed reachable through the relay. admit says who
// may connect, and is asked for each connection and each stream.
func Listen(seed []byte, relay Relay, admit func(ed25519.PublicKey) Access) (*Listener, error) {
	at, err := relay.info()
	if err != nil {
		return nil, err
	}
	known := func(p peer.ID) bool { return admit(keyOf(p)) != Stranger }
	invited := func(p peer.ID) bool { return admit(keyOf(p)) == Member }
	options, err := private(seed, gater{at, known, invited})
	if err != nil {
		return nil, err
	}
	node, err := libp2p.New(append(options, punching(publicOnly{with: invited}))...)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	l := &Listener{node: node, conns: make(chan net.Conn), ctx: ctx, stop: stop, problem: errNotYet}
	node.SetStreamHandler(protocolID, func(s network.Stream) {
		if !known(s.Conn().RemotePeer()) { // the relay, or a connection that outlived its welcome
			s.Reset()
			return
		}
		select {
		case l.conns <- conn{s}:
		case <-ctx.Done():
			s.Reset()
		}
	})
	go l.stayReachable(at)
	return l, nil
}

const (
	retryRelay = 5 * time.Second
	// renewEvery is well within the hour that relays promise.
	renewEvery = 20 * time.Minute
)

var (
	errNotYet = errors.New("still connecting to the relay")
	// ErrNotServed means the relay works, but not for this host.
	ErrNotServed = errors.New("the relay does not serve this host")
)

// stayReachable keeps a reservation on the relay. libp2p can do this too, but
// only for relays with a public address, and without saying what went wrong.
func (l *Listener) stayReachable(relay peer.AddrInfo) {
	for {
		err := l.reserve(relay)
		l.mu.Lock()
		l.problem = err
		l.mu.Unlock()
		next := time.Now().Add(renewEvery)
		if err != nil {
			next = time.Now().Add(retryRelay)
		}
		for time.Now().Before(next) {
			select {
			case <-l.ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			if err == nil && l.node.Network().Connectedness(relay.ID) != network.Connected {
				break // the reservation went with the connection
			}
		}
	}
}

func (l *Listener) reserve(relay peer.AddrInfo) error {
	ctx, cancel := context.WithTimeout(l.ctx, 15*time.Second)
	defer cancel()
	forgetFailures(l.node, relay.ID)
	if err := l.node.Connect(ctx, relay); err != nil {
		return fmt.Errorf("the relay does not answer: %w", err)
	}
	_, err := client.Reserve(ctx, l.node, relay)
	if refused := (client.ReservationError{}); errors.As(err, &refused) && refused.Status == pb.Status_PERMISSION_DENIED {
		return ErrNotServed
	}
	return err
}

// forgetFailures undoes libp2p waiting longer after each failure, up to
// minutes. Callers here pace themselves, and the other side may be back.
func forgetFailures(node host.Host, id peer.ID) {
	if s, ok := node.Network().(*swarm.Swarm); ok {
		s.Backoff().Clear(id)
	}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.ctx.Done():
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.stop()
	return l.node.Close()
}

func (l *Listener) Addr() net.Addr { return addr(l.node.ID().String()) }

// Problem is why members cannot reach this host through the relay, or nil.
func (l *Listener) Problem() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.problem
}

// Dialer opens connections to one host.
type Dialer struct {
	node   host.Host
	relay  peer.AddrInfo
	host   peer.AddrInfo
	direct bool

	mu   sync.Mutex
	used network.Conn // by the last Dial
}

// NewDialer prepares to reach the holder of hostKey. direct is worth its cost,
// listening on a port, for a program that keeps running.
func NewDialer(seed []byte, relay Relay, hostKey ed25519.PublicKey, direct bool) (*Dialer, error) {
	at, err := relay.info()
	if err != nil {
		return nil, err
	}
	id, err := idOf(hostKey)
	if err != nil {
		return nil, err
	}
	isHost := func(p peer.ID) bool { return p == id }
	options, err := private(seed, gater{at, isHost, isHost})
	if err != nil {
		return nil, err
	}
	if direct {
		options = append(options, punching(publicOnly{isHost, holdHost}))
	} else {
		options = append(options, libp2p.NoListenAddrs)
	}
	node, err := libp2p.New(options...)
	if err != nil {
		return nil, err
	}
	d := &Dialer{node: node, relay: at, host: peer.AddrInfo{ID: id}, direct: direct}
	// One address is enough: by then the relay is connected, some way or other.
	d.host.Addrs = []ma.Multiaddr{at.Addrs[0].Encapsulate(ma.StringCast("/p2p/" + at.ID.String() + "/p2p-circuit"))}
	return d, nil
}

// Dial opens a connection to the host, over a direct path if there is one.
func (d *Dialer) Dial(ctx context.Context) (net.Conn, error) {
	// The relay limits connections, which libp2p wants acknowledged.
	ctx = network.WithAllowLimitedConn(ctx, "room")
	if err := d.connect(ctx); err != nil {
		return nil, err
	}
	s, err := d.node.NewStream(ctx, d.host.ID, protocolID)
	if err != nil {
		d.node.Network().ClosePeer(d.host.ID)
		d.Drop()
		return nil, fmt.Errorf("the host does not answer: %w", err)
	}
	d.mu.Lock()
	d.used = s.Conn()
	d.mu.Unlock()
	return conn{s}, nil
}

func (d *Dialer) connect(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.node.Network().Connectedness(d.host.ID) != network.NotConnected {
		return nil
	}
	forgetFailures(d.node, d.relay.ID)
	forgetFailures(d.node, d.host.ID)
	if err := d.node.Connect(ctx, d.relay); err != nil {
		return fmt.Errorf("the relay does not answer: %w", err)
	}
	// The host tries for a direct connection as soon as it is contacted, and
	// does not try again if this side is not ready.
	for i := 0; d.direct && i < 40 && !slices.Contains(d.node.Mux().Protocols(), holepunch.Protocol); i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := d.node.Connect(ctx, d.host); err != nil {
		return fmt.Errorf("the relay cannot reach the host: %w", err)
	}
	return nil
}

// Drop gives up the path that the last Dial used. The next one takes another
// that is still open, or starts again at the relay.
func (d *Dialer) Drop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.used != nil {
		d.used.Close()
	}
	d.node.Peerstore().ClearAddrs(d.host.ID) // or it would be tried first
}

// Path says how the next connection would travel: "directly", "through the
// relay" or "" when there is none.
func (d *Dialer) Path() string {
	path := ""
	for _, c := range d.node.Network().ConnsToPeer(d.host.ID) {
		if !relayed(c.RemoteMultiaddr()) {
			return "directly"
		}
		path = "through the relay"
	}
	return path
}

func (d *Dialer) Close() error { return d.node.Close() }
