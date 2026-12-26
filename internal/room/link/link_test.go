package link

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"
)

func seed(n byte) []byte { return bytes.Repeat([]byte{n}, ed25519.SeedSize) }

func public25519(n byte) ed25519.PublicKey {
	return ed25519.NewKeyFromSeed(seed(n)).Public().(ed25519.PublicKey)
}

const relaySeed, hostSeed, samSeed, eveSeed = 1, 2, 3, 4

// startRelay serves the test host on a free loopback port.
func startRelay(t *testing.T, at netip.AddrPort) (Relay, func()) {
	t.Helper()
	if at.Port() == 0 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		at = l.Addr().(*net.TCPAddr).AddrPort()
		l.Close()
	}
	r := Relay{at, public25519(relaySeed)}
	stop, err := Serve(seed(relaySeed), r, []ed25519.PublicKey{public25519(hostSeed)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stop() })
	return r, func() { stop() }
}

// echo is a host that returns what sam sends.
func echo(t *testing.T, r Relay) *Listener {
	t.Helper()
	l, err := Listen(seed(hostSeed), r, func(k ed25519.PublicKey) Access {
		if public25519(samSeed).Equal(k) {
			return Member
		}
		return Stranger
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	reach(t, l)
	return l
}

func reach(t *testing.T, l *Listener) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); l.Problem() != nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the host never became reachable: %v", l.Problem())
		}
	}
}

func dialer(t *testing.T, who byte, r Relay, direct bool) *Dialer {
	t.Helper()
	d, err := NewDialer(seed(who), r, public25519(hostSeed), direct)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func say(d *Dialer, text string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := d.Dial(ctx)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	go io.WriteString(c, text) // while reading: neither side holds it all
	got := make([]byte, len(text))
	n, err := io.ReadFull(c, got)
	return string(got[:n]), err
}

func TestThroughTheRelay(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	echo(t, r)
	for _, direct := range []bool{false, true} {
		d := dialer(t, samSeed, r, direct)
		big := strings.Repeat("firehose", 1<<17) // 1 MiB, over libp2p's own limit
		if got, err := say(d, big); err != nil || got != big {
			t.Errorf("direct=%v: %d bytes back, %v", direct, len(got), err)
		}
		if got := d.Path(); got != "through the relay" {
			t.Errorf("path %q", got)
		}
	}
}

func TestAStrangerIsCutOff(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	l := echo(t, r)
	d := dialer(t, eveSeed, r, false)
	if got, err := say(d, "hello"); err == nil {
		t.Errorf("a stranger got %q", got)
	}
	if got := l.node.Network().ConnsToPeer(d.node.ID()); len(got) != 0 {
		t.Errorf("a stranger stays connected: %s", got)
	}
}

// Someone revoked may ask the room, through the relay, and no more: a direct
// connection would keep telling them where the host is.
func TestAFormerMemberIsNeverDialled(t *testing.T) {
	t.Parallel()
	who := func(name peer.ID) func(peer.ID) bool { return func(p peer.ID) bool { return p == name } }
	gate := gater{relay: peer.AddrInfo{ID: "relay"}, admit: func(p peer.ID) bool { return p != "stranger" }, direct: who("member")}
	straight := ma.StringCast("/ip4/8.8.8.8/udp/1/quic-v1")
	through := ma.StringCast("/ip4/8.8.8.8/udp/1/quic-v1/p2p/" + dialerID(t).String() + "/p2p-circuit")
	for _, c := range []struct {
		peer     peer.ID
		at       ma.Multiaddr
		dial, in bool
	}{
		{"member", straight, true, true}, {"member", through, true, true},
		{"former", straight, false, false}, {"former", through, true, true},
		{"stranger", straight, false, false}, {"stranger", through, false, false},
		{"relay", straight, false, true}, // dialled only where it is known to be
	} {
		if got := gate.InterceptPeerDial(c.peer) && gate.InterceptAddrDial(c.peer, c.at); got != c.dial {
			t.Errorf("dial %s at %s: %v", string(c.peer), c.at, got)
		}
		if got := gate.InterceptSecured(network.DirInbound, c.peer, at{c.at}); got != c.in {
			t.Errorf("accept %s from %s: %v", string(c.peer), c.at, got)
		}
	}
}

func dialerID(t *testing.T) peer.ID {
	t.Helper()
	id, err := idOf(public25519(relaySeed))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

type at struct{ remote ma.Multiaddr }

func (at) LocalMultiaddr() ma.Multiaddr    { return nil }
func (a at) RemoteMultiaddr() ma.Multiaddr { return a.remote }

// An address that another person names is never looked up.
func TestNamesAreNotLookedUp(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	d := dialer(t, samSeed, r, false)
	d.host.Addrs = []ma.Multiaddr{ma.StringCast("/dns4/localhost/tcp/1")}
	err := d.node.Connect(t.Context(), d.host)
	if err == nil || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), "::1") {
		t.Errorf("a name was looked up: %v", err)
	}
}

