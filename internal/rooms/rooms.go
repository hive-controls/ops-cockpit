// Package rooms is the rooms feature lane: chat rooms in which seats (agent
// sessions) and the owner (a person using the Cockpit) talk, and a mention wakes
// a seat for a turn (ADR-0007 Decision 3, the /v1/rooms/* rows). docs/rooms-design.md
// is the design; this comment is what the code of this slice does. It owns the
// rooms_* tables and these routes:
//
//	POST /v1/rooms/seats/take    machine  take a seat for a session
//	POST /v1/rooms/seats/accept  machine  a session redeems an invite's code and takes its seat (invites.go)
//	POST /v1/rooms/seats/invites machine  the invites a seat asked for, with the codes of the open ones (invites.go)
//	POST /v1/rooms/read          machine  a seat reads a room (its own read moves its cursor)
//	POST /v1/rooms/post          machine  a seat posts
//	POST /v1/rooms/pass          machine  a seat ends its turn without a post
//	POST /v1/rooms/brief         machine  a seat writes the room's briefing
//	POST /v1/rooms/busy          machine  a seat marks itself busy, or clears it
//	POST /v1/rooms/pin           machine  a seat pins a note, or strikes a pin
//	POST /v1/rooms/react         machine  a seat reacts to a message
//	POST /v1/rooms/join          machine  a seat that left rejoins
//	POST /v1/rooms/leave         machine  a seat leaves
//	POST /v1/rooms/request       machine  a seat asks to join a listed room or to make a room
//	POST /v1/rooms/wait          machine  hold until a turn waits for the seat (wait.go)
//	POST /v1/rooms/relay/claim   machine  a machine's daemon claims the turns of its t3 seats (relay.go)
//	POST /v1/rooms/relay/done    machine  the daemon reports a claimed turn (relay.go)
//	POST /v1/rooms/relay/started machine  the daemon reports a start it was handed (invites.go)
//	GET  /v1/rooms               read     the rooms (?seat=, ?status=closed)
//	GET  /v1/rooms/listed        read     the rooms that can be asked to join
//	GET  /v1/rooms/requests      read     the requests (?status=, ?seat=)
//	GET  /v1/rooms/{id}          read     one room with its members, turns, prompts and budget
//	GET  /v1/rooms/{id}/messages read     the transcript, paged
//	POST /v1/rooms/request/confirm machine a seat confirming its own request: 403 (requests.go)
//	POST /v1/rooms/owner/{action} admin or a human session: the nineteen actions of owner.go
//
// The wire shapes are cockpitapi (contract 1.8); its doc comments are the rules
// and this package follows them. Every route of the contract is served, and the
// lane advertises "rooms", "rooms.owner", "rooms.invites", "rooms.alias",
// "rooms.all" and "rooms.discussion".
//
// # Timed discussions (contract 1.8)
//
// Only a person signed in to the browser starts or extends a discussion (discuss
// with minutes above 0; the admin token gets 403). While it is active, every
// message in the room queues a turn for every other member that can answer, and a
// seat's mention and the lead's turn from an ask spend no budget; each of these
// counts once against the discussion's own limit of 60 turns (discussion.go). It
// ends by its time, by 15 minutes without a word from the person, at 60 turns, or
// by discuss 0, pause or close. An end by time or by absence is lazy: expireTurns,
// which every write into a room calls first, stores it at the time it happened,
// and every read derives it (rules.go: discussionState, lapse). Migration 0003 adds
// the columns.
//
// # Aliases and @all (contract 1.8)
//
// A seat's alias is the name others see next to its handle; only the handle is a
// mention name. The owner sets or clears it (set_alias), and a take sets it; every
// alias set either way follows one check (alias.go: checkAlias, which applies
// cockpitapi.AliasPassesFor), an alias the seat already has is not judged again,
// and a change writes a line in each room of the seat that is not closed. A
// mention of an alias reaches nobody, and the note or line that says so names the
// seat. The owner's "@all" or "@here" queues a turn for every member that is not
// muted and has a session, with no budget and one line for all of them (owner.go:
// planAll, wakeAll); a seat's starts no turn by it and gets a note.
//
// # Invites and the lead (contract 1.7)
//
// An invite is a seat promised to a room (invites.go): a seat's create or invite
// request asks for it, the owner's approval opens it, and the first session on its
// machine that sends its code takes the seat. The code is derived from a key and
// the invite's id and never stored. An invite with auto_start is handed to its
// machine's daemon in a claim (relay.go), once. The seat whose create request is
// approved leads the room: a member's ask to the owner goes to the lead, which
// answers it or forwards it (a forward answers nothing). An ask goes to the owner
// at once when the lead cannot be given a turn, and later as soon as no turn is
// running in the room and none was queued there in the last 20 minutes, the lead
// is muted, or the seat stops being the lead (withLead, one SQL condition:
// settleAsks stores it where turns end, start or are queued and the lead changes,
// and reads apply it lazily). It then stays the owner's: only the owner's answer
// or dismissal ends it. An ask with an open forward is never a prompt itself, and
// only the owner's answer or dismissal, or the end of the forward, settles it.
//
// # Model
//
// A seat belongs to one session: its key is the T3 thread id (wake kind t3) or the
// session id (poll), and a machine has one seat per key (take). A room has members
// (seats), an owner, a transcript of messages with a per-room seq, a briefing, pins,
// reactions, a turn budget and turns. A message is immutable; what changes about it
// (an ask to the owner being answered) is in a table of its own. A turn is one wake
// of a seat in a room: queued, running, then replied, silent, failed, skipped or
// cancelled (rules.go: stepTurn, the one state machine, with its table test).
//
// # Mentions and turns
//
// "@handle" in a message addresses the seat of that handle if it is a member;
// "@owner" addresses the owner (a seat's message that does is an ask). A mention
// queues a turn (queueTurn) unless the room is paused, the seat is muted, has left
// or has no session, it already has a turn queued in the room (the mention folds in,
// and a transcript line says so) or, for a seat's message, the room's turn budget is
// spent (the owner's message resets it and its turns spend none). A turn is queued
// here: a t3 seat's turn is delivered by its machine's relay, a poll
// seat's for its next read (which starts it) or its post or pass (which end it).
// The database keeps at most one queued turn per room and seat and one running turn
// per seat as unique indexes.
//
// # Read cursors
//
// A seat's last_read_seq changes in exactly one place: its own POST /v1/rooms/read
// with neither since_seq nor headers. Every GET runs on the read handle and writes
// nothing; a guard test says so. A peek moves no cursor and starts no turn; like
// every seat route it records the seat's contact.
//
// # Who may do what
//
// A seat route is the machine tier (the admin tier too): a machine-bound token acts
// only on seats of its own machine (403 otherwise; the shared machine token must name
// the machine; take refuses another machine's identity), the read tier and a human
// session are refused. The GET routes are the read tier, so a human session reads.
// An owner action is the admin tier or a human session (auth.RequireOwner; a cookie write
// without the server's Origin is already 403 in the credential check); the machine and read tiers are 403. Every read-tier holder
// can read every room: unlisted hides a room from join requests only.
//
// # Delivery
//
// A turn of a t3 seat reaches its agent through the relay: the daemon of the seat's
// machine claims (relay/claim, also its heartbeat), runs the turn and reports it
// (relay/done). A turn of a poll seat reaches it through wait (held until a turn is
// queued for the seat; woken by the write that queues it, not by polling) and starts
// with the seat's own read. The state machine and the lazy rules are the same for both.
//
// # Write rules
//
// Every write goes through the database's write gate in one transaction and
// publishes a "rooms" wake event with the room's id (no id for a seat that has no
// room) after the commit; queueing a t3 seat's turn also publishes "relay". A
// refusal rolls the whole write back: nothing of a refused request is stored. The
// size limits are the contract's (cockpitapi limits.go): 413 over a limit and
// nothing stored; a value exactly at its limit is accepted. Text is stored as sent:
// the server refuses invalid UTF-8 and control characters, and sanitises nothing
// else; showing it safely is the reader's job.
//
// # Lazy rules
//
// Nothing runs on a timer. A running turn that has run more than 20 minutes fails
// ("no result in time"), and a queued turn whose seat has not checked in for 24
// hours (a poll seat) or whose machine has not claimed for 24 hours (a t3 seat) is
// cancelled ("the seat did not check in for 24 hours"). A GET reports the ending
// (rules.go: effective); the next write that touches the room, or starts a turn of
// the seat in any room, stores it (store.go: expireTurns) and publishes the room.
package rooms

