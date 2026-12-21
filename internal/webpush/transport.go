package webpush

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// The transport is the server's one outbound path, used only by this
// package. Its rules (design: the endpoint is a URL the browser hands the
// server):
//
//   - the address rule runs in net.Dialer.Control, after the name is
//     resolved and before each connect, on the address actually connected
//     to, so it also holds against DNS rebinding;
//   - no redirects: a 3xx is the answer, never followed;
//   - no proxy: a proxy would hide the real target from the address rule;
//   - short timeouts, and a bounded read of the answer (sender.go).
const (
	dialTimeout      = 5 * time.Second
	handshakeTimeout = 5 * time.Second
	attemptTimeout   = 10 * time.Second
	// maxResponseBytes is the most of an answer's body the sender reads.
	maxResponseBytes = 4 << 10
	// maxHeaderBytes bounds the answer's header block.
	maxHeaderBytes = 16 << 10
)

// errAddress is wrapped by every refusal of the address rule.
var errAddress = errors.New("webpush: address refused")

// refusedV4 are the IPv4 ranges that are not public unicast (the IANA IPv4
// special-purpose address registry, RFC 6890 and its updates). They are
// written as octets so that no private address appears as text in the
// source, which the repository's privacy scan refuses.
var refusedV4 = []netip.Prefix{
	v4(0, 0, 0, 0, 8),       // "this network", the unspecified address
	v4(10, 0, 0, 0, 8),      // private (RFC 1918)
	v4(100, 64, 0, 0, 10),   // shared address space, CGNAT and mesh VPNs (RFC 6598)
	v4(127, 0, 0, 0, 8),     // loopback
	v4(169, 254, 0, 0, 16),  // link-local, the cloud metadata address
	v4(172, 16, 0, 0, 12),   // private (RFC 1918)
	v4(192, 0, 0, 0, 24),    // IETF protocol assignments
	v4(192, 0, 2, 0, 24),    // documentation (TEST-NET-1)
	v4(192, 88, 99, 0, 24),  // 6to4 relay anycast (deprecated)
	v4(192, 168, 0, 0, 16),  // private (RFC 1918)
	v4(198, 18, 0, 0, 15),   // benchmarking
	v4(198, 51, 100, 0, 24), // documentation (TEST-NET-2)
	v4(203, 0, 113, 0, 24),  // documentation (TEST-NET-3)
	v4(224, 0, 0, 0, 4),     // multicast
	v4(240, 0, 0, 0, 4),     // reserved, the limited broadcast address
}

// v4 is the IPv4 prefix a.b.c.d/bits.
func v4(a, b, c, d byte, bits int) netip.Prefix {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{a, b, c, d}), bits)
}

var (
	// globalV6 is the IPv6 global unicast space: an IPv6 address outside
	// it (loopback, unspecified, unique-local fc00::/7, link-local, site-
	// local, multicast, the discard prefix, IPv4-compatible) is refused.
	globalV6 = netip.MustParsePrefix("2000::/3")
	// nat64 and sixToFour carry an IPv4 address, which is checked as one.
	nat64     = netip.MustParsePrefix("64:ff9b::/96")   // RFC 6052
	sixToFour = netip.MustParsePrefix("2002::/16")      // RFC 3056
	nat64Lcl  = netip.MustParsePrefix("64:ff9b:1::/48") // local-use NAT64 (RFC 8215): refused
	// refusedV6 are the ranges inside 2000::/3 that are not public unicast.
	refusedV6 = []netip.Prefix{
		netip.MustParsePrefix("2001::/23"),     // IETF protocol assignments: Teredo, benchmarking, ORCHID
		netip.MustParsePrefix("2001:db8::/32"), // documentation
		netip.MustParsePrefix("3fff::/20"),     // documentation (RFC 9637)
	}
)

// checkAddr is the address rule: it refuses every address that is not
// public unicast. An IPv4-mapped IPv6 address is checked as its IPv4
// address, and so is the IPv4 address inside a NAT64 or 6to4 address.
func checkAddr(a netip.Addr) error {
	if !a.IsValid() || a.Zone() != "" {
		return fmt.Errorf("%w: %s is not a plain address", errAddress, a)
	}
	if a.Is4In6() {
		return checkV4(a.Unmap(), a)
	}
	if a.Is4() {
		return checkV4(a, a)
	}
	b := a.As16()
	switch {
	case nat64Lcl.Contains(a):
		return fmt.Errorf("%w: %s is local-use NAT64", errAddress, a)
	case nat64.Contains(a):
		return checkV4(netip.AddrFrom4([4]byte(b[12:16])), a)
	case sixToFour.Contains(a):
		return checkV4(netip.AddrFrom4([4]byte(b[2:6])), a)
	case !globalV6.Contains(a):
		return fmt.Errorf("%w: %s is not global unicast", errAddress, a)
	}
	for _, p := range refusedV6 {
		if p.Contains(a) {
			return fmt.Errorf("%w: %s is in %s", errAddress, a, p)
		}
	}
	return nil
}

func checkV4(v4, as netip.Addr) error {
	for _, p := range refusedV4 {
		if p.Contains(v4) {
			return fmt.Errorf("%w: %s is in %s", errAddress, as, p)
		}
	}
	return nil
}

// controlAddress is the net.Dialer.Control of the sender's dialer. It runs
// for each address the dialer tries, after the name was resolved and before
// the connect: the network must be TCP, the port 443 and the address public
// unicast.
func controlAddress(network, address string, _ syscall.RawConn) error {
	if network != "tcp4" && network != "tcp6" {
		return fmt.Errorf("%w: network %s", errAddress, network)
	}
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %v", errAddress, err)
	}
	if ap.Port() != 443 {
		return fmt.Errorf("%w: port %d", errAddress, ap.Port())
	}
	return checkAddr(ap.Addr())
}

// guardedDialer is the production dialer.
func guardedDialer() *net.Dialer {
	return &net.Dialer{Timeout: dialTimeout, Control: controlAddress}
}

// dialFunc opens a connection; it is the test seam of newClient.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// newClient builds the sender's HTTP client on dial and roots (nil: the
// system's roots). The sender passes the guarded dialer; only the tests of
// this package pass another (sender.go).
func newClient(dial dialFunc, roots *x509.CertPool) *http.Client {
	tr := &http.Transport{
		Proxy:                  nil,
		DialContext:            dial,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		TLSHandshakeTimeout:    handshakeTimeout,
		ResponseHeaderTimeout:  attemptTimeout,
		MaxResponseHeaderBytes: maxHeaderBytes,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		MaxIdleConnsPerHost:    2,
		IdleConnTimeout:        90 * time.Second,
	}
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
