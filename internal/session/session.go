// Package session is the sessions lane: per-machine bearer tokens and human
// sign-in sessions (ADR-0007 Decision 7.1-7.3, 7.5). It owns the
// session_* tables, the POST and DELETE /v1/session routes, and two
// credential profiles that Verifiers returns for the chain after the static
// tier tokens: machine tokens, then the session cookie.
//
// # Per-machine tokens
//
// A machine token ("ocm_" + 43 base64url characters) is bound to one
// machine_id when issued and verifies to a machine-tier principal carrying
// that machine_id; write handlers apply auth.BindMachine. Only
// HMAC-SHA256(token pepper, token) is stored. Tokens are issued, listed and
// revoked by the server binary's admin subcommands (ops-cockpit token ...),
// not over HTTP; they open the database directly and may run while the
// server runs: SQLite serializes the writers, and the server reads the token
// table on every request with no cache, so an issued or revoked token is in
// effect for every request that starts after the subcommand returns. No
// request ever waits on a database write: uses are recorded in memory and
// written by one flusher goroutine (activity.go).
//
// # Human sessions
//
// POST /v1/session exchanges the login secret for a session cookie; DELETE
// /v1/session revokes it. Wire shape (the body is cockpitapi.SessionRequest,
// contract 1.4; the responses below are what this server answers):
//
//	POST /v1/session  body {"login_secret":"<string>"}
//	  204  signed in; Set-Cookie carries the session
//	  400  malformed body (not one JSON object, a field of the wrong type,
//	       trailing data, over the size limit); unknown fields are ignored
//	  401  wrong login secret, including a missing, null or empty one
//	  403  an Origin header other than the public origin
//	  429  rate limited; Retry-After: <seconds>
//	  503  the database is busy or failing (bounded wait); Retry-After
//	  501  sign-in is not configured (no login secret)
//	DELETE /v1/session
//	  204  whether or not a session existed; the cookie is cleared
//	  403  a session cookie without an Origin equal to the public origin
//	  503  the database is busy or failing (bounded wait); Retry-After
//
// Every error body is cockpitapi.ErrorBody. A bearer token has no effect on
// either route. The browser learns whether it is signed in from GET
// /v1/meta: the full form (with server_version) means signed in.
//
// The cookie is HttpOnly, Secure (decided in cookieSecure), SameSite=Strict,
// Path=/, no Domain, and Max-Age the maximum lifetime; its name is
// CookieName(public origin), which carries the port on an http origin. Its
// value is signed with the session key, and the session is recorded in the
// database, so sign-out and expiry really revoke it. A session satisfies the
// read tier on GET and HEAD only (auth.Principal.SatisfiesRequest).
//
// # Server secrets
//
// The login secret, session key and token pepper come from the environment
// or a file (package config). Without a login secret the server starts and
// does not offer sign-in. A session key or token pepper that is not supplied
// is generated once into the data directory (files SessionKeyFile and
// TokenPepperFile, 0600 on Unix) and reused after, so a single machine or a
// home server needs no secret store; a deployer who keeps secrets apart from
// the data (a cloud volume that is snapshotted) supplies them instead. The
// login secret is recorded as a keyed fingerprint (never the secret or a plain
// hash of it), and a start with another login secret, or none, ends every
// signed-in session (Sessions.endOtherSecretsSessions). The
// pepper is checked against the database (ErrPepperMismatch), so the server
// and the admin subcommands cannot silently use different peppers, and a
// pepper is never generated while the database records one
// (ErrPepperMissing: a lost pepper file, or a database restored without it).
// The one recovery is RecoveryCommand, which revokes every machine token and
// clears the record. Listing and revoking tokens need no pepper.
package session

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Service is the sessions lane, built once per server by the wiring
// (internal/app): it hands out both the credential profiles (Verifiers) and
// the feature (Feature), which share one set of secrets, session state and
// activity records. It holds no package-level state, so two Services in one
// process share nothing.
//
// Construction is in two steps because the wiring needs the feature's
// migrations before the database exists: New, then Open once the database
// is open and migrated, then Register (through the server) and Verifiers.
// Setup is sequential, so the Service needs no lock.
type Service struct {
	cfg config.Config
	now func() time.Time

	db        *store.DB
	tokens    *Tokens
	sessions  *Sessions
	act       *activity
	log       *slog.Logger  // the server's, from Register
	flushDone chan struct{} // closed when the activity flusher has stopped
	flushing  atomic.Int32  // flusher goroutines started and not yet stopped; 0 or 1
}

