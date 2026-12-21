// Package bus is the bus feature lane: the fleet message bus that agents on
// different machines use to send each other addressed messages (ADR-0007
// Decision 3, the /v1/bus/* rows). It owns the bus_* tables and these routes:
//
//	POST /v1/bus/messages  machine  send messages (a JSON array)
//	GET  /v1/bus/messages  read     list messages, newest arrival first, paged by cursor
//	POST /v1/bus/claim     machine  claim one message
//	POST /v1/bus/complete  machine  finish a claimed message (done or failed)
//	POST /v1/bus/release   machine  return a message to unread
//	POST /v1/bus/read      machine  mark messages read
//
// A human session reaches the GET route through the router's read-tier rule;
// it can change nothing. The wire shapes are cockpitapi (contract 1.4); the
// shipped kit client is the contract (ADR-0007 Decision 3.1), and each rule
// below names the client code that decided it.
//
// # Life cycle
//
// A message is unread, in_progress, done or failed. The server owns the
// state; whatever status, read_at, claim or completion field a sender puts in
// a message is ignored (the kit's request golden even sends "attempts").
// "agent" below is the claimant string of claim, complete and release (the
// kit's agent identity, not a machine); the fence compares it exactly after
// trimming. The table states the 21 rules; the exhaustive list is the table
// in TestStateMachine (transitions_test.go), which has one row per start
// state, operation and kind of caller, so it has more rows than this has
// rules: do not count one against the other.
//
//	from          operation (caller)                                      to           answer
//	------------  ------------------------------------------------------  -----------  ------------------------------------
//	(none)        send                                                    unread       200 stored
//	any           send, same id, same content                             unchanged    200 duplicate (nothing rewritten)
//	any           send, same id, other content                            unchanged    409; nothing in the request is stored
//	unread        claim by the addressee, or by any agent if unaddressed  in_progress  200 {claimed:1}; lease set
//	unread        claim by an agent other than to_agent                   unchanged    409 (it could never win)
//	in_progress   claim by anyone, the claimant included                  unchanged    202 {claimed:0,status,claimed_by}
//	done|failed   claim                                                   unchanged    202 {claimed:0,status,claimed_by}
//	in_progress   complete by the claimant                                done|failed  200
//	in_progress   complete by another agent                               unchanged    409 not the claimant
//	unread        complete by any agent; never claimed (attempts 0)       done|failed  200; the agent becomes claimed_by
//	unread        complete after a release (attempts > 0)                 unchanged    409 claim it first
//	done|failed   complete by the claimant, same outcome                  unchanged    200 no-op (a retry)
//	done|failed   complete by the claimant, other outcome                 unchanged    409 a finished message is final
//	done|failed   complete by another agent                               unchanged    409 not the claimant
//	in_progress   release by the claimant                                 unread       200; attempts+1, read_at cleared
//	in_progress   release by another agent, lease live                    unchanged    409 not the claimant
//	in_progress   release by any agent, lease passed                      unread       200; attempts+1 (a stale claim)
//	done|failed   release by any agent                                    unread       200; attempts+1 (a replay)
//	unread        release by any agent                                    unchanged    200 no-op (attempts not counted)
//	any           read                                                    unchanged    200; read_at set once, never moved
//	(unknown id)  claim, complete, release or read                        -            404
//
// Lease: claim sets lease_until (lease_seconds, default 900, at most a day).
// The lease is report-only, as in the kit's store: a passed lease never moves
// a message by itself; it only lets any agent release it.
//
// Completing a never-claimed message is the one case with no claimant to
// fence: the kit's outbox redelivery (client.go RedeliverLocalOutbox) sends a
// message that was finished locally and then completes it with the local
// claimant ("redeliver-local-only" when it had none), and the server never
// saw a claim. A fence that refused it would stop that message from ever
// syncing. It does not check to_agent for the same reason. It is allowed only
// while attempts is 0: a message that was claimed and released has been
// reopened, and the caller whose claim ended (a stale claimant) must claim it
// again, so it cannot complete it. complete never reopens a finished message
// and never changes its outcome.
//
// complete takes done or failed; note is kept as last_error for failed and
// dropped for done, as in the kit's store. read_at is also set by complete
// and cleared by release, as in the kit's store.
//
// # Claiming machine
//
// "The claimant" in the table is the agent string and, when the claim was
// made with a per-machine token, that token's machine too. claim records the
// caller's bound machine with the claim, and complete records the machine
// that finished the message (the claiming one when the caller is bound to
// none); release clears it. A per-machine token of another machine is then
// not the claimant, whatever agent it names: its complete of a message
// another machine holds or finished, and its release of a live claim of
// another machine or of a message another machine finished, are 409 as for
// any other agent. Nothing else changes:
//
//   - a claim made by the shared machine token or the admin tier, and a row
//     claimed before the server recorded machines, has no machine, and is
//     fenced by the agent string alone, as before;
//   - the shared machine token and the admin tier are bound to no machine and
//     are fenced by the agent string alone, as before;
//   - a passed lease may still be released by any caller, after which any
//     machine may claim the message;
//   - completing a never-claimed message is still allowed to any caller (the
//     outbox path above), and the caller's machine becomes the finishing one;
//   - claim itself is not bound: the wire names no recipient machine, so a
//     message addressed to an agent of another machine can still be claimed.
//
// The machine is never on the wire; a refusal says "on another machine" and
// does not name it.
//
// # Idempotency and batches
//
// POST /v1/bus/messages is all or nothing, in one transaction. The kit
// re-sends from its outbox after any failure and counts a 2xx as delivered
// (client.go RedeliverLocalOutbox, SendBusMessages), so:
//
//   - A message whose id is stored with the same content is a duplicate: the
//     request is 200, the stored row (status, claim, read time, attempts) is
//     not touched. A repeat that omits created_at matches any stored one.
//   - A message whose id is stored with different content is a 409 and the
//     whole request stores nothing. Answering 2xx would make the outbox mark
//     a message delivered that the server does not hold as sent; 409 is a
//     4xx that is neither 401 nor 403, so the outbox skips that one row and
//     goes on (shouldAbortOutboxRedeliver), instead of stopping the batch.
//   - Any invalid message (400, 403, 413) fails the whole request with the
//     index of the message, and nothing is stored. A 2xx with a per-item
//     report would be dropped silently (the client discards the body); a
//     partial store would deliver half of a batch the caller believes failed.
//     The kit sends one message per request, so this costs it nothing.
//   - The reply is a JSON object, never an array: the client decodes it into
//     a map.
//   - A request is at most cockpitapi.MaxRequestBytes (1 MiB) of encoded JSON,
//     the contract's one whole-request cap, enforced once by the middleware
//     chain (413 in the error shape, nothing stored). It is smaller than a full
//     batch of maximum-size messages (50 x 64 KiB): the contract's limits bound
//     one field each, and the client splits a batch by encoded size as well as
//     by count. A message within every field limit always fits a request
//     alone. This package has no cap of its own.
//
// # Machine binding
//
// The only machine id in a write body is BusEnvelope.machine_id, the sending
// machine, on POST /v1/bus/messages: each message goes through
// auth.BindMachine, so a machine-bound token sends only as its own machine
// (403 for another, stamped when omitted), and an unbound machine token or
// admin must name one (400). claim, complete, release and read carry no
// machine id (cockpitapi.BusClaimRequest and the others have none), so no
// binding applies to them; their fence is the agent string and, for complete
// and release, the claiming machine (above).
//
// # Listing
//
// GET /v1/bus/messages?to_project&id&include_read&status&to_agent&limit&cursor
// returns {messages, next_cursor}, newest arrival first: ordered and paged by
// seq, a number the server assigns as a message is stored. created_at is what
// the sender reported (an RFC 3339 time, kept as UTC whole seconds); it is
// shown and never orders, pages or is bounded against the server's clock, so
// a message dated tomorrow does not stay at the top, a redelivery dated last
// week is a new message at the top (and its wake event says so), and a
// machine with a wrong clock is not refused. The kit merges rows by created_at
// itself; the server's order only decides which rows make a page.
// to_project is optional. Filters mirror the kit's local store
// (store.MessageStore.Inbox) and its post-filter (bus.inboxHeaderMatches):
//
//	status ""       include_read=false: unread or in_progress, not read; true: every status
//	status all      every status
//	status open     unread or in_progress (not read, unless include_read)
//	status unread   unread (not read, unless include_read)
//	status in_progress | done | failed   exactly that status; include_read has no effect
//	to_agent X      messages addressed to X and unaddressed ones
//	id I            the message with that id (the client sends include_read=true with it)
//
// limit defaults to 50 (the kit's inbox default) and is clamped to 500; the
// kit asks for 200 to resolve an id prefix, which the client does by itself
// over that page (ResolveBusMessageID) and the server therefore need not
// support. A page is also cut at 3 MiB because the client reads at most
// 4 MiB of a reply; next_cursor is set whenever older messages remain.
//
// The cursor (cursor.go) is the seq of the last message of the page: opaque,
// fixed to its query and database, and a 400 when malformed or foreign. The
// indexes that serve each query shape are listed in migration 0001 and
// checked by TestQueryPlans.
//
// # Wake events
//
// After a commit the lane publishes cockpitapi.StreamEventBus with the
// message id, never content, for every change the inbox shows: a message
// stored, a claim won, a completion, a release that moved a message, and a
// read mark that set read_at (which hides the message from the default
// view). Duplicates, lost claims, no-op releases and repeat completions
// change nothing and publish nothing. Messages that ops-cockpit import
// stores (Import, import.go, which states the import rule) publish nothing
// either.
//
// # Failure
//
// Statuses follow the client's branches (client.go doJSONAuth): 401 only for
// a missing or invalid credential (the router; the client refreshes its token
// once), 403 for authorisation (tier, machine binding), other 4xx per
// message or request (the outbox skips the row), 503 with Retry-After for a
// busy database (the client treats a non-4xx failure as transient and keeps
// the message in its outbox). A write waits at most store.WriteTimeout (1.5 s)
// for the database. Every refusal is cockpitapi.ErrorBody and echoes no
// credential or body.
//
// A write has one budget, store.WriteTimeout, counted from the moment the
// handler starts the write: the wait in the queue below, the wait for SQLite's
// lock and the write itself all draw on it, and none has a clock of its own.
// The time a request spends before that (reading and checking it, the
// credential lookup, waiting to be scheduled) is outside it. A write that has
// not finished when the budget ends is rolled back and answers 503 with
// Retry-After at that moment, never later.
//
// Every writer of the server, this lane's and the other lanes', passes one at
// a time through the database's first-come-first-served write gate
// (store.Writes, used by write below) before it takes SQLite's write lock, so
// while the queued writes fit in the budget every one of them is served, in
// the order they arrived; SQLite's own lock polling backs off to 100 ms and
// serves no one in order. TestWriteQueueIsFirstComeFirstServedWithinOneBudget
// states this exactly, on a clock the test moves. Another process (the token
// subcommand) is held off only by SQLite's lock.
//
// # Authority
//
// This is the current rule, not a defect: the server enforces who may act as
// which machine (a machine-bound token sends only as its own machine), and
// nothing finer, apart from the claiming machine above. The agent name of
// claim, complete and release is whatever the caller asserts, a message is
// addressed to a project by a name and not by a membership, and there is no
// project isolation. So any machine token can:
//
//   - complete a message nobody has claimed (attempts 0) that is addressed to
//     another agent, and claim any message while naming any agent;
//   - release a finished message that no other machine finished (any
//     finished message, for the shared machine token or the admin tier),
//     claim it again and complete it again, and repeat this until attempts reaches the
//     kit's poison threshold (3), as many times as it likes by naming a new
//     agent;
//   - mark any message read for the whole fleet (read_at hides it from the
//     default view of every reader).
//
// These are the kit's rules for its local store (a replay of a finished row;
// complete without a claim; read as a single flag), and the server widens
// their reach from one machine to the fleet; it does not add a check the kit
// does not have. One narrowing becomes possible once the kit stamps claimed_by
// on a message it finishes locally: complete without a claim could then
// require the agent to be the addressee (or the message unaddressed). It is
// not made now, because the outbox completes a locally finished message with
// the agent the local store recorded, "redeliver-local-only" when none, and a
// server that refused it would leave those rows unsynced for good.
//
// # Retention
//
// Off by default: every message is kept for ever. With --retain-bus-days N
// (internal/config), a done or failed message is deleted N days after its
// completed_at, by the server's hourly pass or ops-cockpit prune
// (internal/retention); an unread or in_progress one never is. retention.go
// is the exact rule, and says what a resend of a deleted message does.
package bus

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Feature describes the bus feature.
func Feature() feature.Feature { return newFeature(time.Now) }

