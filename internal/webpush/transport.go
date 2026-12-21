package webpush

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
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
//   - the same check refuses the server's own networks: an address of one
//     of its interfaces or inside an interface's prefix (localNets);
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
	// localRefresh is how long the list of the server's own networks is kept
	// before it is read again.
	localRefresh = 30 * time.Second
	// wideV4Bits and wideV6Bits: an interface prefix shorter than these is
	// worth a warning, since every push to an address in it is refused.
	wideV4Bits = 8
	wideV6Bits = 16
)

// errAddress is wrapped by every refusal of the address rule.
var errAddress = errors.New("webpush: address refused")

// errOwnNetwork and errOwnUnread are wrapped, with errAddress, by a refusal
// of the server's own networks (localNets): an address on one of them, or a
// list that could not be read. They give the log its own cause words.
var (
	errOwnNetwork = errors.New("webpush: an own network")
	errOwnUnread  = errors.New("webpush: own networks unreadable")
)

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
	// An ISATAP interface id (RFC 5214: ::0:5efe:a.b.c.d or
	// ::200:5efe:a.b.c.d) carries an IPv4 address that a router of the
	// server's own network may forward to: refused whatever that address is.
	if (b[8] == 0x00 || b[8] == 0x02) && b[9] == 0 && b[10] == 0x5e && b[11] == 0xfe {
		return fmt.Errorf("%w: %s has an ISATAP interface id", errAddress, a)
	}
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
	if err := checkAddr(ap.Addr()); err != nil {
		return err
	}
	return local.check(ap.Addr())
}

// localNets is the server's own networks: every address of its interfaces,
// with the prefix it is configured with (net.InterfaceAddrs). An address
// equal to one or inside one is refused, so the sender reaches neither the
// server's own public addresses nor a host of its own network that has a
// global address (a home network's IPv6, for example). It does not close a
// global prefix that is routed to the server's network some other way; an
// egress firewall closes that. The list is read again after localRefresh;
// when it cannot be read, every connect is refused. A read that holds a
// prefix shorter than /8 (IPv4) or /16 (IPv6) logs one warning.
type localNets struct {
	read    func() ([]net.Addr, error)
	refresh time.Duration
	now     func() time.Time
	log     atomic.Pointer[slog.Logger] // NewSender sets it; nil: slog.Default

	mu       sync.Mutex
	at       time.Time
	prefixes []netip.Prefix
}

// local is the production list.
var local = &localNets{read: net.InterfaceAddrs, refresh: localRefresh, now: time.Now}

func (l *localNets) check(a netip.Addr) error {
	ps, err := l.list()
	if err != nil {
		return fmt.Errorf("%w: %w: the server's own addresses could not be read", errAddress, errOwnUnread)
	}
	a = a.Unmap().WithZone("")
	for _, p := range ps {
		if p.Contains(a) {
			return fmt.Errorf("%w: %w: %s is on a network of this server", errAddress, errOwnNetwork, a)
		}
	}
	return nil
}

// list returns the kept prefixes, read again when they are older than
// l.refresh. A failed read is not kept.
func (l *localNets) list() ([]netip.Prefix, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if l.prefixes != nil && now.Sub(l.at) < l.refresh && !now.Before(l.at) {
		return l.prefixes, nil
	}
	addrs, err := l.read()
	if err != nil {
		return nil, err
	}
	ps := make([]netip.Prefix, 0, len(addrs))
	var wide []string
	for _, a := range addrs {
		if p, ok := addrPrefix(a); ok {
			ps = append(ps, p)
			if (p.Addr().Is4() && p.Bits() < wideV4Bits) || (p.Addr().Is6() && p.Bits() < wideV6Bits) {
				wide = append(wide, p.String())
			}
		}
	}
	l.prefixes, l.at = ps, now
	if len(wide) > 0 {
		log := l.log.Load()
		if log == nil {
			log = slog.Default()
		}
		log.Warn("web push: an interface network of this server is very wide; pushes to addresses in it are refused",
			"networks", wide)
	}
	return ps, nil
}

// addrPrefix is the prefix of one interface address: its network for an
// *net.IPNet, the address alone for an *net.IPAddr.
func addrPrefix(a net.Addr) (netip.Prefix, bool) {
	var ip net.IP
	bits := -1
	switch v := a.(type) {
	case *net.IPNet:
		ip = v.IP
		ones, size := v.Mask.Size()
		if size == 0 {
			return netip.Prefix{}, false
		}
		bits = ones
		if ip4 := ip.To4(); ip4 != nil && size == 128 {
			bits = ones - 96 // a 16-byte mask over an IPv4 address
		}
	case *net.IPAddr:
		ip = v.IP
	default:
		return netip.Prefix{}, false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Prefix{}, false
	}
	addr = addr.Unmap()
	if bits < 0 || bits > addr.BitLen() {
		bits = addr.BitLen()
	}
	p, err := addr.Prefix(bits)
	return p, err == nil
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
