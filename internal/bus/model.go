package bus

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// refusal is an answer the handler gives for a request the server
// understood and declined: its status and the error body. msg and hint are
// shown to callers, so they never carry a credential, a request body or an
// internal error string.
type refusal struct {
	status int
	msg    string
	hint   string
}

func (r *refusal) Error() string { return r.msg }

func refuse(status int, msg, hint string) *refusal { return &refusal{status, msg, hint} }

func bad(format string, a ...any) *refusal {
	return refuse(http.StatusBadRequest, fmt.Sprintf(format, a...), "")
}

// message is one stored row. Times are tsLayout strings; the empty string
// is NULL for the nullable columns. Seq is the arrival order the list and
// its cursor use; it is never on the wire.
type message struct {
	Seq         int64
	ID          string
	FromProject string
	ToProject   string
	FromSession string
	MachineID   string
	Kind        string
	Subject     string
	Body        string
	CreatedAt   string
	ReadAt      string
	Status      string
	ToAgent     string
	FromAgent   string
	ClaimedBy   string
	ClaimedAt   string
	LeaseUntil  string
	CompletedAt string
	Attempts    int
	LastError   string
	// ClaimedMachine is the bound machine that holds the claim or finished
	// the message, "" for none (never on the wire).
	ClaimedMachine string
}

func (m message) envelope() cockpitapi.BusEnvelope {
	return cockpitapi.BusEnvelope{
		ID: m.ID, FromProject: m.FromProject, ToProject: m.ToProject, FromSession: m.FromSession,
		MachineID: m.MachineID, Kind: m.Kind, Subject: m.Subject, Body: m.Body,
		CreatedAt: m.CreatedAt, ReadAt: m.ReadAt, Status: m.Status, ToAgent: m.ToAgent,
		FromAgent: m.FromAgent, ClaimedBy: m.ClaimedBy, ClaimedAt: m.ClaimedAt,
		LeaseUntil: m.LeaseUntil, CompletedAt: m.CompletedAt, Attempts: m.Attempts,
		LastError: m.LastError,
	}
}

// identRE is the kit's identifier character set (formats.SafeID, the same
// set as auth.ValidMachineID): what the kit checks before it sends an id, a
// project or an agent handle. Its length is the caller's: max is the
// contract's limit of that kind of name (maxIDBytes for an id,
// cockpitapi.BusMaxProjectBytes, cockpitapi.BusMaxAgentBytes).
var identRE = regexp.MustCompile(`^[A-Za-z0-9._:@+~-]+$`)

func validIdent(s string, max int) bool {
	return len(s) >= 1 && len(s) <= max && identRE.MatchString(s) && s != "." && s != ".."
}

// plainText reports whether s is valid UTF-8 without control characters.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// freeText reports whether s is valid UTF-8 without NUL (newlines and tabs
// are fine in a subject or body).
func freeText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// parseTime reads an RFC 3339 time and returns it as UTC whole seconds.
func parseTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, false
	}
	t = t.UTC().Truncate(time.Second)
	if t.Year() < 2000 || t.Year() > 9999 {
		return time.Time{}, false
	}
	return t, true
}

func stamp(t time.Time) string { return t.UTC().Format(tsLayout) }

// sendItem is a validated message of a send plus whether the sender named
// its created_at (a repeat that names none matches any stored one).
type sendItem struct {
	msg        message
	hasCreated bool
}

// checkEnvelope validates the i-th message of a send and returns the row to
// store. machineID is what auth.BindMachine returned (never the body value).
// The server owns the life-cycle fields (status, read_at, claimed_*,
// lease_until, completed_at, attempts, last_error): whatever a sender puts
// there is ignored, so a message cannot arrive already claimed or done.
func checkEnvelope(i int, e cockpitapi.BusEnvelope, machineID string, now time.Time) (sendItem, *refusal) {
	it, ref := checkMessage(e, machineID, now)
	if ref != nil {
		return sendItem{}, withIndex(ref, i)
	}
	return it, nil
}

