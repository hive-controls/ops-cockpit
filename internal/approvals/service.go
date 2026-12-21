package approvals

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

type service struct {
	db     *store.DB
	log    *slog.Logger
	pub    feature.Publisher
	tokens feature.MachineTokens // nil: every machine id counts as holding a token
	notify feature.Notifier      // nil: no one is told that a request waits
	now    func() time.Time
}

func newService(d feature.Deps, now func() time.Time) *service {
	if d.DB == nil {
		panic("approvals: Register without a database")
	}
	s := &service{db: d.DB, log: d.Logger, pub: d.Publisher, tokens: d.MachineTokens, notify: d.Notifier, now: func() time.Time { return now().UTC() }}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.pub == nil {
		s.pub = feature.NopPublisher{}
	}
	return s
}

// refusal is an answer other than success, carried out of a transaction so
// the transaction rolls back and the handler writes it.
type refusal struct {
	status     int
	msg, hint  string
	retryAfter int // seconds; set only for 429
}

func (r *refusal) Error() string { return r.msg }

func refuse(status int, msg, hint string) *refusal {
	return &refusal{status: status, msg: msg, hint: hint}
}

func writeRefusal(w http.ResponseWriter, r *refusal) {
	if r.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(r.retryAfter))
	}
	httpapi.WriteError(w, r.status, r.msg, r.hint)
}

// readObject reads the body into v: it must be one JSON object of v's shape
// (null, an array or a value of another type is 400). Unknown keys are
// ignored, as everywhere in the contract.
func readObject(w http.ResponseWriter, r *http.Request, v any) bool {
	var raw json.RawMessage
	// ValidUTF8: every field is stored as sent, so bad bytes are refused, not
	// replaced (the contract: a field that breaks its rule is 400 and nothing
	// is stored). The route's body cap is the reader's (capped).
	if !httpapi.ReadJSON(w, r, httpapi.JSONBody{ValidUTF8: true, Hint: "send one JSON object of the shape of this route"}, &raw) {
		return false
	}
	if loneSurrogate(raw) {
		httpapi.WriteError(w, http.StatusBadRequest, "malformed request body", "a \\u escape names half of a surrogate pair: send valid UTF-8")
		return false
	}
	if t := bytes.TrimLeft(raw, " \t\r\n"); len(t) == 0 || t[0] != '{' {
		httpapi.WriteError(w, http.StatusBadRequest, "malformed request body", "the body must be a JSON object")
		return false
	}
	if err := json.Unmarshal(raw, v); err != nil {
		httpapi.WriteError(w, http.StatusBadRequest, "malformed request body", "a field has the wrong JSON type")
		return false
	}
	return true
}

// loneSurrogate reports a \u escape in valid JSON that names one half of a
// UTF-16 surrogate pair without the other: the decoder would store U+FFFD in
// its place, which is not what was sent. In valid JSON every backslash is
// inside a string and starts an escape, so the escapes are read in order.
func loneSurrogate(raw []byte) bool {
	hex4 := func(i int) (rune, bool) {
		if i+6 > len(raw) || raw[i] != '\\' || raw[i+1] != 'u' {
			return 0, false
		}
		n, err := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
		return rune(n), err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		c, ok := hex4(i)
		if !ok {
			i++ // a two-character escape such as \" or \\
			continue
		}
		switch {
		case c >= 0xDC00 && c <= 0xDFFF:
			return true // a low half with no high half before it
		case c >= 0xD800 && c <= 0xDBFF:
			lo, ok := hex4(i + 6)
			if !ok || lo < 0xDC00 || lo > 0xDFFF {
				return true
			}
			i += 11
		default:
			i += 5
		}
	}
	return false
}

