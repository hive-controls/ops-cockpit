// Package webpush sends web push messages (RFC 8030) to the browsers that
// subscribed to them: the server's first outbound network path. The
// encryption and the server's signed token are in package wpcrypto.
//
// Nothing calls this package yet. The subscriptions table, the routes, the
// server key and the lane that sends a push when a request waits come later;
// they hand the sender its key, its contact and each subscription.
//
// # The endpoint is a URL a browser hands the server
//
// So the sender could be pointed at any address. Two checks hold it to
// public unicast addresses on port 443. CheckEndpoint, when a subscription
// arrives and again before each send: an absolute https URL, port 443, a
// DNS name, no user info, no fragment, at most MaxEndpointBytes. Then, when
// the socket
// connects, the address actually connected to must be public unicast: no
// loopback, private, shared (CGNAT), link-local, unique-local, multicast,
// unspecified, documentation or benchmarking address, also not when it is
// written inside an IPv4-mapped, NAT64 or 6to4 address. Because the second
// check runs at connect time, a name that resolves to another address later
// (DNS rebinding) is checked again. Redirects are never followed and no
// proxy is used. The rules are in transport.go.
//
// What the checks do not refuse: a global address of the server's own
// network, and the server's own public addresses. They are public unicast,
// so an egress firewall, or a later check against the server's own
// networks, has to close them.
//
// # One send
//
// Send encrypts the message for the subscription (padded to one size, so
// every message has the same length) and POSTs it with the headers of RFC
// 8030 and RFC 8292: Content-Encoding aes128gcm, TTL (the seconds left until
// the message's expiry), Urgency high, Topic (the first 32 characters of the
// base64url SHA-256 of the message's topic, so that a re-send replaces an
// undelivered copy) and Authorization "vapid t=<token>, k=<public key>".
// The token is ES256 with aud the endpoint's origin, exp 12 hours ahead and
// sub the sender's contact; one token is kept per push service origin and
// renewed when less than one hour of it is left.
//
// An attempt takes at most 10 seconds (connect 5, TLS handshake 5) and reads
// at most 4 KiB of the answer. A network error, a timeout or a 5xx is tried
// once more after 2 seconds, only while more than 10 seconds of the TTL are
// left. A 429 is tried once more after its Retry-After, only when that is at
// most 30 seconds and still inside the TTL. Every other answer is final.
//
// # What an answer means
//
//	201                         Accepted: the push service took the message
//	404, 410                    Gone: the subscription has ended; delete it
//	401, 403                    FailureAuth: the token or the key was refused
//	413                         FailureTooLarge: logged as an error (a bug: every message has one small size)
//	429 (after its retry)       FailureRateLimited
//	any other answer            FailureRefused: a 3xx, a 400, another 4xx, a 2xx that is not 201
//	network error, timeout, 5xx FailureUnreachable
//
// # Logging
//
// Each attempt logs the subscription id, the push service's host name, the
// status, the time taken, the attempt number and the failure kind, a fixed
// word for a network error, and from an error body only its "reason" token
// when it is 1 to 40 letters. It never logs the endpoint's path (with the
// server key it is enough to send to the device), the browser's keys, the
// token or the payload, and never a Go error of the request, which quotes
// the whole URL.
package webpush
