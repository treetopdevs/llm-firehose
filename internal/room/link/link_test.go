package link

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p"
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
	echo(t, r)
	if got, err := say(dialer(t, eveSeed, r, false), "hello"); err == nil {
		t.Errorf("a stranger got %q", got)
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
	var local []ma.Multiaddr
	for _, a := range l.node.Network().ListenAddresses() {
		local = append(local, ma.StringCast(strings.Replace(a.String(), "0.0.0.0", "127.0.0.1", 1)))
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := impostor.Connect(ctx, peer.AddrInfo{ID: l.node.ID(), Addrs: local}); err != nil {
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
		time.Sleep(200 * time.Millisecond)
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
	filter := publicOnly{func(p peer.ID) bool { return p == "member" }}
	if got := filter.FilterLocal("former", all); len(got) != 0 {
		t.Errorf("someone revoked is told %s", got)
	}
	for _, got := range [][]ma.Multiaddr{filter.FilterLocal("member", all), filter.FilterRemote("member", all)} {
		if len(got) != 1 || !strings.Contains(got[0].String(), "8.8.8.8") {
			t.Errorf("a hole punch uses %s", got)
		}
	}
	gate := gater{admit: nil}
	if i := slices.IndexFunc(all, func(a ma.Multiaddr) bool { return gate.InterceptAddrDial("someone", a) }); i != len(all)-1 {
		t.Errorf("may dial %s", all[i])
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
