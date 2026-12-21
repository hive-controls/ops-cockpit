package webpush

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// MaxEndpointBytes is the longest endpoint URL a subscription may hold.
const MaxEndpointBytes = 2048

// ErrEndpoint is wrapped by every refusal of CheckEndpoint.
var ErrEndpoint = errors.New("webpush: endpoint refused")

func refuseEndpoint(why string) error { return fmt.Errorf("%w: %s", ErrEndpoint, why) }

// CheckEndpoint is the URL rule for the endpoint a browser hands the server:
// an absolute https URL of at most MaxEndpointBytes, with no user info and
// no fragment, whose host is a DNS name (not an IP literal) and whose port
// is absent or 443. It is the first of the two checks against request
// forgery; the second, on the address actually connected to, runs when the
// socket connects (transport.go). The routes call it when a subscription
// arrives, and the sender calls it again before each send.
func CheckEndpoint(raw string) error {
	if len(raw) > MaxEndpointBytes {
		return refuseEndpoint(fmt.Sprintf("longer than %d bytes", MaxEndpointBytes))
	}
	if strings.Contains(raw, "#") {
		return refuseEndpoint("has a fragment")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return refuseEndpoint("not a URL")
	}
	if !u.IsAbs() || u.Opaque != "" || u.Host == "" {
		return refuseEndpoint("not an absolute URL")
	}
	if u.Scheme != "https" {
		return refuseEndpoint("the scheme is not https")
	}
	if u.User != nil {
		return refuseEndpoint("has user info")
	}
	host, port := u.Hostname(), u.Port()
	if port != "" && port != "443" || strings.HasSuffix(u.Host, ":") {
		return refuseEndpoint("the port is not 443")
	}
	if !isDNSName(host) {
		return refuseEndpoint("the host is not a DNS name")
	}
	return nil
}

// isDNSName reports whether host is a DNS name in the form of RFC 1123
// section 2.1: dot-separated labels of letters, digits and hyphens, each of
// 1 to 63 characters and not starting or ending with a hyphen, at most 253
// characters in all. The last label must not be all digits, so no IP
// literal passes, nor a numeric form some resolvers read as an IPv4 address
// ("2130706433", "127.1"). A name such as "0x7f", which some resolvers also
// read as an address, passes here; the address check refuses it when it
// connects.
func isDNSName(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}
