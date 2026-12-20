// Package auth is the single authentication seam of the server (ADR-0007
// Decision 7.4). Every credential, whatever its form, is turned into a
// Principal by a Verifier; route registration states the Tier each route
// requires, and the router asks the Principal whether it satisfies it.
//
// # Route kinds
//
// Every route is one of three kinds, chosen by its Tier:
//
//   - Unauthenticated: the route never verifies. Any credential, including an
//     Authorization header, is ignored (liveness, the web app).
//   - Optional: the route verifies when a credential is present. No
//     credential: the handler runs anonymously. A valid credential: the
//     handler sees the Principal. An invalid credential: 401, so a machine
//     client learns its token is bad (GET /v1/meta).
//   - RequireRead, RequireMachine, RequireAdmin, RequireOwner: a credential of at least that
//     tier is required. None or invalid: 401. Valid but too low: 403.
//   - RequirePerson: a signed-in person and nothing else (the approval
//     routes of contract 1.9 that decide). No bearer token of any tier
//     satisfies it, the admin token included: a valid bearer is 403, an
//     invalid one 401, no credential 401. A session cookie reaches it only
//     on a state-changing method, where the session profile has already
//     required the server's own Origin (403 without it), and the router
//     refuses to register it for GET or HEAD.
//
// # Verifier outcomes
//
// A Verifier (one credential profile) returns exactly one of:
//
//   - a Principal and nil: a credential of its kind is present and valid;
//   - ErrNoCredential: no credential of its kind is present;
//   - ErrUnrecognizedCredential: a credential of its form is present (for
//     example a bearer token) but this profile did not issue it; another
//     profile of the same form may;
//   - ErrInvalidCredential: a credential this profile owns is present but
//     invalid (malformed, wrong scheme, revoked);
//   - ErrForbidden (or an error matching it, such as *ForbiddenError): a
//     valid credential is present but may not be used for this request (a
//     session cookie on a state-changing request without the server's own
//     Origin); the request fails with 403;
//   - any other error: the profile could not decide (for example its store
//     failed); the request fails with 500, never as anonymous.
//
// Cookies are ambient: the browser sends them unasked. A session profile
// therefore treats an absent, expired or invalid session COOKIE as no
// credential (ErrNoCredential), so the sign-in page still gets the short
// meta form and learns the mode; it never returns ErrInvalidCredential for a
// cookie.
//
// # Chain rule
//
// Chain combines profiles. It asks each in order and returns the first
// Principal. ErrInvalidCredential from any profile ends the chain as invalid.
// A credential that one or more profiles found unrecognized and none
// accepted is invalid, but only after every profile has been asked, so two
// bearer profiles (the static tier tokens and per-machine tokens) coexist:
// each declines bearers it did not issue with ErrUnrecognizedCredential. If
// every profile reports ErrNoCredential, the request is anonymous.
package auth

import (
	"context"
	"errors"
	"net/http"
)

// Kind is the kind of an authenticated caller.
type Kind string

const (
	// KindRead is a caller holding the read-tier credential.
	KindRead Kind = "read"
	// KindMachine is a caller holding a machine-tier credential (the kit's
	// ingest_token_ref). A machine credential may be bound to one machine id.
	KindMachine Kind = "machine"
	// KindAdmin is a caller holding the admin-tier credential.
	KindAdmin Kind = "admin"
	// KindHuman is a signed-in operator session. It satisfies the read tier
	// only, and only on GET and HEAD (ADR-0007 Decision 7.1; see
	// SatisfiesRequest); a route that lets a human change state will declare
	// its own tier when it is added.
	KindHuman Kind = "human"
)

// Principal is the authenticated identity of one request.
type Principal struct {
	Kind Kind `json:"kind"`
	// MachineID is the machine a credential is bound to, or empty when the
	// credential is not bound to one machine.
	MachineID string `json:"machine_id,omitempty"`
	// SessionID is an opaque, stable identifier of one human session, empty
	// for every other kind. It is never the cookie value and never usable as a
	// credential: it only lets a consumer tell one signed-in session from
	// another (for example to bound the streams one session may hold). It is
	// excluded from JSON so no response or log line carries it by accident.
	SessionID string `json:"-"`
}

// Tier is the access a route requires. Its zero value is invalid, so a route
// cannot be registered without naming one: the router refuses it.
type Tier int

const (
	tierUnset Tier = iota
	// Unauthenticated marks a route that never verifies a credential. Grep
	// for auth.Unauthenticated to list every open route.
	Unauthenticated
	// Optional marks a route that verifies a credential when one is present
	// and otherwise runs anonymously; an invalid credential is refused.
	Optional
	// RequireRead admits the read, machine and admin tiers and human sessions.
	RequireRead
	// RequireMachine admits the machine and admin tiers.
	RequireMachine
	// RequireAdmin admits the admin tier only.
	RequireAdmin
	// RequireOwner admits the admin tier and a human session, on any method: the
	// owner of a Cockpit is a person using its browser client or the holder of the
	// admin token (the rooms owner actions). A cookie write still needs the
	// server's Origin, which the session verifier checks before the router asks.
	RequireOwner
	// RequirePerson admits a human session only, never a bearer token of any
	// tier (contract 1.9, the person tier of cockpitapi/approvals.go): every
	// bearer token on an agent's machine can be read by its agents, so none
	// may decide an approval. It is the one place that rule is checked; a
	// handler never checks it again. A session reaches it only on a
	// state-changing method (SatisfiesRequest), on which the session
	// profile has required an Origin equal to the server's public origin.
	RequirePerson
)

