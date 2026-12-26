package link

import (
	"crypto/ed25519"
	"fmt"
	"net/netip"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	"github.com/libp2p/go-libp2p/x/rate"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
)

// A relayed connection is closed after this long, or this much in either
// direction, and members then open another. libp2p's own limits, 2 minutes and
// 128 KiB, are for relays open to anyone and are less than one large snapshot.
const (
	relayedFor   = time.Hour
	relayedBytes = 1 << 30

	// More than libp2p's 16, so that perAddress does not fill it.
	maxCircuits = 64
)

// perAddress is how often one internet address may connect to one host. The
// relay cannot tell a member from a stranger who learned the host's key. Until
// the host has turned a stranger away, which can take 15 seconds, they hold a
// place, and a host has 32 or more of those.
var perAddress = rate.Limit{RPS: 0.5, Burst: 16}

// Serve runs a relay at the address others know it by until the result is
// closed. It carries connections to the given hosts and to nobody else. It
// listens on every interface, because a server often does not have its public
// address on one.
func Serve(seed []byte, at Relay, hosts []ed25519.PublicKey) (close func() error, err error) {
	options, err := base(seed)
	if err != nil {
		return nil, err
	}
	allowed := gate{}
	for _, k := range hosts {
		id, err := idOf(k)
		if err != nil {
			return nil, err
		}
		allowed.add(id)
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

// gate has the hosts that a relay serves, and who has been connecting to each.
type gate map[peer.ID]*rate.SubnetLimiter

func (g gate) add(host peer.ID) {
	g[host] = &rate.SubnetLimiter{
		IPv4SubnetLimits: []rate.SubnetLimit{{PrefixLength: 32, Limit: perAddress}},
		IPv6SubnetLimits: []rate.SubnetLimit{{PrefixLength: 48, Limit: perAddress}}, // the most one customer usually gets
		GracePeriod:      time.Minute,
	}
}

func (g gate) AllowReserve(p peer.ID, _ ma.Multiaddr) bool { return g[p] != nil }

func (g gate) AllowConnect(_ peer.ID, from ma.Multiaddr, to peer.ID) bool {
	ip, err := manet.ToIP(from)
	if err != nil || g[to] == nil {
		return false
	}
	addr, _ := netip.AddrFromSlice(ip)
	return g[to].Allow(addr.Unmap(), time.Now())
}
