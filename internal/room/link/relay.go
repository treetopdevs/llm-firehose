package link

import (
	"crypto/ed25519"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

// A relayed connection is closed after this long, or this much in either
// direction, and members then open another. libp2p's own limits, 2 minutes and
// 128 KiB, are for relays open to anyone and are less than one large snapshot.
const (
	relayedFor   = time.Hour
	relayedBytes = 1 << 30

	// The relay cannot tell a member from a stranger who learned the host's key,
	// and counts a connection from before the host has turned it away, which can
	// take 15 seconds. One address therefore gets fewer in a short time than
	// there is room for, so that it cannot keep the members out.
	maxCircuits = 64
	perMinute   = 30
)

// Serve runs a relay at the address others know it by until the result is
// closed. It carries connections to the given hosts and to nobody else. It
// listens on every interface, because a server often does not have its public
// address on one.
func Serve(seed []byte, at Relay, hosts []ed25519.PublicKey) (close func() error, err error) {
	options, err := base(seed)
	if err != nil {
		return nil, err
	}
	allowed := &gate{tries: map[netip.Prefix]int{}}
	for _, k := range hosts {
		id, err := idOf(k)
		if err != nil {
			return nil, err
		}
		allowed.hosts = append(allowed.hosts, id)
	}
	info, err := at.info()
	if err != nil {
		return nil, err
	}
	family, every := "ip4", "0.0.0.0"
	if at.Addr.Addr().Is6() {
		family, every = "ip6", "::"
	}
	resources := relay.DefaultResources()
	resources.Limit = &relay.RelayLimit{Duration: relayedFor, Data: relayedBytes}
	resources.MaxCircuits = maxCircuits
	node, err := libp2p.New(append(options,
		libp2p.ListenAddrStrings(
			fmt.Sprintf("/%s/%s/udp/%d/quic-v1", family, every, at.Addr.Port()),
			fmt.Sprintf("/%s/%s/tcp/%d", family, every, at.Addr.Port())),
		libp2p.AddrsFactory(func([]ma.Multiaddr) []ma.Multiaddr { return info.Addrs }),
		libp2p.ForceReachabilityPublic(),
		libp2p.EnableRelayService(relay.WithResources(resources), relay.WithACL(allowed)),
	)...)
	if err != nil {
		return nil, err
	}
	return node.Close, nil
}

// gate decides who may use the relay.
type gate struct {
	hosts []peer.ID

	mu    sync.Mutex
	since time.Time            // when the current minute began
	tries map[netip.Prefix]int // in that minute
}

func (g *gate) AllowReserve(p peer.ID, _ ma.Multiaddr) bool { return slices.Contains(g.hosts, p) }

func (g *gate) AllowConnect(_ peer.ID, from ma.Multiaddr, to peer.ID) bool {
	if !slices.Contains(g.hosts, to) {
		return false
	}
	ip, err := manet.ToIP(from)
	if err != nil {
		return false
	}
	addr, _ := netip.AddrFromSlice(ip)
	addr = addr.Unmap()
	bits := 32
	if addr.Is6() {
		bits = 48 // the most that one customer usually gets
	}
	who, _ := addr.Prefix(bits)
	g.mu.Lock()
	defer g.mu.Unlock()
	if now := time.Now(); now.Sub(g.since) >= time.Minute {
		g.since = now
		clear(g.tries)
	}
	g.tries[who]++
	return g.tries[who] <= perMinute
}
