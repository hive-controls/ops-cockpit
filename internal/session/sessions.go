package session

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// Cookie names. The __Host- prefix makes the browser enforce Secure, Path=/
// and no Domain, so no other origin can plant or overwrite the cookie; it is
// used whenever the public origin is https. Browsers refuse __Host- cookies
// from plain-HTTP loopback origins (see the package comment), so an http
// loopback origin uses CookieNameHTTPBase-<port> with the same attributes.
// Cookies ignore the port, so the port in the name keeps two servers on one
// machine from overwriting each other's session.
const (
	CookieNameHTTPS    = "__Host-ops-cockpit-session"
	CookieNameHTTPBase = "ops-cockpit-session"
)

// CookieName returns the session cookie's name for a normalized public origin.
func CookieName(publicOrigin string) string {
	u, err := url.Parse(publicOrigin)
	if err != nil || u.Scheme == "https" {
		return CookieNameHTTPS
	}
	port := u.Port()
	if port == "" {
		port = "80"
	}
	return CookieNameHTTPBase + "-" + port
}

// cookieSecure decides the cookie's Secure attribute: the ONE place to
// change if the repository owner decides to omit Secure on a plain-HTTP
// loopback origin. ADR-0007 Decision 7.3 says the cookie is Secure, so it
// always is today. Chrome and Firefox keep a Secure cookie from
// http://127.0.0.1 and http://localhost; Safari does not.
func cookieSecure(publicOrigin string) bool { return true }

const cookieSigLabel = "ops-cockpit session cookie v1\x00"

// deriveLabel starts what derive signs; it differs from cookieSigLabel in its
// first bytes, so no derived key is ever a cookie's signature.
const deriveLabel = "ops-cockpit derived key v1\x00"

// Sessions records signed-in human sessions and verifies their cookies.
//
// The cookie value is base64url(id) "." base64url(HMAC-SHA256(session key,
// label || id)) for a random 32-byte id; the database stores only SHA-256(id).
// A session is valid while its row exists, now is before its absolute expiry
// (sign-in plus the maximum lifetime) and less than the idle timeout has
// passed since it was last seen (a request, or the per-ping check of an open
// stream; the rule is stated once in the config package comment, "Session
// lifetimes"). Verifying only reads the database: the
// last-seen time is kept in memory and written by the activity flusher, and
// validity uses the later of the in-memory and stored times, so it never
// depends on a flush having happened.
type Sessions struct {
	db        *store.DB
	key       []byte
	now       func() time.Time
	idle      time.Duration
	max       time.Duration
	origin    string
	cookie    string
	source    string
	tightened string // the session key file, when its mode was restricted at start-up
	act       *activity
	// endedAtStart is how many sessions endOtherSecretsSessions ended at
	// start-up because the login secret was not the one they were made under.
	endedAtStart int64
}

func (s *Sessions) sign(id []byte) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(cookieSigLabel))
	mac.Write(id)
	return mac.Sum(nil)
}

// derive is a key for one purpose made from the session key (feature.Keys).
func (s *Sessions) derive(purpose string) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(deriveLabel))
	mac.Write([]byte(purpose))
	return mac.Sum(nil)
}

// loginCheckPurpose names the key (derive) that fingerprints the login secret.
const loginCheckPurpose = "login secret check v1"

// loginFingerprint identifies a login secret without revealing it:
// HMAC-SHA256 under a key derived from the session key, never the secret or
// a plain hash of it (which a reader of the database could test guesses
// against). The empty secret (sign-in not configured) has one too.
func (s *Sessions) loginFingerprint(secret string) []byte {
	mac := hmac.New(sha256.New, s.derive(loginCheckPurpose))
	mac.Write([]byte(secret))
	return mac.Sum(nil)
}

// endOtherSecretsSessions runs once at start-up, before the server serves: when
// the login secret's fingerprint differs from the one recorded in
// session_settings ('login_secret_check'), or none is recorded, it deletes
// every human session and records the new one. So a session lives no longer
// than the login secret it was made under: changing the secret (or removing
// it) and restarting signs everyone out. A database from before the record
// existed has none, so its sessions end on the first start that records it.
// A new session key ends every session anyway (their cookies no longer
// verify), and changes the fingerprint too. It returns how many sessions
// ended.
func (s *Sessions) endOtherSecretsSessions(ctx context.Context, secret string) (int64, error) {
	fp := s.loginFingerprint(secret)
	tx, err := s.db.Unguarded().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var stored []byte
	err = tx.QueryRowContext(ctx, "SELECT value FROM session_settings WHERE name = 'login_secret_check'").Scan(&stored)
	switch {
	case err == nil && hmac.Equal(stored, fp):
		return 0, nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return 0, fmt.Errorf("read login secret record: %w", err)
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM session_human_sessions")
	if err != nil {
		return 0, err
	}
	ended, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO session_settings (name, value) VALUES ('login_secret_check', ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value", fp); err != nil {
		return 0, err
	}
	return ended, tx.Commit()
}

// parse returns the session id of a well-formed, correctly signed cookie
// value, or nil.
func (s *Sessions) parse(v string) []byte {
	a, b, ok := strings.Cut(v, ".")
	if !ok {
		return nil
	}
	id, err1 := base64.RawURLEncoding.DecodeString(a)
	sig, err2 := base64.RawURLEncoding.DecodeString(b)
	if err1 != nil || err2 != nil || len(id) != 32 || !hmac.Equal(sig, s.sign(id)) {
		return nil
	}
	return id
}

func idHash(id []byte) []byte {
	h := sha256.Sum256(id)
	return h[:]
}

// Create records a new session and returns its cookie value. (Expired
// sessions are deleted by the activity flusher.)
func (s *Sessions) Create(ctx context.Context) (string, error) {
	id := make([]byte, 32)
	if _, err := rand.Read(id); err != nil {
		return "", err
	}
	now := s.now().UTC()
	if err := s.db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			"INSERT INTO session_human_sessions (id_hash, created_at, last_seen_at, expires_at) VALUES (?, ?, ?, ?)",
			idHash(id), now.UnixMilli(), now.UnixMilli(), now.Add(s.max).UnixMilli())
		return err
	}); err != nil {
		return "", fmt.Errorf("record session: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(id) + "." + base64.RawURLEncoding.EncodeToString(s.sign(id)), nil
}

// Revoke deletes the session a cookie value names; an unknown or malformed
// value is not an error.
func (s *Sessions) Revoke(ctx context.Context, v string) error {
	id := s.parse(v)
	if id == nil {
		return nil
	}
	h := idHash(id)
	s.act.forgetSession(h)
	return s.db.Writes().Do(ctx, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM session_human_sessions WHERE id_hash = ?", h)
		return err
	})
}