// New returns the lane's service for cfg.
func New(cfg config.Config) *Service { return newService(cfg, time.Now) }

func newService(cfg config.Config, now func() time.Time) *Service {
	return &Service{cfg: cfg, now: now, log: slog.Default()}
}

// Open resolves the token pepper and session key against the open, migrated
// database and builds the credential profiles. Call it once, before
// Register and Verifiers.
func (s *Service) Open(db *store.DB) error {
	if s.db != nil {
		return errors.New("session: service already opened")
	}
	if db == nil {
		return errors.New("session: no database")
	}
	act := newActivity(db)
	act.idle = s.cfg.SessionIdleTimeout
	tokens, err := OpenTokens(context.Background(), db, s.cfg.DataDir, s.cfg.TokenPepper, s.cfg.Sources["TOKEN_PEPPER"])
	if err != nil {
		return err
	}
	tokens.now, tokens.act = s.now, act
	sessions, err := newSessions(db, s.cfg, s.now, act)
	if err != nil {
		return err
	}
	if sessions.endedAtStart, err = sessions.endOtherSecretsSessions(context.Background(), s.cfg.LoginSecret.Reveal()); err != nil {
		return fmt.Errorf("session: check the login secret: %w", err)
	}
	s.db, s.tokens, s.sessions, s.act = db, tokens, sessions, act
	return nil
}

// Verifiers returns this lane's credential profiles, in the order the chain
// asks them after the static tier tokens: machine tokens, then the session
// cookie. Call it after Open.
func (s *Service) Verifiers() []auth.Verifier {
	if s.db == nil {
		panic("session: Verifiers before Open")
	}
	return []auth.Verifier{s.tokens, s.sessions}
}

// Feature describes the session feature. Its Register needs Open first.
func (s *Service) Feature() feature.Feature {
	return feature.Feature{
		Name: "session",
		// The contract defines no capability string for sign-in; nothing is
		// advertised.
		Capabilities: func() []string { return nil },
		Register:     s.register,
		Migrations:   migrationsFS(),
	}
}

// LastContacts implements feature.Contacts: when each machine last used one
// of its per-machine tokens, and whether it holds an unrevoked one, from the
// use records (memory first, then the database). It never writes, so the
// request path that calls it does not wait on a write. Before Open there are
// no records and it returns none.
func (s *Service) LastContacts(ctx context.Context) (map[string]feature.Contact, error) {
	if s.act == nil {
		return map[string]feature.Contact{}, nil
	}
	return s.act.lastContacts(ctx)
}

var _ feature.Contacts = (*Service)(nil)

// HoldsMachineToken implements feature.MachineTokens: whether any token
// record names machineID, revoked or not. Records are never deleted, so an id
// that was issued a token holds one for good. Before Open nothing is known,
// and it says the id holds one (the careful answer).
func (s *Service) HoldsMachineToken(ctx context.Context, machineID string) (bool, error) {
	if s.db == nil {
		return true, nil
	}
	return NewTokenStore(s.db).Holds(ctx, machineID)
}

var _ feature.MachineTokens = (*Service)(nil)

// DeriveKey implements feature.Keys from the session key. Call it after Open.
func (s *Service) DeriveKey(purpose string) []byte {
	if s.sessions == nil {
		panic("session: DeriveKey before Open")
	}
	return s.sessions.derive(purpose)
}

var _ feature.Keys = (*Service)(nil)