// option adjusts a service as it is built; the tests use it to observe or
// break a step (the commit) that cannot be failed from outside.
type option func(*service)

func newFeature(now func() time.Time, opts ...option) feature.Feature {
	return feature.Feature{
		Name:         "bus",
		Capabilities: func() []string { return []string{cockpitapi.CapabilityBus} },
		Register:     func(rt *httpapi.Router, d feature.Deps) { register(rt, d, now, opts...) },
		Migrations:   migrationsFS(),
		Retention:    retention(),
	}
}

// service is the lane at run time, built by Register.
type service struct {
	db  *store.DB
	log *slog.Logger
	pub feature.Publisher
	now func() time.Time
	// writes is the database's one write gate; the tests set its hooks.
	writes *store.Writes

	mu       sync.Mutex
	instance string // bus_meta 'instance', read once
}

func register(rt *httpapi.Router, d feature.Deps, now func() time.Time, opts ...option) {
	if d.DB == nil {
		panic("bus: Register without a database")
	}
	s := &service{db: d.DB, log: d.Logger, pub: d.Publisher, now: func() time.Time { return now().UTC() },
		writes: d.DB.Writes()}
	for _, o := range opts {
		o(s)
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.pub == nil {
		s.pub = feature.NopPublisher{}
	}
	rt.HandleFunc("POST "+cockpitapi.RouteBusMessages, auth.RequireMachine, s.handleSend)
	rt.HandleFunc("GET "+cockpitapi.RouteBusMessages, auth.RequireRead, s.handleList)
	rt.HandleFunc("POST "+cockpitapi.RouteBusClaim, auth.RequireMachine, s.handleClaim)
	rt.HandleFunc("POST "+cockpitapi.RouteBusComplete, auth.RequireMachine, s.handleComplete)
	rt.HandleFunc("POST "+cockpitapi.RouteBusRelease, auth.RequireMachine, s.handleRelease)
	rt.HandleFunc("POST "+cockpitapi.RouteBusRead, auth.RequireMachine, s.handleRead)
}

// instanceID returns this database's cursor identity (bus_meta 'instance').
func (s *service) instanceID(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.instance != "" {
		return s.instance, nil
	}
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM bus_meta WHERE key = 'instance'`).Scan(&v)
	if err != nil {
		return "", err
	}
	if v == "" {
		return "", errors.New("bus: empty instance id")
	}
	s.instance = v
	return v, nil
}
