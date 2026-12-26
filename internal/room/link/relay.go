package link

import (
	"crypto/ed25519"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	ma "github.com/multiformats/go-multiaddr"
)

// A relayed connection is closed after this long, or this much in either
// direction, and members then open another. libp2p's own limits, 2 minutes and
// 128 KiB, are for relays open to anyone and are less than one large snapshot.
const (
	relayedFor   = time.Hour
	relayedBytes = 1 << 30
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
	var allowed only
	for _, k := range hosts {
		id, err := idOf(k)
		if err != nil {
			return nil, err
		}
		allowed = append(allowed, id)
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
	// quic-go would print advice about kernel settings that rooms do not need.
	os.Setenv("QUIC_GO_DISABLE_RECEIVE_BUFFER_WARNING", "true")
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

// only is the list of hosts a relay serves.
type only []peer.ID

func (o only) AllowReserve(p peer.ID, _ ma.Multiaddr) bool { return slices.Contains(o, p) }

func (o only) AllowConnect(_ peer.ID, _ ma.Multiaddr, to peer.ID) bool { return slices.Contains(o, to) }
