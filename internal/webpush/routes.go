package webpush

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
)

// The routes of the lane. They are the browser's own channel to this server
// and not part of the wire contract (cockpitapi), like the session cookie.
const (
	RouteKey          = "/v1/web-push/key"
	RouteSubscription = "/v1/web-push/subscription"
	RouteDevices      = "/v1/web-push/devices"
	RouteAck          = "/v1/web-push/ack"
	TestSuffix        = "/test"
)

// The body caps of the routes, in bytes. A longer body is 413.
const (
	// maxSubscriptionBody holds the longest endpoint, both keys, a key id
	// and a replaced id, with room for the JSON around them.
	maxSubscriptionBody = 4096
	// maxSmallBody is the cap of a route whose body is an empty object.
	maxSmallBody = 256
	// MaxAckBody is the cap of a receipt.
	MaxAckBody = 256
)

func (s *Service) routes(rt *httpapi.Router) {
	rt.HandleFunc("GET "+RouteKey, auth.RequireRead, s.handleKey)
	rt.HandleFunc("PUT "+RouteSubscription, auth.RequirePerson, s.handlePut)
	rt.HandleFunc("POST "+RouteDevices, auth.RequirePerson, s.handleDevices)
	rt.HandleFunc("POST "+RouteSubscription+"/{id}"+TestSuffix, auth.RequirePerson, s.handleTest)
	rt.HandleFunc("DELETE "+RouteSubscription+"/{id}", auth.RequirePerson, s.handleDelete)
	rt.HandleFunc("POST "+RouteAck, auth.Unauthenticated, s.handleAck)
}

// KeyResponse is GET /v1/web-push/key.
type KeyResponse struct {
	// PublicKey is the server key (uncompressed P-256 point, base64url
	// without padding): the applicationServerKey to subscribe with.
	PublicKey string `json:"public_key"`
	KeyID     string `json:"key_id"`
}

// SubscriptionRequest is the body of PUT /v1/web-push/subscription.
type SubscriptionRequest struct {
	Endpoint string `json:"endpoint"`
	// P256dh and Auth are the subscription's keys as the browser gives them,
	// base64url (padding allowed).
	P256dh string `json:"p256dh"`
	Auth   string `json:"auth"`
	// KeyID is the server key id the browser subscribed with.
	KeyID string `json:"key_id"`
	// Replaces is this device's previous subscription id, if it had one; it
	// is removed.
	Replaces string `json:"replaces,omitempty"`
}

// DevicesResponse is POST /v1/web-push/devices.
type DevicesResponse struct {
	Devices []Device `json:"devices"`
}

// AckRequest is the body of POST /v1/web-push/ack.
type AckRequest struct {
	SID string `json:"sid"`
	N   int64  `json:"n"`
	Ack string `json:"ack"`
}

func (s *Service) handleKey(w http.ResponseWriter, _ *http.Request) {
	httpapi.WriteJSON(w, http.StatusOK, KeyResponse{PublicKey: s.key.public, KeyID: s.key.id})
}

// refusal is an answer other than success, carried out of a transaction.
type refusal struct {
	status     int
	msg, hint  string
	retryAfter int
}

func (r *refusal) Error() string { return r.msg }

func (s *Service) write(w http.ResponseWriter, r *http.Request, op string, fn func(ctx context.Context, tx *sql.Tx) error) bool {
	err := s.db.Writes().Do(r.Context(), fn)
	if err == nil {
		return true
	}
	var ref *refusal
	if errors.As(err, &ref) {
		if ref.retryAfter > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(ref.retryAfter))
		}
		httpapi.WriteError(w, ref.status, ref.msg, ref.hint)
		return false
	}
	httpapi.WriteDatabaseError(w, s.log, "web push: "+op, err)
	return false
}

// decodeKey reads a base64url value, with or without padding.
func decodeKey(v string) ([]byte, bool) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(v, "="))
	return b, err == nil
}