// Close makes the final activity flush. Call it after the server has
// stopped (its base context has ended and in-flight requests have drained)
// and before the database is closed: it waits up to finalFlushTimeout for
// the flusher to stop, then writes what is left in memory, bounded by
// finalFlushTimeout again, so use recorded by the last requests is kept.
func (s *Service) Close() {
	if s.act == nil {
		return
	}
	if s.flushDone != nil {
		select {
		case <-s.flushDone:
		case <-time.After(finalFlushTimeout):
			s.log.Warn("sessions: activity flusher did not stop in time")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), finalFlushTimeout)
	defer cancel()
	if err := s.act.flush(ctx, s.now()); err != nil {
		s.log.Warn("sessions: final activity flush failed; last-used times since the previous flush are lost", "err", err)
	}
}

func newSessions(db *store.DB, cfg config.Config, now func() time.Time, act *activity) (*Sessions, error) {
	if db == nil {
		return nil, errors.New("session: no database")
	}
	key, source, tightened, err := resolveSecret(cfg.DataDir, SessionKeyFile, cfg.SessionKey, cfg.Sources["SESSION_KEY"], true)
	if err != nil {
		return nil, err
	}
	if cfg.PublicOrigin == "" {
		return nil, errors.New("session: no public origin")
	}
	return &Sessions{
		db: db, key: key, now: now,
		idle: cfg.SessionIdleTimeout, max: cfg.SessionMaxLifetime,
		origin: cfg.PublicOrigin, cookie: CookieName(cfg.PublicOrigin), source: source, tightened: tightened, act: act,
	}, nil
}

// loginBodyLimit caps the sign-in request body.
const loginBodyLimit = 4 << 10

type handler struct {
	sessions    *Sessions
	login       *[sha256.Size]byte // nil: sign-in not configured
	limit       *limiter
	behindProxy bool
	now         func() time.Time
	log         *slog.Logger
}

func (s *Service) register(rt *httpapi.Router, d feature.Deps) {
	if s.db == nil || s.db != d.DB {
		panic("session: Register before Open, or with another database")
	}
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	s.log = log
	if d.BaseContext != nil && s.flushDone == nil {
		done, act := make(chan struct{}), s.act
		s.flushDone = done
		s.flushing.Add(1) // counted here, not in the goroutine, so it is exact the moment Register returns
		go func() {
			defer close(done)
			defer s.flushing.Add(-1) // before done closes: Close returning means the count is 0
			act.run(d.BaseContext, flushInterval, s.now, log)
		}()
	}
	sess, pepper := s.sessions, s.tokens.source
	for _, path := range []string{sess.tightened, s.tokens.tightened} {
		if path != "" { // the path only, never the value
			log.Warn("sessions: secret file was readable by group or others; restricted it to 0600", "path", path)
		}
	}
	if sess.endedAtStart > 0 {
		log.Warn("sessions: the login secret is not the one the open sessions were made under; they ended", "sessions", sess.endedAtStart)
	}

	cfg := s.cfg
	h := &handler{sessions: sess, limit: newLimiter(), behindProxy: cfg.BehindTLSProxy, now: s.now, log: log}
	state := "absent"
	if cfg.LoginSecret != "" {
		digest := sha256.Sum256([]byte(cfg.LoginSecret.Reveal()))
		h.login = &digest
		state = "armed"
	}
	src := func(name string) string {
		if v := cfg.Sources[name]; v != "" {
			return v
		}
		return sourceAbsent
	}
	// Where each secret came from; never a value.
	h.log.Info("sessions", "sign_in", state, "public_origin", sess.origin, "cookie", sess.cookie,
		"idle_timeout", sess.idle.String(), "max_lifetime", sess.max.String(),
		"read_token", src("READ_TOKEN"), "machine_token", src("MACHINE_TOKEN"), "admin_token", src("ADMIN_TOKEN"),
		"login_secret", src("LOGIN_SECRET"), "session_key", sess.source, "token_pepper", pepper)
	rt.HandleFunc("POST "+cockpitapi.RouteSession, auth.Unauthenticated, h.signIn)
	rt.HandleFunc("DELETE "+cockpitapi.RouteSession, auth.Unauthenticated, h.signOut)
}