// Valid reports whether t is one of the declared tiers.
func (t Tier) Valid() bool { return t >= Unauthenticated && t <= RequirePerson }

// String names the tier for logs and error hints.
func (t Tier) String() string {
	switch t {
	case Unauthenticated:
		return "unauthenticated"
	case Optional:
		return "optional"
	case RequireRead:
		return "read"
	case RequireMachine:
		return "machine"
	case RequireAdmin:
		return "admin"
	case RequireOwner:
		return "owner"
	case RequirePerson:
		return "person"
	default:
		return "invalid"
	}
}

// rank orders the bearer tiers read < machine < admin. A human session ranks
// as read. Unknown kinds rank zero and satisfy nothing that needs a credential.
func (k Kind) rank() int {
	switch k {
	case KindRead, KindHuman:
		return 1
	case KindMachine:
		return 2
	case KindAdmin:
		return 3
	default:
		return 0
	}
}

// Satisfies reports whether the principal may call a route that requires t.
// A higher bearer tier satisfies a lower requirement.
func (p Principal) Satisfies(t Tier) bool {
	switch t {
	case Unauthenticated, Optional:
		return true
	case RequireRead:
		return p.Kind.rank() >= 1
	case RequireMachine:
		return p.Kind != KindHuman && p.Kind.rank() >= 2
	case RequireAdmin:
		return p.Kind != KindHuman && p.Kind.rank() >= 3
	case RequireOwner:
		return p.Kind == KindAdmin || p.Kind == KindHuman
	case RequirePerson:
		return p.Kind == KindHuman
	default:
		return false
	}
}

// SatisfiesRequest is Satisfies for one request method; the router uses it.
// It differs only for a human session, which satisfies RequireRead on GET and
// HEAD alone: a state-changing method on a read-tier route is refused (403);
// and for RequirePerson, which no safe method (GET, HEAD, OPTIONS) satisfies,
// because the session profile checks the Origin only on a method that
// changes state.
func (p Principal) SatisfiesRequest(t Tier, method string) bool {
	safe := method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
	if p.Kind == KindHuman && t == RequireRead && method != http.MethodGet && method != http.MethodHead {
		return false
	}
	if t == RequirePerson && safe {
		return false
	}
	return p.Satisfies(t)
}

// ErrNoCredential: no credential of the profile's kind is present.
var ErrNoCredential = errors.New("no credential presented")

// ErrUnrecognizedCredential: a credential of the profile's form is present
// but the profile did not issue it. A Chain turns it into
// ErrInvalidCredential only when no other profile accepts the credential.
var ErrUnrecognizedCredential = errors.New("credential not recognized by this profile")

// ErrInvalidCredential: a credential is present and invalid. It maps to 401.
var ErrInvalidCredential = errors.New("credential is not valid")

// ErrForbidden: a valid credential is present but may not be used for this
// request. It maps to 403. Return a *ForbiddenError to give the caller a hint.
var ErrForbidden = errors.New("credential may not be used for this request")

// ForbiddenError is ErrForbidden with a hint for the caller. The hint is
// shown in the error body: never put a credential in it.
type ForbiddenError struct{ Hint string }

func (e *ForbiddenError) Error() string { return ErrForbidden.Error() + ": " + e.Hint }

// Is makes errors.Is(err, ErrForbidden) true.
func (e *ForbiddenError) Is(target error) bool { return target == ErrForbidden }

// Verifier turns a request into a Principal; see the package comment for
// the outcomes it may return. It must not retain the request.
type Verifier interface {
	Verify(r *http.Request) (Principal, error)
}

type recheckKey struct{}

// WithRecheck marks ctx as the re-verification of a credential that was
// accepted when the request began, made by a long-lived handler (the wake
// stream, once per ping) to learn whether the credential is still valid. A
// Verifier that keeps a record of the requests made with a credential (a
// machine token's last-used time) must not record this one: a stream is not a
// request, and a daemon's stream must not cause a write every ping. A session's
// last-seen time is the exception: a recheck refreshes it like any verified
// request (the rule is in the config package comment, "Session lifetimes").
func WithRecheck(ctx context.Context) context.Context {
	return context.WithValue(ctx, recheckKey{}, true)
}

// IsRecheck reports whether ctx came from WithRecheck.
func IsRecheck(ctx context.Context) bool {
	v, _ := ctx.Value(recheckKey{}).(bool)
	return v
}

// Chain is a Verifier that combines profiles by the chain rule in the
// package comment. The router uses only a Chain's final answer, which is a
// Principal, ErrNoCredential, ErrInvalidCredential or another error.
type Chain []Verifier

// Verify implements Verifier.
func (c Chain) Verify(r *http.Request) (Principal, error) {
	unrecognized := false
	for _, v := range c {
		p, err := v.Verify(r)
		switch {
		case err == nil:
			return p, nil
		case errors.Is(err, ErrNoCredential):
		case errors.Is(err, ErrUnrecognizedCredential):
			unrecognized = true
		default: // ErrInvalidCredential, ErrForbidden or a failure
			return Principal{}, err
		}
	}
	if unrecognized {
		return Principal{}, ErrInvalidCredential
	}
	return Principal{}, ErrNoCredential
}
