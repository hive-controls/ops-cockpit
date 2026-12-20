package session

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Sign-in rate limit: a token bucket per client address, addrBurst attempts
// at once, then one more every addrInterval. Every attempt counts, successful
// or not.
//
// There is deliberately no global bucket: any shared budget can be spent by
// an attacker with many addresses (IPv6 prefixes are cheap) to keep the
// operator out. The per-address bucket is the guard against guessing (the
// login secret is at least 32 bytes, so guessing is hopeless anyway); the
// work per attempt is one SHA-256 and a constant-time compare.
const (
	addrBurst      = 5
	addrInterval   = 12 * time.Second // 5 a minute per address
	maxAddrEntries = 4096
)

type bucket struct {
	tokens float64
	at     time.Time
}

func (b *bucket) refill(now time.Time, burst int, every time.Duration) {
	b.tokens = math.Min(float64(burst), b.tokens+float64(now.Sub(b.at))/float64(every))
	b.at = now
}

// wait is how long until the bucket holds one token.
func (b *bucket) wait(every time.Duration) time.Duration {
	if b.tokens >= 1 {
		return 0
	}
	return time.Duration((1 - b.tokens) * float64(every))
}

// limiter is the sign-in rate limiter. Its memory is bounded: an address has
// an entry only after it took a token, an entry that has refilled to full is
// dropped (it is then the same as no entry), and the number of entries is
// capped at maxEntries. When the table is full and nothing has refilled, one
// entry is evicted to admit the new address: a full table never refuses a
// new address, so filling it cannot lock the operator out. Eviction only
// gives an attacker who controls more than maxEntries addresses at once
// fresh guesses at a secret too long to guess.
type limiter struct {
	mu         sync.Mutex
	addrs      map[string]*bucket
	maxEntries int
}

func newLimiter() *limiter {
	return &limiter{addrs: map[string]*bucket{}, maxEntries: maxAddrEntries}
}

// allow takes one attempt for addr at now, or returns how long to wait.
func (l *limiter) allow(addr string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.addrs[addr]
	if ok {
		b.refill(now, addrBurst, addrInterval)
	} else {
		b = &bucket{tokens: addrBurst, at: now}
	}
	if w := b.wait(addrInterval); w > 0 {
		return false, w
	}
	if !ok {
		if len(l.addrs) >= l.maxEntries {
			l.prune(now)
		}
		for k := range l.addrs {
			if len(l.addrs) < l.maxEntries {
				break
			}
			delete(l.addrs, k)
		}
		l.addrs[addr] = b
	}
	b.tokens--
	return true, 0
}

// prune drops entries that have refilled to full.
func (l *limiter) prune(now time.Time) {
	for k, b := range l.addrs {
		b.refill(now, addrBurst, addrInterval)
		if b.tokens >= addrBurst {
			delete(l.addrs, k)
		}
	}
}

func (l *limiter) entries() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.addrs)
}

// retryAfterSeconds rounds a wait up to whole seconds, at least one.
func retryAfterSeconds(d time.Duration) int {
	return max(1, int(math.Ceil(d.Seconds())))
}

// clientAddr is the rate-limit key for a request. By default it is the
// connection's peer address (RemoteAddr); forwarding headers are ignored,
// because any client can send them. With --behind-tls-proxy it is the
// right-most X-Forwarded-For entry, the one the proxy in front of the server
// appended (entries to its left are client-supplied and ignored); if that
// header is absent or unparsable, the peer address. Exactly one trusted
// proxy hop is assumed: with several, the key is the nearest proxy's peer.
// A loopback bind reached through a local tunnel or proxy needs
// --behind-tls-proxy, or every client is 127.0.0.1 and shares one bucket.
// IPv6 addresses are keyed by their /64, since one client typically holds a
// whole /64.
func clientAddr(r *http.Request, behindProxy bool) string {
	if behindProxy {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			if a, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1])); err == nil {
				return addrKey(a)
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return addrKey(a)
	}
	return host
}

func addrKey(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	if a.Is6() {
		p, _ := a.Prefix(64)
		return p.String()
	}
	return a.String()
}
