package webpush

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"syscall"
	"testing"
	"time"
)

// a4 is the IPv4 address a.b.c.d. The tests write private addresses as
// octets, as transport.go does, so that none appears as text.
func a4(a, b, c, d byte) netip.Addr { return netip.AddrFrom4([4]byte{a, b, c, d}) }

func a6(s string) netip.Addr { return netip.MustParseAddr(s) }

// TestAddressRuleRefuses has one case for each refused range, and the forms
// that carry an IPv4 address inside an IPv6 one.
func TestAddressRuleRefuses(t *testing.T) {
	for name, a := range map[string]netip.Addr{
		"this network 0/8":          a4(0, 1, 2, 3),
		"unspecified IPv4":          a4(0, 0, 0, 0),
		"private 10/8":              a4(10, 1, 2, 3),
		"shared 100.64/10 (CGNAT)":  a4(100, 100, 1, 2),
		"shared 100.64/10 top":      a4(100, 127, 255, 254),
		"loopback 127/8":            a4(127, 0, 0, 1),
		"loopback 127/8 other":      a4(127, 9, 9, 9),
		"link-local 169.254/16":     a4(169, 254, 169, 254),
		"private 172.16/12":         a4(172, 16, 0, 1),
		"private 172.16/12 top":     a4(172, 31, 255, 254),
		"IETF 192.0.0/24":           a4(192, 0, 0, 9),
		"TEST-NET-1 192.0.2/24":     a4(192, 0, 2, 1),
		"6to4 relay 192.88.99/24":   a4(192, 88, 99, 1),
		"private 192.168/16":        a4(192, 168, 1, 1),
		"benchmarking 198.18/15":    a4(198, 19, 0, 1),
		"TEST-NET-2 198.51.100/24":  a4(198, 51, 100, 1),
		"TEST-NET-3 203.0.113/24":   a4(203, 0, 113, 1),
		"multicast 224/4":           a4(224, 0, 0, 251),
		"reserved 240/4":            a4(240, 0, 0, 1),
		"broadcast":                 a4(255, 255, 255, 255),
		"IPv6 unspecified":          a6("::"),
		"IPv6 loopback":             a6("::1"),
		"IPv4-compatible":           a6("::a00:1"),
		"unique-local fc00::/7":     a6("fd12:3456::1"),
		"unique-local fc00::/7 low": a6("fc00::1"),
		"link-local fe80::/10":      a6("fe80::1"),
		"site-local fec0::/10":      a6("fec0::1"),
		"multicast ff00::/8":        a6("ff02::1"),
		"discard 100::/64":          a6("100::1"),
		"Teredo 2001::/32":          a6("2001:0:4136:e378::1"),
		"benchmarking 2001:2::/48":  a6("2001:2::1"),
		"documentation 2001:db8":    a6("2001:db8::1"),
		"documentation 3fff::/20":   a6("3fff::1"),
		"local NAT64 64:ff9b:1::":   a6("64:ff9b:1::1"),
		"mapped loopback":           a6("::ffff:7f00:1"),
		"mapped private 10/8":       a6("::ffff:a00:1"),
		"mapped CGNAT":              a6("::ffff:6440:1"),
		"mapped link-local":         a6("::ffff:a9fe:a9fe"),
		"NAT64 of loopback":         a6("64:ff9b::7f00:1"),
		"NAT64 of private 192.168":  a6("64:ff9b::c0a8:101"),
		"NAT64 of link-local":       a6("64:ff9b::a9fe:a9fe"),
		"6to4 of loopback":          a6("2002:7f00:1::1"),
		"6to4 of private 10/8":      a6("2002:a00:1::1"),
		"6to4 of CGNAT":             a6("2002:6440:1::1"),
		"zoned link-local":          a6("fe80::1%eth0"),
		"zoned global":              a6("2a01::1%eth0"),
		"zoned mapped public":       a6("::ffff:102:304%eth0"),
		"invalid":                   {},
	} {
		if err := checkAddr(a); err == nil {
			t.Errorf("%s: %s accepted", name, a)
		} else if !errors.Is(err, errAddress) {
			t.Errorf("%s: the error does not wrap errAddress: %v", name, err)
		}
	}
}

func TestAddressRuleAccepts(t *testing.T) {
	for _, a := range []netip.Addr{
		a4(1, 2, 3, 4),
		a4(100, 63, 255, 255), // just below the shared range
		a4(100, 128, 0, 0),    // just above it
		a4(172, 15, 255, 255),
		a4(172, 32, 0, 0),
		a4(198, 20, 0, 1),
		a4(223, 255, 255, 254),
		a6("2a01::1"),
		a6("2600::1"),
		a6("::ffff:102:304"),   // mapped 1.2.3.4
		a6("64:ff9b::102:304"), // NAT64 of 1.2.3.4
		a6("2002:102:304::1"),  // 6to4 of 1.2.3.4
	} {
		if err := checkAddr(a); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
}

func TestControlAddress(t *testing.T) {
	for _, c := range []struct {
		network, address string
		ok               bool
	}{
		{"tcp4", "1.2.3.4:443", true},
		{"tcp6", "[2a01::1]:443", true},
		{"tcp4", "1.2.3.4:80", false},
		{"tcp4", "1.2.3.4:8443", false},
		{"udp4", "1.2.3.4:443", false},
		{"tcp", "1.2.3.4:443", false},
		{"tcp4", netip.AddrPortFrom(a4(127, 0, 0, 1), 443).String(), false},
		{"tcp4", netip.AddrPortFrom(a4(10, 0, 0, 1), 443).String(), false},
		{"tcp6", "[::1]:443", false},
		{"tcp4", "push.example.net:443", false},
		{"tcp4", "garbage", false},
	} {
		err := controlAddress(c.network, c.address, nil)
		if (err == nil) != c.ok {
			t.Errorf("%s %s: err = %v, want ok = %v", c.network, c.address, err, c.ok)
		}
	}
}

// TestGuardedDialerRefusesBeforeConnecting: the production dialer has the
// address rule installed, and it runs before the connect.
func TestGuardedDialerRefusesBeforeConnecting(t *testing.T) {
	for _, addr := range []string{
		netip.AddrPortFrom(a4(127, 0, 0, 1), 443).String(),
		netip.AddrPortFrom(a4(169, 254, 169, 254), 443).String(),
		"[::1]:443",
		"[::ffff:7f00:1]:443",
	} {
		_, err := guardedDialer().DialContext(context.Background(), "tcp", addr)
		if !errors.Is(err, errAddress) {
			t.Errorf("%s: err = %v, want the address rule's refusal", addr, err)
		}
	}
}

// fakeDNS answers A queries with the next address of answers (the last one
// repeats) and AAAA queries with nothing, over the stream framing the Go
// resolver uses for a connection that is not a packet connection.
type fakeDNS struct {
	mu      sync.Mutex
	answers []netip.Addr
	asked   int
}

func (f *fakeDNS) resolver() *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		client, server := net.Pipe()
		go f.serve(server)
		return client, nil
	}}
}

