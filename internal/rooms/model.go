package rooms

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// tsLayout is the one stored time form: RFC 3339, UTC, whole seconds.
const tsLayout = "2006-01-02T15:04:05Z"

func stamp(t time.Time) string { return t.UTC().Format(tsLayout) }

// parseStamp reads a stored time; the zero time for "" or anything else.
func parseStamp(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// Bounds that the contract does not size (cockpitapi/limits.go holds the ones it
// does, and this package imports them: it keeps no copy).
const (
	maxClientIDBytes = 128 // a post's or send's idempotency id (the kit's SafeID rule)
	maxSessionBytes  = 256 // session id, thread id
	maxRepoBytes     = 128
	maxRuntimeBytes  = 64
	maxLaneBytes     = 40
	maxBusyMinutes   = 24 * 60
	maxOpenRooms     = 200 // rooms that are not closed
	maxSeats         = 500
	maxActivePins    = 50
	maxPendingAsks   = 3 // pending requests per seat
	requestLifetime  = 24 * time.Hour
	silentSeat       = 24 * time.Hour // a handle's holder is silent after this long without contact
	daemonSilent     = 45 * time.Second
	turnExpiry       = 20 * time.Minute
	maxReason        = 160 // bytes of a turn's reason
)

// reservedIDs are the first path segments of the rooms routes: a room id that
// would be one is refused at create (cockpitapi.RouteRooms).
var reservedIDs = map[string]bool{
	"listed": true, "requests": true, "seats": true, "relay": true, "owner": true, "read": true, "post": true,
	"brief": true, "join": true, "leave": true, "pass": true, "busy": true, "pin": true, "request": true,
	"react": true, "wait": true,
}

// handleRE is the form of a seat handle, an alias and a room id.
var handleRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

// idRE is the kit's identifier rule (formats.SafeID), the form of a client id.
var idRE = regexp.MustCompile(`^[A-Za-z0-9._:@+~-]+$`)

func validHandle(s string) bool { return handleRE.MatchString(s) && !strings.HasSuffix(s, "-") }

func validClientID(s string) bool {
	return len(s) >= 1 && len(s) <= maxClientIDBytes && idRE.MatchString(s) && s != "." && s != ".."
}

// refusal is an answer the handler gives for a request the server understood
// and declined: its status and the error body. msg and hint are shown to
// callers, so they never carry a credential, a request body or an internal
// error string. Returned from inside a write, it rolls the write back.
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

func notFound(what, hint string) *refusal {
	return refuse(http.StatusNotFound, "no such "+what, hint)
}

func conflict(msg, hint string) *refusal { return refuse(http.StatusConflict, msg, hint) }

func forbidden(msg, hint string) *refusal { return refuse(http.StatusForbidden, msg, hint) }

// tooLarge is the 413 of a field over its contract limit; nothing was stored.
func tooLarge(field string, limit int, unit string) *refusal {
	return refuse(http.StatusRequestEntityTooLarge, fmt.Sprintf("%s is over %d %s", field, limit, unit),
		"send less; the server never truncates")
}

// A text field is checked by one function, checkField, in one of three kinds. Every
// kind refuses invalid UTF-8 and a control character other than a newline and a tab
// (ESC, NUL, CR, the C1 controls: what shapes a terminal or a log line). A line also
// refuses a newline and a tab. Bidirectional controls, which reorder the text around
// them, are refused in everything except the text of a message, a brief and a pin,
// which stays as it was sent (what shows it cleans it).
type textKind int

const (
	textBody textKind = iota // a message, a brief, a pin: many lines, bidi controls as sent
	textNote                 // a purpose, a reason, a note: many lines, no bidi controls
	textLine                 // a name, a doing, a seat's own words: one line, no bidi controls
)

// isBidi reports whether r reorders the text around it (the explicit embeddings,
// overrides and isolates, and the implicit direction marks).
func isBidi(r rune) bool {
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 || r == 0x200E || r == 0x200F || r == 0x061C
}

// textOK reports whether s is acceptable text of kind k.
func textOK(s string, k textKind) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t':
			if k == textLine {
				return false
			}
		case unicode.IsControl(r):
			return false
		case k != textBody && isBidi(r):
			return false
		}
	}
	return true
}

// checkField validates a text field: 413 over limit bytes, 400 when it is not text of
// its kind or is empty while required. The size is checked first so that an oversize
// field is 413 whatever else is wrong with it.
func checkField(field, s string, limit int, required bool, k textKind) *refusal {
	if len(s) > limit {
		return tooLarge(field, limit, "bytes")
	}
	if !textOK(s, k) {
		what := "must be text without control characters"
		switch k {
		case textLine:
			what = "must be plain text on one line, without control or direction characters"
		case textNote:
			what = "must be text without control or direction characters"
		}
		return bad("%s %s", field, what)
	}
	if required && strings.TrimSpace(s) == "" {
		return bad("%s is required", field)
	}
	return nil
}

func checkBody(field, s string, limit int, required bool) *refusal {
	return checkField(field, s, limit, required, textBody)
}

func checkNote(field, s string, limit int, required bool) *refusal {
	return checkField(field, s, limit, required, textNote)
}

func checkLine(field, s string, limit int, required bool) *refusal {
	return checkField(field, s, limit, required, textLine)
}

// slug makes the [a-z0-9-] form of s: other runs become one "-", the ends are
// trimmed. It may be empty.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = true
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// bindCaller is the machine a seat route acts for, from the principal and the
// machine id the body names (empty when it names none).
//
//   - A machine-bound token acts only for its machine: a body that names
//     another is 403.
//   - A machine token bound to no machine (the shared one) must name it: 400.
//   - The admin tier may act for any machine, and need not name one: the seat
//     decides.
//   - Every other caller (the read tier, a human session) may not use a seat
//     route at all; the router has refused it before this point.
func bindCaller(p auth.Principal, claimed string) (machine string, ref *refusal) {
	if p.Kind == auth.KindAdmin {
		if claimed != "" && !auth.ValidMachineID(claimed) {
			_, err := auth.BindMachine(p, claimed)
			return "", refuse(auth.BindingStatus(err), err.Error(), "")
		}
		return claimed, nil
	}
	m, err := auth.BindMachine(p, claimed)
	if err != nil {
		hint := ""
		if auth.BindingStatus(err) == http.StatusForbidden {
			hint = "a machine token acts only as the machine it was issued for"
		}
		return "", refuse(auth.BindingStatus(err), err.Error(), hint)
	}
	return m, nil
}