// handlePut is PUT /v1/web-push/subscription: store this browser's
// subscription. 201 when it is new (and a test push is queued for it while
// the server-wide bound allows), 200
// when the server already holds exactly it; the answer is the Device.
// Refusals: 400 for a body or URL rule (never echoing the endpoint), 409
// for another server key or when MaxDevices are held, 413 for a long body.
func (s *Service) handlePut(w http.ResponseWriter, r *http.Request) {
	var in SubscriptionRequest
	if !httpapi.ReadJSON(w, r, httpapi.JSONBody{Max: maxSubscriptionBody, ValidUTF8: true, Hint: "send one JSON object: endpoint, p256dh, auth, key_id"}, &in) {
		return
	}
	if err := CheckEndpoint(in.Endpoint); err != nil {
		// The message names the rule broken (fixed text), never the value.
		why := strings.TrimPrefix(err.Error(), ErrEndpoint.Error()+": ")
		httpapi.WriteError(w, http.StatusBadRequest, "endpoint: "+why,
			"the endpoint must be an https URL on port 443 whose host is a DNS name, with no user info or fragment, at most "+strconv.Itoa(MaxEndpointBytes)+" bytes")
		return
	}
	p256dh, ok := decodeKey(in.P256dh)
	if ok {
		_, err := ecdh.P256().NewPublicKey(p256dh)
		ok = err == nil
	}
	if !ok {
		httpapi.WriteError(w, http.StatusBadRequest, "p256dh: want the browser's P-256 public key, an uncompressed point of 65 octets, base64url", "")
		return
	}
	authKey, ok := decodeKey(in.Auth)
	if !ok || len(authKey) != 16 {
		httpapi.WriteError(w, http.StatusBadRequest, "auth: want the browser's authentication secret, 16 octets, base64url", "")
		return
	}
	if in.Replaces != "" && !validID(in.Replaces) {
		httpapi.WriteError(w, http.StatusBadRequest, "replaces: want a subscription id, 32 lowercase hexadecimal characters", "")
		return
	}
	if in.KeyID != s.key.id {
		httpapi.WriteError(w, http.StatusConflict, "key_id: the subscription was made with another server key",
			"subscribe again with the key from GET "+RouteKey)
		return
	}
	now := s.now().UTC()
	var out row
	created := false
	if !s.write(w, r, "subscribe", func(ctx context.Context, tx *sql.Tx) error {
		created = false
		if in.Replaces != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM webpush_subscriptions WHERE id = ? AND endpoint <> ?`, in.Replaces, in.Endpoint); err != nil {
				return err
			}
		}
		old, err := scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM webpush_subscriptions WHERE endpoint = ?`, in.Endpoint))
		switch {
		case err == nil && bytes.Equal(old.p256dh, p256dh) && bytes.Equal(old.auth, authKey) && old.keyID == s.key.id:
			out = old // the same subscription again: nothing changes
			return nil
		case err == nil:
			// The same endpoint with other keys: a new subscription.
			if _, err := tx.ExecContext(ctx, `DELETE FROM webpush_subscriptions WHERE id = ?`, old.id); err != nil {
				return err
			}
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM webpush_subscriptions`).Scan(&n); err != nil {
			return err
		}
		if n >= MaxDevices {
			return &refusal{status: http.StatusConflict, msg: "this server holds " + strconv.Itoa(MaxDevices) + " devices", hint: "remove a device first"}
		}
		id, err := newID()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO webpush_subscriptions (id, endpoint, p256dh, auth, key_id, created_at, created_ns, last_test_ns)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, in.Endpoint, p256dh, authKey, s.key.id, stamp(now), now.UnixNano(), now.UnixNano()); err != nil {
			return err
		}
		out, err = scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM webpush_subscriptions WHERE id = ?`, id))
		created = err == nil
		return err
	}) {
		return
	}
	if !created {
		httpapi.WriteJSON(w, http.StatusOK, out.device())
		return
	}
	s.log.Info("web push: device added", "subscription", out.id, "host", endpointHost(out.endpoint))
	switch queued, wait := s.enqueueTest(out.id); {
	case queued:
	case wait > 0:
		s.log.Warn("web push: the test push limit is reached; the new device gets no test push", "subscription", out.id,
			"limit", strconv.Itoa(testBound)+" a minute")
	default:
		s.log.Warn("web push: the queue is full; the new device gets no test push", "subscription", out.id)
	}
	httpapi.WriteJSON(w, http.StatusCreated, out.device())
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// readEmpty reads a body that must be one JSON object (its fields are
// ignored), capped at maxSmallBody.
func readEmpty(w http.ResponseWriter, r *http.Request) bool {
	var v map[string]json.RawMessage
	if !httpapi.ReadJSON(w, r, httpapi.JSONBody{Max: maxSmallBody, Hint: "send {}"}, &v) {
		return false
	}
	if v == nil { // null
		httpapi.WriteError(w, http.StatusBadRequest, "malformed request body", "the body must be a JSON object: send {}")
		return false
	}
	return true
}

