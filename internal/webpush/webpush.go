// Package webpush is the web push lane: it tells the owner's subscribed
// browsers (RFC 8030) that a request a machine uploaded is waiting for
// approval. It is the server's one outbound network path. The encryption and
// the server's signed token are in package wpcrypto.
//
// It owns the table webpush_subscriptions and, only when the operator turns
// it on (--web-push, which needs --approvals; internal/config "Web push"),
// these routes. They are the browser's own channel to this server, like the
// session cookie, and not part of the wire contract:
//
//	GET    /v1/web-push/key                    read     the server key: {public_key, key_id}
//	PUT    /v1/web-push/subscription           person   store this browser's subscription
//	POST   /v1/web-push/devices                person   every device (a POST: the person tier refuses GET)
//	POST   /v1/web-push/subscription/{id}/test person   queue a test push to one device
//	DELETE /v1/web-push/subscription/{id}      person   remove one device
//	POST   /v1/web-push/ack                    none     a device's delivery receipt
//
// Off (the default), Feature registers no route and the lane derives no key,
// makes no sender, reads and writes nothing and connects nowhere: every path
// above answers 404 like any unknown route under /v1/. The table is created
// either way, so turning it on later needs no migration, and the operator
// commands ops-cockpit web-push list and forget (List, Forget) work either way.
//
// # When a push is sent
//
// The approvals lane calls feature.Notifier once for each new request a
// machine uploaded that is stored pending with more than 5 seconds of its
// pending life left. Nothing else is pushed: not an admin upload, a retry of
// an upload, an answer, a status report or an expiry. The notice goes on a
// queue of 32 and the call returns at once; when the queue is full the
// notice is dropped and one warning names the request id. One worker takes
// notices in order and sends each to every stored device of the current
// server key, in parallel; it stops when the server's base context ends. A
// new subscription gets one test push, unless the server has queued 10 test
// pushes in the last minute (a sliding window over new devices and the test
// route together; approval pushes are not counted): then it still gets its
// 201 and the log has one line. The push's TTL ends when the request
// stops waiting (60 seconds for a test), and its Topic is the request id.
//
// # The payload
//
// Data only, never text the server chose; the device's service worker writes
// the notification from fixed strings (payload.go has the fields). An
// approval carries the request id, when it stops waiting and the machine id
// (cut to MaxPayloadMachineID characters, and left out unless it passes the
// server's machine id rule), and nothing else of the request: no command,
// repository, folder, harness, approval code or label.
//
// # The server key
//
// The server key (VAPID, RFC 8292) is derived from the session key
// (feature.Keys, purpose "web push vapid v1"; read as a P-256 scalar, derived
// again under "/1", "/2", ... in the rare case it is not one), so there is no
// key file of its own: it shares the session key's file, backup and
// rotation. Its id is the first 8 hex digits of SHA-256 of the public key.
// At start every subscription made with another key id is deleted, because
// a push service refuses a message signed with any key but the one the
// subscription was made with.
//
// # Subscriptions
//
// At most MaxDevices. A PUT is idempotent: 201 for a new subscription, 200
// when the server already holds exactly it. It must pass CheckEndpoint (400,
// naming the rule broken and never the endpoint), a browser key that is a
// valid P-256 point (400) and an authentication secret of 16 octets (400),
// and name the current key id (409); an eleventh device is 409. "replaces"
// removes the device's earlier subscription. A test push is at most one per
// device every 30 seconds, and at most 10 a minute for the whole server
// (429 with Retry-After). A subscription is not tied to a session: it
// ends when the browser removes it, the operator forgets it, the push
// service answers 404 or 410, or the server key changes.
//
// # State of a device
//
// Messages to a device are numbered. present-inert: no send finished yet, or
// the last one failed (last_failure: unreachable, refused, auth, too-large or
// rate-limited; a 5xx after its retry is unreachable). armed: the push
// service accepted the latest message (201; any other 2xx is refused). live:
// the device confirmed the latest message with its receipt. A send still
// under way changes nothing. Why a connection failed (an address refused,
// an own network, a name not resolved, a connection that failed) is in the
// log only: every
// field a caller can read is the same for all of them, so the routes cannot
// be used to probe the server's own network.
//
// # The receipt
//
// Each payload carries ack, an HMAC-SHA256 under a key derived for the
// purpose "web push ack v1" of the subscription id and the message number,
// cut to 16 octets. Only the device can read it. POST /v1/web-push/ack needs
// no credential (the phone's session has often ended) and answers 204
// whatever it decides; only a body over MaxAckBody is 413. It accepts a
// receipt whose MAC is right (compared in constant time) for the latest
// message given out to that device, once, and then sets ack_n and
// last_delivered_at and nothing else.
//
// # The endpoint is a URL a browser hands the server
//
// So the sender could be pointed at any address. Two checks hold it to
// public unicast addresses on port 443. CheckEndpoint, when a subscription
// arrives and again before each send: an absolute https URL, port 443, a
// DNS name, no user info, no fragment, at most MaxEndpointBytes. Then, when
// the socket connects, the address actually connected to must be public
// unicast: no loopback, private, shared (CGNAT), link-local, unique-local,
// multicast, unspecified, documentation or benchmarking address, also not
// when it is written inside an IPv4-mapped, NAT64 or 6to4 address, and no
// address with an ISATAP interface id. It must also not be an address of
// one of the server's own interfaces or inside an interface's prefix, so the
// server's own public addresses and the global addresses of its own network
// are refused; when the interfaces cannot be read, every connect is refused.
// Because the second check runs at connect time, a name that resolves to
// another address later (DNS rebinding) is checked again. Redirects are
// never followed and no proxy is used. The rules are in transport.go.
//
// What the checks do not refuse: a global prefix that is routed to the
// server's network some other way than through one of its interfaces. An
// egress firewall closes that.
//
// The lane depends on the one-method Pusher; NewSender is the only way to
// make the real sender, and it always connects through the guarded
// transport (a test of this package holds every other use of its seam to
// this file's tests).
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
// renewed when less than one hour of it is left, at most 64 of them (on
// overflow the expired go first, then the one that expires soonest).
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
// when it is 1 to 40 letters. The lane logs subscription ids, host names,
// counts and the key id. Nothing logs the endpoint's path (with the server
// key it is enough to send to the device), the browser's keys, the token,
// the payload or a receipt, and never a Go error of the request, which
// quotes the whole URL.
package webpush