// checkMessage is checkEnvelope for any writer of messages (a send and
// Import): its refusal names the rule, never the message's content, and no
// index.
func checkMessage(e cockpitapi.BusEnvelope, machineID string, now time.Time) (sendItem, *refusal) {
	if !validIdent(e.ID, maxIDBytes) {
		return sendItem{}, bad("id is required and must match the identifier rule (1 to %d of A-Z a-z 0-9 . _ : @ + ~ -)", maxIDBytes)
	}
	if !validIdent(e.ToProject, cockpitapi.BusMaxProjectBytes) {
		return sendItem{}, bad("to_project is required and must match the identifier rule")
	}
	for _, f := range []struct {
		name, value string
		max         int
	}{
		{"from_project", e.FromProject, cockpitapi.BusMaxProjectBytes},
		{"to_agent", e.ToAgent, cockpitapi.BusMaxAgentBytes},
		{"from_agent", e.FromAgent, cockpitapi.BusMaxAgentBytes},
	} {
		if f.value != "" && !validIdent(f.value, f.max) {
			return sendItem{}, bad("%s must match the identifier rule", f.name)
		}
	}
	if len(e.FromSession) > cockpitapi.BusMaxFromSessionBytes || !plainText(e.FromSession) {
		return sendItem{}, bad("from_session must be plain text of at most %d bytes", cockpitapi.BusMaxFromSessionBytes)
	}
	kind := e.Kind
	if kind == "" {
		kind = "note"
	}
	if len(kind) > cockpitapi.BusMaxKindBytes || !plainText(kind) {
		return sendItem{}, bad("kind must be plain text of at most %d bytes", cockpitapi.BusMaxKindBytes)
	}
	if strings.TrimSpace(e.Subject) == "" || len(e.Subject) > cockpitapi.BusMaxSubjectBytes || !freeText(e.Subject) {
		return sendItem{}, bad("subject is required, at most %d bytes", cockpitapi.BusMaxSubjectBytes)
	}
	if len(e.Body) > cockpitapi.BusMaxBodyBytes || !freeText(e.Body) {
		return sendItem{}, refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("body is over %d bytes or not text", cockpitapi.BusMaxBodyBytes),
			"send a shorter body; a message is a pointer, not a file transfer")
	}
	item := sendItem{msg: message{
		ID: e.ID, FromProject: e.FromProject, ToProject: e.ToProject, FromSession: e.FromSession,
		MachineID: machineID, Kind: kind, Subject: e.Subject, Body: e.Body,
		ToAgent: e.ToAgent, FromAgent: e.FromAgent, Status: statusUnread,
	}}
	if e.CreatedAt == "" {
		item.msg.CreatedAt = stamp(now)
		return item, nil
	}
	t, ok := parseTime(e.CreatedAt)
	if !ok {
		return sendItem{}, bad("created_at must be an RFC 3339 time")
	}

	item.msg.CreatedAt, item.hasCreated = stamp(t), true
	return item, nil
}

// sameContent reports whether a stored message and an incoming send carry
// the same message: every sender-supplied field equal. The life-cycle state
// is the server's and never part of the comparison.
func sameContent(stored message, in sendItem) bool {
	s, m := stored, in.msg
	return s.FromProject == m.FromProject && s.ToProject == m.ToProject && s.FromSession == m.FromSession &&
		s.MachineID == m.MachineID && s.Kind == m.Kind && s.Subject == m.Subject && s.Body == m.Body &&
		s.ToAgent == m.ToAgent && s.FromAgent == m.FromAgent &&
		(!in.hasCreated || s.CreatedAt == m.CreatedAt)
}

// bindMachine applies auth.BindMachine for the request's principal and turns
// its error into a refusal.
func bindMachine(p auth.Principal, bodyMachineID string) (string, *refusal) {
	id, err := auth.BindMachine(p, bodyMachineID)
	if err != nil {
		hint := ""
		if status := auth.BindingStatus(err); status == http.StatusForbidden {
			hint = "a machine token acts only as the machine it was issued for"
		}
		return "", refuse(auth.BindingStatus(err), err.Error(), hint)
	}
	return id, nil
}

// callerMachine is the machine the request's credential is bound to: a
// per-machine token's machine, "" for the shared machine token, the admin
// tier and every other kind.
func callerMachine(p auth.Principal) string {
	if p.Kind == auth.KindMachine {
		return p.MachineID
	}
	return ""
}

// checkAgent validates the claimant of claim, complete and release.
func checkAgent(agent string) (string, *refusal) {
	agent = strings.TrimSpace(agent)
	if agent == "" || len(agent) > cockpitapi.BusMaxAgentBytes || !plainText(agent) {
		return "", bad("agent is required: plain text of at most %d bytes", cockpitapi.BusMaxAgentBytes)
	}
	return agent, nil
}

// checkID validates the message id of claim, complete and release.
func checkID(id string) *refusal {
	if !validIdent(id, maxIDBytes) {
		return bad("id is required and must match the identifier rule")
	}
	return nil
}
