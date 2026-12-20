package bus

// Bounds. The size limits of a message are the contract's (cockpitapi
// limits.go, contract 1.3: the largest value a client may send and every
// conforming server must accept); this package imports them and holds no copy.
// A request over one is refused in the standard error shape (400, or 413 for
// sizes and counts), never truncated. The whole request is bound once, by the
// middleware chain, at cockpitapi.MaxRequestBytes; a batch of maximum-size
// messages is far larger than that, and a client splits it by encoded size as
// well as by count (the contract says so), so there is no cap of this lane's
// own on a request.
//
// Only what the contract does not size is local:
const (
	// maxIDBytes caps a message id and a machine id (the kit's SafeID rule).
	maxIDBytes = 128

	// defaultLimit is the page size when "limit" is absent: the kit's
	// default for `opskit bus inbox` and its local store.
	defaultLimit = 50
	// maxLimit is the largest page. A larger "limit" is clamped to it
	// (next_cursor then says more remain); the kit asks for 200 at most
	// to resolve an id prefix, and a user may ask for more with --limit.
	maxLimit = 500
	// maxListBytes bounds the encoded list reply. The kit client reads at
	// most 4 MiB of a reply and fails to decode a longer one, so a page is
	// cut at this size (always keeping its first message) and next_cursor
	// is set.
	maxListBytes = 3 << 20
	// maxCursorBytes caps the length of a cursor query value.
	maxCursorBytes = 512

	// defaultLeaseSeconds is the claim lease when lease_seconds is omitted:
	// the kit's store.defaultLeaseSeconds. The lease is report-only.
	defaultLeaseSeconds = 900
	// maxLeaseSeconds is the longest lease a claim may ask for.
	maxLeaseSeconds = 24 * 60 * 60
)

// Statuses of a message; the kit's store.Message statuses.
const (
	statusUnread     = "unread"
	statusInProgress = "in_progress"
	statusDone       = "done"
	statusFailed     = "failed"
)

// tsLayout is the one stored time form for the sender's created_at and the
// server's own times: RFC 3339, UTC, whole seconds.
const tsLayout = "2006-01-02T15:04:05Z"