// refuseOrigin is the one cross-origin rule of /v1/session, for both methods
// (contract 1.4, routes.go), and it is the first thing either handler does:
// an Origin header that is present and is not the server's public origin is
// 403, whatever else is wrong with the request and whether or not it carries a
// cookie; and a DELETE that carries the session cookie and no Origin header at
// all is 403 too (a browser always sends one on that request), so a refused
// sign-out leaves the session in place. It reports whether it refused.
func (h *handler) refuseOrigin(w http.ResponseWriter, r *http.Request, what string) bool {
	refused := false
	if len(r.Header.Values("Origin")) > 0 {
		refused = !originMatches(r, h.sessions.origin)
	} else if r.Method == http.MethodDelete {
		_, err := r.Cookie(h.sessions.cookie)
		refused = err == nil
	}
	if refused {
		httpapi.WriteError(w, http.StatusForbidden, "forbidden", what+" from "+h.sessions.origin)
	}
	return refused
}

func (h *handler) signIn(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.refuseOrigin(w, r, "sign in") {
		return
	}
	if h.login == nil {
		httpapi.WriteError(w, http.StatusNotImplemented, "sign-in is not configured on this server",
			"the operator sets OPS_COCKPIT_LOGIN_SECRET or --login-secret-file and restarts the server")
		return
	}
	if ok, wait := h.limit.allow(clientAddr(r, h.behindProxy), h.now()); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfterSeconds(wait)))
		httpapi.WriteError(w, http.StatusTooManyRequests, "too many sign-in attempts", "wait before trying again")
		return
	}
	secret, ok := readLogin(r)
	if !ok {
		httpapi.WriteError(w, http.StatusBadRequest, "malformed sign-in request", `send {"login_secret":"<string>"}`)
		return
	}
	got := sha256.Sum256([]byte(secret))
	if subtle.ConstantTimeCompare(got[:], h.login[:]) != 1 {
		httpapi.WriteError(w, http.StatusUnauthorized, "sign-in failed", "the login secret is not correct")
		return
	}
	ctx := r.Context()
	if c, err := r.Cookie(h.sessions.cookie); err == nil {
		// Replace, never stack, a prior session.
		if err := h.sessions.Revoke(ctx, c.Value); err != nil {
			httpapi.WriteDatabaseError(w, h.log, "sessions: sign-in", err)
			return
		}
	}
	v, err := h.sessions.Create(ctx)
	if err != nil {
		httpapi.WriteDatabaseError(w, h.log, "sessions: sign-in", err)
		return
	}
	h.sessions.setCookie(w, h.sessions.cookie, v, int(h.sessions.max/time.Second))
	w.WriteHeader(http.StatusNoContent)
}

// readLogin decodes exactly one cockpitapi.SessionRequest object. Unknown
// fields are ignored (the contract grows additively). A missing, null or
// empty secret is not malformed: it goes through the same comparison as
// any other guess and fails it (401), as the contract says.
func readLogin(r *http.Request) (string, bool) {
	dec := json.NewDecoder(io.LimitReader(r.Body, loginBodyLimit+1))
	var req cockpitapi.SessionRequest
	if err := dec.Decode(&req); err != nil {
		return "", false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return "", false // trailing data, or a body over the limit
	}
	return req.LoginSecret, true
}

func (h *handler) signOut(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if h.refuseOrigin(w, r, "sign out") {
		return
	}
	if c, err := r.Cookie(h.sessions.cookie); err == nil {
		if err := h.sessions.Revoke(r.Context(), c.Value); err != nil {
			httpapi.WriteDatabaseError(w, h.log, "sessions: sign-out", err)
			return
		}
	}
	h.sessions.setCookie(w, h.sessions.cookie, "", -1)
	w.WriteHeader(http.StatusNoContent)
}