func TestOneAddressCannotTakeEveryPlace(t *testing.T) {
	t.Parallel()
	g := &gate{hosts: []peer.ID{"host"}, tries: map[netip.Prefix]int{}}
	try := func(ip string, n int) (allowed int) {
		for range n {
			if g.AllowConnect("anyone", ma.StringCast(ip+"/udp/1/quic-v1"), "host") {
				allowed++
			}
		}
		return allowed
	}
	if got := try("/ip4/8.8.8.8", 100); got != perMinute || 2*got >= maxCircuits {
		t.Errorf("%d of %d places", got, maxCircuits)
	}
	if try("/ip4/8.8.4.4", 1) != 1 {
		t.Error("another address is kept out too")
	}
	if got := try("/ip6/2001:4860::1", 20) + try("/ip6/2001:4860:0:9::2", 20); got != perMinute {
		t.Errorf("one IPv6 network got %d", got)
	}
	g.since = g.since.Add(-time.Minute)
	if try("/ip4/8.8.8.8", 1) != 1 {
		t.Error("still kept out a minute later")
	}
}

// The relay is a peer the host must talk to, but it is not in the room.
func TestTheRelayItselfDoesNotReachTheHost(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	l := echo(t, r)
	options, err := base(seed(relaySeed))
	if err != nil {
		t.Fatal(err)
	}
	impostor, err := libp2p.New(append(options, libp2p.NoListenAddrs)...)
	if err != nil {
		t.Fatal(err)
	}
	defer impostor.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := impostor.Connect(ctx, straightTo(l)); err != nil {
		t.Fatal(err) // the relay's own key does get this far
	}
	s, err := impostor.NewStream(ctx, l.node.ID(), protocolID)
	if err != nil {
		return
	}
	s.SetDeadline(time.Now().Add(5 * time.Second))
	s.Write([]byte("hello"))
	if n, err := s.Read(make([]byte, 5)); err == nil {
		t.Errorf("the relay got %d bytes from the room", n)
	}
}

// straightTo is the host without the relay between.
func straightTo(l *Listener) peer.AddrInfo {
	info := peer.AddrInfo{ID: l.node.ID()}
	for _, a := range l.node.Network().ListenAddresses() {
		info.Addrs = append(info.Addrs, ma.StringCast(strings.Replace(a.String(), "0.0.0.0", "127.0.0.1", 1)))
	}
	return info
}

func TestOnlyMembersConnectDirectly(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	for access, open := range map[Access]bool{Member: true, Former: false} {
		l, err := Listen(seed(hostSeed), r, func(ed25519.PublicKey) Access { return access })
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		options, err := base(seed(samSeed))
		if err != nil {
			t.Fatal(err)
		}
		sam, err := libp2p.New(append(options, libp2p.NoListenAddrs)...)
		if err != nil {
			t.Fatal(err)
		}
		defer sam.Close()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		sam.Connect(ctx, straightTo(l)) // may only find out later that it was refused
		s, err := sam.NewStream(ctx, l.node.ID(), protocolID)
		if err == nil {
			go func() {
				if c, err := l.Accept(); err == nil {
					io.Copy(c, c)
				}
			}()
			s.SetDeadline(time.Now().Add(5 * time.Second))
			s.Write([]byte("hello"))
			_, err = s.Read(make([]byte, 5))
		}
		if (err == nil) != open {
			t.Errorf("access %d: %v", access, err)
		}
	}
}

func TestThereIsRoomForManyConnections(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	l, err := Listen(seed(hostSeed), r, func(ed25519.PublicKey) Access { return Member })
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	reach(t, l)
	go func() {
		for {
			if _, err := l.Accept(); err != nil {
				return
			}
		}
	}()
	for i := range 20 { // libp2p allows 16
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		if _, err := dialer(t, byte(100+i), r, false).Dial(ctx); err != nil {
			t.Fatalf("connection %d: %v", i+1, err)
		}
		cancel()
	}
}

// To the host, everyone who comes through the relay has the relay's address.
// libp2p does not limit loopback, so a relay on this machine would not show it.
func TestTheRelaysAddressIsNotOnePerson(t *testing.T) {
	t.Parallel()
	for _, ip := range []string{"192.0.2.1", "2001:db8::1"} {
		r := Relay{netip.AddrPortFrom(netip.MustParseAddr(ip), 4001), public25519(relaySeed)}
		l, err := Listen(seed(hostSeed), r, func(ed25519.PublicKey) Access { return Stranger })
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		from := func(ip string) (allowed int) {
			family := "/ip4/"
			if strings.Contains(ip, ":") {
				family = "/ip6/"
			}
			at := ma.StringCast(family + ip + "/udp/4001/quic-v1")
			for range 25 {
				if c, err := l.node.Network().ResourceManager().OpenConnection(network.DirInbound, false, at); err == nil {
					defer c.Done()
					allowed++
				}
			}
			return allowed
		}
		if got := from(ip); got != 25 {
			t.Errorf("%s: %d of 25 through the relay", ip, got)
		}
		if got := from("198.51.100.1"); got != 8 {
			t.Errorf("%d from another address", got)
		}
	}
}