import (
	"context"
	"crypto/rand"
	"database/sql"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// capabilities is what the lane advertises (see the package comment).
var capabilities = []string{cockpitapi.CapabilityRooms, cockpitapi.CapabilityRoomsOwner, cockpitapi.CapabilityRoomsInvites,
	cockpitapi.CapabilityRoomsAlias, cockpitapi.CapabilityRoomsAll, cockpitapi.CapabilityRoomsDiscussion}

// Feature describes the rooms feature.
func Feature() feature.Feature { return newFeature(time.Now) }

type option func(*service)

func newFeature(now func() time.Time, opts ...option) feature.Feature {
	return feature.Feature{
		Name:         "rooms",
		Capabilities: func() []string { return slices.Clone(capabilities) },
		Register:     func(rt *httpapi.Router, d feature.Deps) { register(rt, d, now, opts...) },
		Migrations:   migrationsFS(),
		Retention:    retention(),
	}
}

// service is the lane at run time, built by Register.
type service struct {
	db     *store.DB
	log    *slog.Logger
	pub    feature.Publisher
	now    func() time.Time
	writes *store.Writes
	// base ends when the server shuts down (a held wait ends with it); verify is
	// the credential check a held wait repeats; waiters are the held waits.
	base    context.Context
	verify  auth.Verifier
	waiters *waiters
	holds   *httpapi.Limiter // the bound on held waits, the stream's type and numbers
	recheck time.Duration
	waitMax time.Duration // the longest a wait is held
	// codeKey is the key invite codes are derived from (invites.go).
	codeKey []byte
}

func register(rt *httpapi.Router, d feature.Deps, now func() time.Time, opts ...option) {
	if d.DB == nil {
		panic("rooms: Register without a database")
	}
	s := &service{db: d.DB, log: d.Logger, pub: d.Publisher, now: func() time.Time { return now().UTC() }, writes: d.DB.Writes(),
		base: d.BaseContext, verify: d.Verifier, waiters: newWaiters(), holds: httpapi.NewHeldLimiter(), recheck: waitRecheck,
		waitMax: cockpitapi.RoomWaitMaxSeconds * time.Second}
	for _, o := range opts {
		o(s)
	}
	if s.log == nil {
		s.log = slog.Default()
	}
	if s.pub == nil {
		s.pub = feature.NopPublisher{}
	}
	if d.Keys != nil {
		s.codeKey = d.Keys.DeriveKey(codePurpose)
	} else {
		// No sessions lane (a test): a key for as long as the server runs.
		s.codeKey = make([]byte, 32)
		_, _ = rand.Read(s.codeKey)
	}
	seat := func(route string, h http.HandlerFunc) { rt.HandleFunc("POST "+route, auth.RequireMachine, h) }
	seat(cockpitapi.RouteRoomsSeatsTake, s.handleTake)
	seat(cockpitapi.RouteRoomsAccept, s.handleAccept)
	seat(cockpitapi.RouteRoomsSeatInvites, seatRoute(s, s.invitesOp()))
	seat(cockpitapi.RouteRoomsRead, seatRoute(s, readOp()))
	seat(cockpitapi.RouteRoomsPost, seatRoute(s, postOp()))
	seat(cockpitapi.RouteRoomsPass, seatRoute(s, passOp()))
	seat(cockpitapi.RouteRoomsBrief, seatRoute(s, briefOp()))
	seat(cockpitapi.RouteRoomsBusy, seatRoute(s, busyOp()))
	seat(cockpitapi.RouteRoomsPin, seatRoute(s, pinOp()))
	seat(cockpitapi.RouteRoomsReact, seatRoute(s, reactOp()))
	seat(cockpitapi.RouteRoomsJoin, seatRoute(s, joinOp()))
	seat(cockpitapi.RouteRoomsLeave, seatRoute(s, leaveOp()))
	seat(cockpitapi.RouteRoomsRequest, seatRoute(s, requestOp()))
	seat(cockpitapi.RouteRoomsWait, s.handleWait)
	seat(cockpitapi.RouteRoomsRequestConfirm, handleRequestConfirm)
	seat(cockpitapi.RouteRoomsRelayClaim, s.handleRelayClaim)
	seat(cockpitapi.RouteRoomsRelayDone, s.handleRelayDone)
	seat(cockpitapi.RouteRoomsRelayStarted, s.handleRelayStarted)

	rt.HandleFunc("GET "+cockpitapi.RouteRooms, auth.RequireRead, s.handleList)
	rt.HandleFunc("GET "+cockpitapi.RouteRoomsListed, auth.RequireRead, s.handleListed)
	rt.HandleFunc("GET "+cockpitapi.RouteRoomsRequests, auth.RequireRead, s.handleRequests)
	rt.HandleFunc("GET "+cockpitapi.RouteRooms+"/{id}", auth.RequireRead, s.handleDetail)
	rt.HandleFunc("GET "+cockpitapi.RouteRooms+"/{id}"+cockpitapi.RoomsMessagesSuffix, auth.RequireRead, s.handleMessages)

	// An owner action is the admin tier or a human session: auth.RequireOwner.
	rt.HandleFunc("POST "+cockpitapi.RouteRoomsOwner+"/{action}", auth.RequireOwner, s.handleOwner)
}

// ---- writes ---------------------------------------------------------------

// effects are the wake events a write has earned; the caller of write publishes
// them after the commit.
type effects struct {
	rooms []string
	// seatOnly is true for a change that has no room (a seat taken).
	seatOnly bool
	relay    bool
	// woken are the seats a turn was queued for: their waiters are woken.
	woken []string
}

// woke records that a turn was queued for the seat; relay says that a t3 seat's
// relay has work.
func (fx *effects) woke(seat string, relay bool) {
	if !slices.Contains(fx.woken, seat) {
		fx.woken = append(fx.woken, seat)
	}
	fx.relay = fx.relay || relay
}

// none reports that nothing was recorded: no room, seat or relay changed.
func (fx *effects) none() bool {
	return len(fx.rooms) == 0 && !fx.seatOnly && !fx.relay && len(fx.woken) == 0
}

// room records that a room changed (once).
func (fx *effects) room(id string) {
	if id != "" && !slices.Contains(fx.rooms, id) {
		fx.rooms = append(fx.rooms, id)
	}
}

// write runs fn in one transaction through the database's write gate
// (store.Writes.Do: one budget, store.WriteTimeout, for the wait in the queue, the
// wait for SQLite's lock and the write itself) and publishes the wake events fn
// reported after the commit. A refusal fn returns rolls the transaction back and is
// answered as itself; a database that is busy or failing is answered by
// httpapi.WriteDatabaseError (nothing was written). It reports whether fn committed;
// when it did not, the answer is written.
func (s *service) write(w http.ResponseWriter, r *http.Request, op string, fn func(ctx context.Context, tx *sql.Tx, fx *effects) error) bool {
	var fx effects
	err := s.writes.Do(r.Context(), func(ctx context.Context, tx *sql.Tx) error {
		fx = effects{}
		return fn(ctx, tx, &fx)
	})
	if !s.refused(w, op, err) {
		return false
	}
	s.waiters.wake(fx.woken...)
	for _, id := range fx.rooms {
		s.pub.Publish(cockpitapi.StreamEventRooms, id)
	}
	if fx.seatOnly && len(fx.rooms) == 0 {
		s.pub.Publish(cockpitapi.StreamEventRooms, "")
	}
	if fx.relay {
		s.pub.Publish(cockpitapi.StreamEventRelay, "")
	}
	return true
}

// readJSON reads the body of a route through the server's one body reader: 413
// over the chain's whole-request cap, 400 for anything else wrong with it,
// including text that is not valid UTF-8 (nothing with a replacement character is
// ever stored). It reports whether v is filled; when it is not, the answer is
// written.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return httpapi.ReadJSON(w, r, httpapi.JSONBody{ValidUTF8: true}, v)
}

// writeJSON writes every answer of the lane that is not a refusal: with
// Cache-Control: no-store, as every other lane does, since answers carry
// transcripts and invite codes (refusals get it from httpapi.WriteError).
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Cache-Control", "no-store")
	httpapi.WriteJSON(w, status, v)
}

func writeRefusal(w http.ResponseWriter, r *refusal) { httpapi.WriteError(w, r.status, r.msg, r.hint) }
