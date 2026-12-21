package webpush

import (
	"context"
	"database/sql"
	"net/url"
	"strings"

	"github.com/hive-controls/ops-cockpit/internal/store"
)

// MaxDevices is the most subscriptions the server keeps.
const MaxDevices = 10

// The states of one device, as the server can know them (the mechanism
// states of AGENTS.md invariant 8; "absent" is the server's own state when
// web push is off, and the page's when the browser cannot subscribe).
const (
	// StatePresentInert: subscribed, but no message is known to work: no
	// send has finished yet, or the last one failed (last_failure says how).
	StatePresentInert = "present-inert"
	// StateArmed: the push service accepted the latest message, and the
	// device has not confirmed it.
	StateArmed = "armed"
	// StateLive: the device confirmed the latest message with its receipt.
	StateLive = "live"
)

// Device is what the routes show of one subscription. It never holds the
// endpoint's path or the browser's keys, nor the push service's HTTP status
// (only Record has that). A time that is not known is "".
type Device struct {
	ID    string `json:"id"`
	Host  string `json:"host"` // the push service's host name
	KeyID string `json:"key_id"`
	// CreatedAt is when the subscription was stored.
	CreatedAt string `json:"created_at"`
	State     string `json:"state"`
	// LastAttemptAt is when the last finished send started and LastFailure
	// its kind ("" when it was accepted, or before any send):
	// unreachable, refused, auth, too-large or rate-limited. Why a
	// connection failed is in the server's log only.
	LastAttemptAt   string `json:"last_attempt_at"`
	LastFailure     string `json:"last_failure"`
	LastAcceptedAt  string `json:"last_accepted_at"`
	LastDeliveredAt string `json:"last_delivered_at"`
}

// Record is what ops-cockpit web-push list shows of one subscription: the
// Device and the push service's HTTP status of the last finished send
// (0: no answer came, or nothing was sent yet). The status is kept from the
// routes: with a push host the caller chose, it would tell that caller how a
// host answered a POST from the server's address. The server's log has it
// too.
type Record struct {
	Device
	LastStatus int `json:"last_status"`
}

// row is one stored subscription.
type row struct {
	id, endpoint    string
	p256dh, auth    []byte
	keyID           string
	createdAt       string
	sentN, doneN    int64
	acceptedN, ackN int64
	lastAttemptAt   sql.NullString
	lastStatus      sql.NullInt64
	lastFailure     sql.NullString
	lastAcceptedAt  sql.NullString
	lastDeliveredAt sql.NullString
	lastTestNs      int64
}

const rowCols = `id, endpoint, p256dh, auth, key_id, created_at, sent_n, done_n, accepted_n, ack_n,
	last_attempt_at, last_status, last_failure, last_accepted_at, last_delivered_at, last_test_ns`

func scanRow(sc interface{ Scan(...any) error }) (row, error) {
	var r row
	err := sc.Scan(&r.id, &r.endpoint, &r.p256dh, &r.auth, &r.keyID, &r.createdAt, &r.sentN, &r.doneN, &r.acceptedN, &r.ackN,
		&r.lastAttemptAt, &r.lastStatus, &r.lastFailure, &r.lastAcceptedAt, &r.lastDeliveredAt, &r.lastTestNs)
	return r, err
}

// state is the device's state (the State* constants), by the latest
// message whose send has finished: a send still under way changes nothing.
// The device's receipt counts even when it arrives before the push
// service's answer.
func (r row) state() string {
	switch {
	case r.ackN > 0 && r.ackN >= r.doneN:
		return StateLive
	case r.doneN > 0 && r.acceptedN == r.doneN && !r.lastFailure.Valid:
		return StateArmed
	}
	return StatePresentInert
}

func (r row) device() Device {
	return Device{
		ID: r.id, Host: endpointHost(r.endpoint), KeyID: r.keyID, CreatedAt: r.createdAt, State: r.state(),
		LastAttemptAt: r.lastAttemptAt.String, LastFailure: r.lastFailure.String,
		LastAcceptedAt: r.lastAcceptedAt.String, LastDeliveredAt: r.lastDeliveredAt.String,
	}
}

// endpointHost is the host name of a stored endpoint, lower case.
func endpointHost(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// querier reads: the database outside a transaction, or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func loadRows(ctx context.Context, q querier, where string, args ...any) ([]row, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+rowCols+` FROM webpush_subscriptions WHERE `+where+` ORDER BY created_ns, id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		r, err := scanRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// List returns every stored subscription, oldest first, as a Record: the
// operator's ops-cockpit web-push list. It only reads.
func List(ctx context.Context, db *store.DB) ([]Record, error) {
	rows, err := loadRows(ctx, db, "1")
	if err != nil {
		return nil, err
	}
	out := make([]Record, 0, len(rows))
	for _, r := range rows {
		out = append(out, Record{Device: r.device(), LastStatus: int(r.lastStatus.Int64)})
	}
	return out, nil
}

// Forget removes one subscription (id) or, with all, every one, and returns
// how many it removed: the operator's ops-cockpit web-push forget, the way
// to drop a lost device. A removed device gets no more pushes; the browser
// itself still holds its subscription until it is turned off there.
func Forget(ctx context.Context, db *store.DB, id string, all bool) (int64, error) {
	q, args := "DELETE FROM webpush_subscriptions WHERE id = ?", []any{id}
	if all {
		q, args = "DELETE FROM webpush_subscriptions", nil
	}
	res, err := db.Unguarded().ExecContext(ctx, q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// validID reports a subscription id: 32 lowercase hexadecimal characters.
func validID(id string) bool { return lowerHex(id, 32) }

func lowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if c := s[i]; !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}