// handleDevices is POST /v1/web-push/devices: every device, oldest first.
// It is a POST because the person tier refuses GET.
func (s *Service) handleDevices(w http.ResponseWriter, r *http.Request) {
	if !readEmpty(w, r) {
		return
	}
	rows, err := loadRows(r.Context(), s.db, "1")
	if err != nil {
		httpapi.WriteDatabaseError(w, s.log, "web push: devices", err)
		return
	}
	out := DevicesResponse{Devices: make([]Device, 0, len(rows))}
	for _, row := range rows {
		out.Devices = append(out.Devices, row.device())
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

func notFound(w http.ResponseWriter) { httpapi.WriteError(w, http.StatusNotFound, "not found", "") }

// handleTest is POST /v1/web-push/subscription/{id}/test: queue a test push
// to one device. 202 with the Device; 404 for an id the server does not
// hold; 429 within testEvery of the device's last test, or when the server
// queued testBound test pushes in the last testWindow; 503 when the queue is
// full.
func (s *Service) handleTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		notFound(w)
		return
	}
	if !readEmpty(w, r) {
		return
	}
	now := s.now()
	var out row
	if !s.write(w, r, "test", func(ctx context.Context, tx *sql.Tx) error {
		var err error
		out, err = scanRow(tx.QueryRowContext(ctx, `SELECT `+rowCols+` FROM webpush_subscriptions WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return &refusal{status: http.StatusNotFound, msg: "not found"}
		}
		if err != nil {
			return err
		}
		if left := time.Unix(0, out.lastTestNs).Add(testEvery).Sub(now); left > 0 {
			return &refusal{status: http.StatusTooManyRequests, msg: "one test push per device every " + strconv.Itoa(int(testEvery/time.Second)) + " seconds",
				hint: "retry after the Retry-After seconds", retryAfter: max(1, int(math.Ceil(left.Seconds())))}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE webpush_subscriptions SET last_test_ns = ? WHERE id = ?`, now.UnixNano(), id); err != nil {
			return err
		}
		// Queued inside the transaction: a full queue rolls the mark back.
		switch queued, wait := s.enqueueTest(id); {
		case queued:
		case wait > 0:
			return &refusal{status: http.StatusTooManyRequests, msg: "this server sends at most " + strconv.Itoa(testBound) + " test pushes a minute",
				hint: "retry after the Retry-After seconds", retryAfter: int(math.Ceil(wait.Seconds()))}
		default:
			return &refusal{status: http.StatusServiceUnavailable, msg: "the push queue is full", hint: "retry in a few seconds", retryAfter: 5}
		}
		return nil
	}) {
		return
	}
	httpapi.WriteJSON(w, http.StatusAccepted, out.device())
}

// handleDelete is DELETE /v1/web-push/subscription/{id}: remove one device.
// 204; 404 for an id the server does not hold.
func (s *Service) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		notFound(w)
		return
	}
	var n int64
	if !s.write(w, r, "remove", func(ctx context.Context, tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM webpush_subscriptions WHERE id = ?`, id)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	}) {
		return
	}
	if n == 0 {
		notFound(w)
		return
	}
	s.log.Info("web push: device removed", "subscription", id)
	w.WriteHeader(http.StatusNoContent)
}

// handleAck is POST /v1/web-push/ack, the delivery receipt a device's
// service worker sends once it has shown a message. It needs no credential
// (the phone's session has often ended): the receipt itself is the proof.
// It answers 204 whatever it decides, so it tells a guesser nothing; only a
// body over MaxAckBody is 413. It accepts a receipt only when its MAC is
// right (compared in constant time), its n is the latest message given out
// to that device and later than the last one confirmed, and then sets ack_n
// and last_delivered_at and nothing else. A wrong, replayed or stale receipt
// changes nothing.
func (s *Service) handleAck(w http.ResponseWriter, r *http.Request) {
	httpapi.Quiet(r)
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxAckBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			httpapi.WriteTooLarge(w, MaxAckBody)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var in AckRequest
	if json.Unmarshal(b, &in) == nil && validID(in.SID) && in.N >= 1 && in.N <= maxMessageN && receiptValid(s.ackKey, in.SID, in.N, in.Ack) {
		now := stamp(s.now())
		err := s.db.Writes().Do(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE webpush_subscriptions SET ack_n = ?, last_delivered_at = ?
				WHERE id = ? AND sent_n = ? AND ack_n < ?`, in.N, now, in.SID, in.N, in.N)
			return err
		})
		if err != nil {
			s.log.Warn("web push: could not record a receipt", "subscription", in.SID, "err", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
