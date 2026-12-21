// Package approvals is the approvals lane: the phone approval queue of
// contract 1.9 (cockpitapi/approvals.go, cockpitapi/routes.go RouteApprovals
// and RouteApprovalEnrolments; the design is ADR-0008 in ops-kit). It owns the
// approvals_* tables and, only when the operator turns it on (--approvals,
// internal/config "Phone approval"), these routes:
//
//	POST /v1/approvals                          machine (or admin)  upload a request
//	GET  /v1/approvals                          read                list, newest first
//	GET  /v1/approvals/{id}                     read                one request
//	POST /v1/approvals/{id}/approve             person              store a passkey assertion
//	POST /v1/approvals/{id}/deny                person              refuse it
//	POST /v1/approvals/{id}/status              machine             the machine reports a move
//	POST /v1/approval-enrolments                machine             a passkey enrolment intent
//	GET  /v1/approval-enrolments/{id}           read                one enrolment
//	POST /v1/approval-enrolments/{id}/complete  person              the new passkey and its proof
//
// Off (the default), Feature registers no route and advertises nothing: every
// path above answers 404 like any unknown route under /v1/, and /v1/meta does
// not list "approvals". The tables are created either way, so turning it on
// later needs no migration.
//
// # What the server does and does not do
//
// The server carries requests and answers; it decides nothing. It never
// checks a passkey signature, never approves by itself, and nothing it stores
// can approve: the machine checks every answer against a challenge it
// computed and a key pinned at its own terminal. It stores each request and
// each enrolment exactly as sent (every field of the contract type; unknown
// keys are dropped) and keeps them: this server deletes no approvals row
// (the contract allows deletion after 7 days; there is no retention here).
// It compares an upload's rp_id and credential_ids (contract 1.10) with
// nothing; it stores them as sent, the ids in the order sent. A request stored
// before 1.10 (migration 0002) reads with rp_id "" and credential_ids [].
//
// # Tiers
//
// The router checks the tier (package auth). The person routes use
// auth.RequirePerson: a signed-in session whose request carries the server's
// public origin, never a bearer token of any tier. The machine routes use
// auth.RequireMachine, and bind the credential in the handler (bindUpload,
// bindMachine): a per-machine token acts only for its own machine id; the
// shared machine token, which is bound to no machine, acts for none; the
// admin token may upload only for a machine id that holds no machine token
// (feature.MachineTokens; when that cannot be told, the id counts as holding
// one) and is refused on status and enrolment create. The uploader is set
// from the credential (machine or admin), never from the body.
//
// # Order of checks
//
// Each handler checks in the order its route constant gives, and the first
// check that fails is the answer. The state checks and the write happen in
// one transaction through the write gate, so two decisions that arrive
// together cannot both succeed (the first wins, the second is 409).
//
// # Time
//
// A pending request reads expired once the server's clock is at or after the
// earlier of its expires_at and its received_at plus
// cockpitapi.ApprovalMaxTTLSeconds; its decided_at is then that time. An open
// enrolment reads expired the same way with EnrolmentMaxTTLSeconds. No timer
// moves a row: every read and every state check applies the rule.
//
// # Bodies
//
// Each route that takes a body caps it (limits.go): the longest valid body,
// derived from the contract's field limits, plus an allowance; a longer body
// is 413 at the route's body step, before any of it is parsed. A body must be
// one JSON object of valid UTF-8, and no \u escape may name half of a
// surrogate pair: either is 400 and stores nothing, because the decoder would
// otherwise store U+FFFD in place of what was sent.
//
// # Wake events
//
// cockpitapi.StreamEventApprovals with the request id only, after a stored
// new upload, an approve, a deny and a status that moved the request. None
// for a retry, a same-state status, a refusal, an expiry by time or an
// enrolment.
//
// The notifier (feature.Notifier, the web push lane when it is on) is told
// once, after a stored new upload of a machine (uploader "machine") that
// reads pending with more than 5 seconds of its pending life left, with the
// request id, the machine id and that life's end. Never for an admin upload
// (no machine acts on it), a retry, an answer, a status or an expiry.
//
// # Logging
//
// The lane logs ids, states, uploaders and counts. It never logs a command
// text, a repository or folder name, a label, a reason or an assertion, and
// no refusal echoes a body value.
package approvals

import (
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Feature describes the approvals lane. enabled is the operator's
// --approvals setting: false gives a feature with the lane's tables and
// nothing else.
func Feature(enabled bool) feature.Feature { return newFeature(enabled, time.Now) }

func newFeature(enabled bool, now func() time.Time) feature.Feature {
	f := feature.Feature{
		Name:         "approvals",
		Capabilities: func() []string { return nil },
		Migrations:   migrationsFS(),
	}
	if enabled {
		f.Capabilities = func() []string { return []string{cockpitapi.CapabilityApprovals} }
		f.Register = func(rt *httpapi.Router, d feature.Deps) { register(rt, d, now) }
	}
	return f
}

func register(rt *httpapi.Router, d feature.Deps, now func() time.Time) {
	s := newService(d, now)
	const a, e = cockpitapi.RouteApprovals, cockpitapi.RouteApprovalEnrolments
	rt.HandleFunc("POST "+a, auth.RequireMachine, capped(maxUploadBody, s.handleUpload)) // body cap: maxUploadBody = 156046 bytes
	rt.HandleFunc("GET "+a, auth.RequireRead, s.handleList)
	rt.HandleFunc("GET "+a+"/{id}", auth.RequireRead, s.handleGet)
	rt.HandleFunc("POST "+a+"/{id}"+cockpitapi.ApprovalsApproveSuffix, auth.RequirePerson, capped(maxApproveBody, s.handleApprove)) // body cap: maxApproveBody = 45574 bytes
	rt.HandleFunc("POST "+a+"/{id}"+cockpitapi.ApprovalsDenySuffix, auth.RequirePerson, capped(maxDenyBody, s.handleDeny))          // body cap: maxDenyBody = 7168 bytes
	rt.HandleFunc("POST "+a+"/{id}"+cockpitapi.ApprovalsStatusSuffix, auth.RequireMachine, capped(maxStatusBody, s.handleStatus))   // body cap: maxStatusBody = 4096 bytes
	rt.HandleFunc("POST "+e, auth.RequireMachine, capped(maxEnrolBody, s.handleEnrol))                                              // body cap: maxEnrolBody = 5854 bytes
	rt.HandleFunc("GET "+e+"/{id}", auth.RequireRead, s.handleGetEnrolment)
	rt.HandleFunc("POST "+e+"/{id}"+cockpitapi.EnrolmentsCompleteSuffix, auth.RequirePerson, capped(maxCompleteBody, s.handleComplete)) // body cap: maxCompleteBody = 79876 bytes
}