// valid reports whether the cookie value names a live session and records
// its use in memory. It never writes to the database.
func (s *Sessions) valid(ctx context.Context, v string) (bool, error) {
	_, ok, err := s.validate(ctx, v)
	return ok, err
}

// sessionIDBytes is how much of a session's stored hash its public identifier
// keeps: 16 bytes (32 hex characters, 128 bits), far beyond any collision
// among live sessions.
const sessionIDBytes = 16

// publicID derives the opaque identifier carried as auth.Principal.SessionID
// from a session's stored id hash. The hash is SHA-256 of the random 32-byte
// session id, which only the cookie carries; a prefix of it neither reveals
// that id nor can name a session to valid, which accepts cookie values only.
func publicID(h []byte) string { return hex.EncodeToString(h[:sessionIDBytes]) }

// validate is valid, and also returns the session's id hash when it is live.
func (s *Sessions) validate(ctx context.Context, v string) (h []byte, ok bool, err error) {
	id := s.parse(v)
	if id == nil {
		return nil, false, nil
	}
	h = idHash(id)
	if s.act.isEnded(h) {
		return nil, false, nil
	}
	var lastSeen, expires int64
	err = s.db.QueryRowContext(ctx,
		"SELECT last_seen_at, expires_at FROM session_human_sessions WHERE id_hash = ?", h).Scan(&lastSeen, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("session lookup: %w", err)
	}
	now := s.now().UTC()
	seen := time.UnixMilli(max(lastSeen, s.act.lastSeen(h))) // memory first, database second
	if !now.Before(time.UnixMilli(expires)) || !now.Before(seen.Add(s.idle)) {
		s.act.endSession(h) // the flusher deletes the row
		return nil, false, nil
	}
	s.act.sessionSeen(h, now) // a recheck too: an open stream is use of the session
	return h, true, nil
}

// safeMethod reports a method that does not change state.
func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// originMatches reports whether the request carries exactly one Origin
// header equal to the public origin.
func originMatches(r *http.Request, origin string) bool {
	v := r.Header.Values("Origin")
	return len(v) == 1 && v[0] == origin
}

// Verify implements auth.Verifier for the session cookie. A request with an
// Authorization header is a bearer request: its cookie is ignored
// (ErrNoCredential), so a bad bearer stays a 401 and bearer requests are not
// subject to the Origin rule. An absent, malformed, wrongly signed, unknown,
// expired or revoked cookie is ErrNoCredential, never ErrInvalidCredential
// (cookies are ambient; see package auth). A valid cookie yields a human
// principal carrying a SessionID (a prefix of the stored id hash: a one-way
// digest of the id inside the cookie, never the cookie itself), which satisfies the read tier and nothing higher; on a
// state-changing method it also needs an Origin equal to the public origin,
// else *auth.ForbiddenError (403).
func (s *Sessions) Verify(r *http.Request) (auth.Principal, error) {
	if len(r.Header.Values("Authorization")) > 0 {
		return auth.Principal{}, auth.ErrNoCredential
	}
	c, err := r.Cookie(s.cookie)
	if err != nil {
		return auth.Principal{}, auth.ErrNoCredential
	}
	h, ok, err := s.validate(r.Context(), c.Value)
	if err != nil {
		return auth.Principal{}, err
	}
	if !ok {
		return auth.Principal{}, auth.ErrNoCredential
	}
	if !safeMethod(r.Method) && !originMatches(r, s.origin) {
		return auth.Principal{}, &auth.ForbiddenError{Hint: "a signed-in request that changes state must carry the Origin header " + s.origin}
	}
	return auth.Principal{Kind: auth.KindHuman, SessionID: publicID(h)}, nil
}

var _ auth.Verifier = (*Sessions)(nil)

// setCookie writes the session cookie: HttpOnly, Secure (cookieSecure),
// SameSite=Strict, Path=/, no Domain, Max-Age the absolute lifetime.
// maxAge < 0 clears it.
func (s *Sessions) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   cookieSecure(s.origin),
		SameSite: http.SameSiteStrictMode,
	})
}