// write runs fn in one transaction through the database's write gate. A
// refusal fn returns rolls it back and is answered as itself; a failing
// database is answered by httpapi.WriteDatabaseError.
func (s *service) write(w http.ResponseWriter, r *http.Request, op string, fn func(ctx context.Context, tx *sql.Tx) error) bool {
	err := s.db.Writes().Do(r.Context(), fn)
	if err == nil {
		return true
	}
	var ref *refusal
	if errors.As(err, &ref) {
		writeRefusal(w, ref)
		return false
	}
	httpapi.WriteDatabaseError(w, s.log, "approvals: "+op, err)
	return false
}

// bindMachine is the binding of the status and enrolment routes and of an
// upload made with a machine token: only a per-machine token, for its own
// machine id (compared byte for byte). The shared machine token is bound to
// no machine, so no machine id is its own. It returns nil when bound.
func bindMachine(p auth.Principal, machineID string) *refusal {
	if p.Kind != auth.KindMachine {
		return refuse(http.StatusForbidden, "forbidden", "only a machine's own token may do this")
	}
	if p.MachineID == "" {
		return refuse(http.StatusForbidden, "forbidden", "the shared machine token is bound to no machine; use the machine's own token")
	}
	if machineID != p.MachineID {
		return refuse(http.StatusForbidden, "forbidden", "the machine_id is not this token's machine")
	}
	return nil
}

// notAdmin is the tier step of the status and enrolment routes: the router's
// machine tier admits the admin token, and these routes do not (ADR-0008 A11).
func notAdmin(p auth.Principal) *refusal {
	if p.Kind == auth.KindAdmin {
		return refuse(http.StatusForbidden, "forbidden", "the admin token may not do this; only the machine's own token")
	}
	return nil
}

// stamp formats a server time: RFC 3339 in UTC, fractional seconds kept.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// lifeEnd is the end of a pending (or open) life by the server's clock: the
// earlier of expiresAt and received plus maxSeconds.
func lifeEnd(expiresAt string, received time.Time, maxSeconds int) time.Time {
	end := received.Add(time.Duration(maxSeconds) * time.Second)
	if e, err := time.Parse(time.RFC3339, expiresAt); err == nil && e.Before(end) {
		return e
	}
	return end
}

// tooFarAhead reports an expires_at more than maxSeconds after now (400 on
// arrival). expiresAt has passed the contract's Validate, so it parses.
func tooFarAhead(expiresAt string, now time.Time, maxSeconds int) bool {
	e, err := time.Parse(time.RFC3339, expiresAt)
	return err != nil || e.Sub(now) > time.Duration(maxSeconds)*time.Second
}

// retryAfter is the whole seconds, at least 1, until oldestNs is an hour old.
func retryAfter(oldestNs int64, now time.Time) int {
	left := time.Unix(0, oldestNs).Add(time.Hour).Sub(now)
	return max(1, int(math.Ceil(left.Seconds())))
}

func machineIDRefusal() *refusal {
	return refuse(http.StatusBadRequest, "machine_id: want "+auth.MachineIDRule, "")
}

func shapeRefusal(err error) *refusal {
	// The contract's Validate names the field and the rule, never the value.
	return refuse(http.StatusBadRequest, err.Error(), "")
}

func notFound() *refusal { return refuse(http.StatusNotFound, "not found", "") }

// publish sends the one wake event of this lane.
func (s *service) publish(requestID string) {
	s.pub.Publish(cockpitapi.StreamEventApprovals, requestID)
}

// notifyMinLife is how much of a request's pending life must be left for the
// notifier to be told: a request about to expire is not worth a push.
const notifyMinLife = 5 * time.Second

// notifyWaiting tells the notifier (web push) that a newly stored request
// waits: only a machine's upload, pending, with more than notifyMinLife of
// its life left. until is the end of that life.
func (s *service) notifyWaiting(a cockpitapi.Approval, until, now time.Time) {
	if s.notify == nil || a.Uploader != cockpitapi.ApprovalUploaderMachine || a.State != cockpitapi.ApprovalStatePending ||
		until.Sub(now) <= notifyMinLife {
		return
	}
	s.notify.ApprovalWaiting(a.RequestID, a.MachineID, until)
}