func TestTheRelayServesOnlyItsHosts(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	echo(t, r)
	l, err := Listen(seed(eveSeed), r, func(ed25519.PublicKey) Access { return Member })
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for end := time.Now().Add(10 * time.Second); errors.Is(l.Problem(), errNotYet) && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
	}
	if err := l.Problem(); !errors.Is(err, ErrNotServed) {
		t.Errorf("a host that was not listed: %v", err)
	}
}

func TestTheRelayMustHaveItsKey(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	echo(t, r)
	r.Key = public25519(eveSeed)
	if _, err := say(dialer(t, samSeed, r, false), "hello"); err == nil || !strings.Contains(err.Error(), "relay does not answer") {
		t.Errorf("an impostor relay: %v", err)
	}
}

func TestBothSidesRecoverFromARelayRestart(t *testing.T) {
	t.Parallel()
	r, stop := startRelay(t, netip.AddrPort{})
	echo(t, r)
	d := dialer(t, samSeed, r, false)
	if _, err := say(d, "before"); err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := say(d, "during"); err == nil {
		t.Error("reached the host without a relay")
	}
	startRelay(t, r.Addr)
	began := time.Now()
	for {
		_, err := say(d, "after")
		if err == nil {
			break
		}
		d.Drop()
		if time.Since(began) > 60*time.Second {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
	}
	t.Logf("recovered in %s", time.Since(began))
}

// Nobody learns which networks the others are on.
func TestPrivateAddressesStayPrivate(t *testing.T) {
	t.Parallel()
	r, _ := startRelay(t, netip.AddrPort{})
	l := echo(t, r)
	d := dialer(t, samSeed, r, true)
	if _, err := say(d, "hello"); err != nil {
		t.Fatal(err)
	}
	for _, a := range l.node.Addrs() {
		if !relayed(a) {
			t.Errorf("the host announces %s", a)
		}
	}
	if got := d.node.Addrs(); len(got) != 0 {
		t.Errorf("a member announces %s", got)
	}
	for _, a := range l.node.Peerstore().Addrs(d.node.ID()) {
		if !relayed(a) {
			t.Errorf("the host learned %s about a member", a)
		}
	}
	var all []ma.Multiaddr
	for _, ip := range []string{"192.168.1.2", "10.0.0.1", "127.0.0.1", "100.70.1.2", "169.254.169.254", "0.0.0.0", "8.8.8.8"} {
		all = append(all, ma.StringCast("/ip4/"+ip+"/udp/1/quic-v1"))
	}
	all = append(all, ma.StringCast("/ip6/64:ff9b:1::a00:1/udp/1/quic-v1"), ma.StringCast("/dns4/example.com/udp/1/quic-v1"))
	filter := publicOnly{func(p peer.ID) bool { return p == "member" }}
	if got := filter.FilterLocal("former", all); len(got) != 0 {
		t.Errorf("someone revoked is told %s", got)
	}
	for _, got := range [][]ma.Multiaddr{filter.FilterLocal("member", all), filter.FilterRemote("member", all)} {
		if len(got) != 1 || !strings.Contains(got[0].String(), "8.8.8.8") {
			t.Errorf("a hole punch uses %s", got)
		}
	}
	gate := gater{direct: func(peer.ID) bool { return true }}
	for _, a := range all {
		if got := gate.InterceptAddrDial("someone", a); got != strings.Contains(a.String(), "8.8.8.8") {
			t.Errorf("may dial %s: %v", a, got)
		}
	}
}

func TestParseRelay(t *testing.T) {
	key := FormatKey(public25519(relaySeed))
	for in, ok := range map[string]bool{
		"8.8.8.8:4001/" + key: true, "[2001:db8::1]:4001/" + key: true,
		"relay.example:4001/" + key: false, "0.0.0.0:4001/" + key: false, "8.8.8.8:0/" + key: false, "8.8.8.8/" + key: false,
		"224.0.0.1:4001/" + key: false, "8.8.8.8:4001": false, "8.8.8.8:4001/short": false, "8.8.8.8:4001/" + key + "/x": false, "": false,
	} {
		r, err := ParseRelay(in)
		if (err == nil) != ok {
			t.Errorf("%q: %v", in, err)
		}
		if ok && r.String() != in {
			t.Errorf("%q came back as %q", in, r)
		}
	}
}