func (f *fakeDNS) serve(c net.Conn) {
	defer c.Close()
	for {
		var n [2]byte
		if _, err := io.ReadFull(c, n[:]); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(n[:]))
		if _, err := io.ReadFull(c, q); err != nil || len(q) < 12 {
			return
		}
		// The question: a name of labels ending in a zero octet, then type
		// and class.
		end := 12
		for end < len(q) && q[end] != 0 {
			end += int(q[end]) + 1
		}
		end += 5
		if end > len(q) {
			return
		}
		qtype := binary.BigEndian.Uint16(q[end-4:])
		resp := append([]byte{}, q[:2]...)                      // id
		resp = append(resp, 0x81, 0x80, 0, 1, 0, 0, 0, 0, 0, 0) // response, no error, one question
		resp = append(resp, q[12:end]...)
		if qtype == 1 {
			f.mu.Lock()
			a := f.answers[min(f.asked, len(f.answers)-1)]
			f.asked++
			f.mu.Unlock()
			resp[7] = 1 // one answer
			ip := a.As4()
			resp = append(resp, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 0, 0, 4)
			resp = append(resp, ip[:]...)
		}
		out := binary.BigEndian.AppendUint16(nil, uint16(len(resp)))
		if _, err := c.Write(append(out, resp...)); err != nil {
			return
		}
	}
}

var errStopped = errors.New("stopped by the test after the address rule allowed the address")

// TestAddressRuleHoldsAgainstRebinding: a name that resolves to a public
// address and then to a private one. The rule runs on each connect, on the
// address the dialer is about to connect to, so the second connect is
// refused whatever the name resolved to before.
func TestAddressRuleHoldsAgainstRebinding(t *testing.T) {
	dns := &fakeDNS{answers: []netip.Addr{a4(1, 2, 3, 4), a4(127, 0, 0, 1)}}
	d := guardedDialer()
	d.Resolver = dns.resolver()
	var allowed []string
	var mu sync.Mutex
	rule := d.Control
	d.Control = func(network, address string, c syscall.RawConn) error {
		if err := rule(network, address, c); err != nil {
			return err
		}
		mu.Lock()
		allowed = append(allowed, address)
		mu.Unlock()
		return errStopped // never connect to the public address in a test
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := d.DialContext(ctx, "tcp", "push.example.test:443")
	if !errors.Is(err, errStopped) {
		t.Fatalf("first connect: err = %v, want the public address allowed", err)
	}
	_, err = d.DialContext(ctx, "tcp", "push.example.test:443")
	if !errors.Is(err, errAddress) {
		t.Fatalf("second connect: err = %v, want the address rule's refusal", err)
	}
	if len(allowed) != 1 || allowed[0] != "1.2.3.4:443" {
		t.Fatalf("allowed %v", allowed)
	}
}

// TestClientHasNoProxyAndFollowsNoRedirect: the client's own settings (the
// redirect is also tested against a server in sender_test.go).
func TestClientHasNoProxyAndFollowsNoRedirect(t *testing.T) {
	c := newClient(guardedDialer().DialContext, nil)
	tr, ok := c.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport %T", c.Transport)
	}
	if tr.Proxy != nil {
		t.Error("the transport has a proxy function: a proxy would hide the target from the address rule")
	}
	if tr.TLSHandshakeTimeout != handshakeTimeout || tr.TLSHandshakeTimeout > 5*time.Second {
		t.Errorf("TLS handshake timeout %v", tr.TLSHandshakeTimeout)
	}
	if tc := tr.TLSClientConfig; tc == nil || tc.InsecureSkipVerify || tc.MinVersion < tls.VersionTLS12 {
		t.Error("the client skips certificate verification or accepts TLS below 1.2")
	}
	if tr.DisableCompression != true || tr.MaxResponseHeaderBytes != maxHeaderBytes {
		t.Error("compression on or the header block unbounded")
	}
	if c.CheckRedirect == nil || !errors.Is(c.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Error("the client follows redirects")
	}
	if d := guardedDialer(); d.Timeout != dialTimeout || d.Timeout > 5*time.Second || d.Control == nil {
		t.Errorf("dialer timeout %v, control set %v", d.Timeout, d.Control != nil)
	}
}
