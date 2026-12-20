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
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// MachineTokenPrefix starts every per-machine token. It lets the profile
// recognise its own bearers (others are ErrUnrecognizedCredential, so the
// chain rule holds) and lets secret scanners find leaked tokens.
const MachineTokenPrefix = "ocm_"

// MachineToken is one issued token's public record. It never holds the token
// or its hash.
type MachineToken struct {
	ID         string    `json:"id"`
	MachineID  string    `json:"machine_id"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at,omitzero"`
	RevokedAt  time.Time `json:"revoked_at,omitzero"`
}

// Revoked reports whether the token was revoked.
func (t MachineToken) Revoked() bool { return !t.RevokedAt.IsZero() }

// ErrTokenNotFound: no token has the given id.
var ErrTokenNotFound = errors.New("no machine token with that id")

// TokenStore lists and revokes per-machine tokens. It needs no pepper, so it
// works when the pepper is lost. It is safe for concurrent use, and several
// processes (the server and the admin subcommands) may use one database at
// once: every call is one SQLite transaction, and the server reads the token
// table on every request with no cache, so a revoke is in effect for the
// next request that starts after it returns. Last-used times are written by
// the server every flush interval (activity.go), so list may show them up to
// that late.
type TokenStore struct {
	db  *store.DB
	now func() time.Time
}

// NewTokenStore returns the pepper-free token operations. db must be open
// and migrated.
func NewTokenStore(db *store.DB) *TokenStore { return &TokenStore{db: db, now: time.Now} }

// Tokens adds issuing and verifying, which need the pepper.
type Tokens struct {
	*TokenStore
	pepper    []byte
	source    string
	tightened string    // the pepper file, when its mode was restricted at start-up
	act       *activity // set by Service; nil in the admin commands
}

// OpenTokens resolves the token pepper (the supplied one, or the data
// directory's file, generated only while the database records none) and
// checks it against the database's record; see ErrPepperMismatch and
// ErrPepperMissing. suppliedSource is config.SourceEnvironment or
// config.SourceFile for a supplied pepper. db must be open and migrated.
func OpenTokens(ctx context.Context, db *store.DB, dataDir string, supplied config.Secret, suppliedSource string) (*Tokens, error) {
	pepper, source, tightened, err := resolvePepper(ctx, db, dataDir, supplied, suppliedSource)
	if err != nil {
		return nil, err
	}
	return &Tokens{TokenStore: NewTokenStore(db), pepper: pepper, source: source, tightened: tightened}, nil
}

func (t *Tokens) hash(token string) []byte {
	mac := hmac.New(sha256.New, t.pepper)
	mac.Write([]byte(token))
	return mac.Sum(nil)
}

// Issue creates a token bound to machineID and returns its record and the
// token. The token is returned exactly once: only its keyed hash is stored.
func (t *Tokens) Issue(ctx context.Context, machineID string) (MachineToken, string, error) {
	if !auth.ValidMachineID(machineID) {
		return MachineToken{}, "", fmt.Errorf("machine_id %q is not valid: %s", machineID, auth.MachineIDRule)
	}
	secret := make([]byte, 32)
	idb := make([]byte, 8)
	if _, err := rand.Read(secret); err != nil {
		return MachineToken{}, "", err
	}
	if _, err := rand.Read(idb); err != nil {
		return MachineToken{}, "", err
	}
	token := MachineTokenPrefix + base64.RawURLEncoding.EncodeToString(secret)
	rec := MachineToken{ID: "mt-" + hex.EncodeToString(idb), MachineID: machineID, CreatedAt: t.now().UTC().Truncate(time.Millisecond)}
	if _, err := t.db.Unguarded().ExecContext(ctx,
		"INSERT INTO session_machine_tokens (id, machine_id, token_hash, created_at) VALUES (?, ?, ?, ?)",
		rec.ID, rec.MachineID, t.hash(token), rec.CreatedAt.UnixMilli()); err != nil {
		return MachineToken{}, "", fmt.Errorf("store machine token: %w", err)
	}
	return rec, token, nil
}

// List returns every token's record, oldest first.
func (t *TokenStore) List(ctx context.Context) ([]MachineToken, error) {
	rows, err := t.db.QueryContext(ctx,
		"SELECT id, machine_id, created_at, last_used_at, revoked_at FROM session_machine_tokens ORDER BY created_at, id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []MachineToken
	for rows.Next() {
		rec, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func scanToken(row interface{ Scan(...any) error }) (MachineToken, error) {
	var rec MachineToken
	var created int64
	var used, revoked sql.NullInt64
	if err := row.Scan(&rec.ID, &rec.MachineID, &created, &used, &revoked); err != nil {
		return MachineToken{}, err
	}
	rec.CreatedAt = time.UnixMilli(created).UTC()
	if used.Valid {
		rec.LastUsedAt = time.UnixMilli(used.Int64).UTC()
	}
	if revoked.Valid {
		rec.RevokedAt = time.UnixMilli(revoked.Int64).UTC()
	}
	return rec, nil
}

// Holds reports whether any token record, revoked or not, is bound to exactly
// machineID. SQLite compares TEXT with the BINARY collation, so the match is
// byte for byte and case-sensitive.
func (t *TokenStore) Holds(ctx context.Context, machineID string) (bool, error) {
	var one int
	err := t.db.QueryRowContext(ctx, "SELECT 1 FROM session_machine_tokens WHERE machine_id = ? LIMIT 1", machineID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Revoke revokes the token with the given id and returns its record.
// Revoking a revoked token changes nothing and is not an error.
func (t *TokenStore) Revoke(ctx context.Context, id string) (MachineToken, error) {
	if _, err := t.db.Unguarded().ExecContext(ctx,
		"UPDATE session_machine_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL",
		t.now().UTC().UnixMilli(), id); err != nil {
		return MachineToken{}, err
	}
	rec, err := scanToken(t.db.QueryRowContext(ctx,
		"SELECT id, machine_id, created_at, last_used_at, revoked_at FROM session_machine_tokens WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return MachineToken{}, ErrTokenNotFound
	}
	return rec, err
}

// RevokeAll revokes every active token and clears the pepper record, so the
// next start adopts the supplied pepper or generates a new one. It is the
// recovery when the pepper is lost (RecoveryCommand). It returns how many
// tokens it revoked.
func (t *TokenStore) RevokeAll(ctx context.Context) (int64, error) {
	tx, err := t.db.Unguarded().BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, "UPDATE session_machine_tokens SET revoked_at = ? WHERE revoked_at IS NULL", t.now().UTC().UnixMilli())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, "DELETE FROM session_settings WHERE name = 'token_pepper_check'"); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// Verify implements auth.Verifier. A bearer without MachineTokenPrefix is
// ErrUnrecognizedCredential (another profile's); one with it that is unknown
// or revoked is ErrInvalidCredential (401). The lookup is by keyed hash, so
// the database never compares the token itself and timing reveals nothing
// about a token without the pepper. Verify only reads the database; the use
// is recorded in memory (activity.go).
func (t *Tokens) Verify(r *http.Request) (auth.Principal, error) {
	token, err := auth.Bearer(r)
	if err != nil {
		return auth.Principal{}, err
	}
	if !strings.HasPrefix(token, MachineTokenPrefix) {
		return auth.Principal{}, auth.ErrUnrecognizedCredential
	}
	ctx := r.Context()
	var id, machineID string
	var revoked sql.NullInt64
	err = t.db.QueryRowContext(ctx,
		"SELECT id, machine_id, revoked_at FROM session_machine_tokens WHERE token_hash = ?",
		t.hash(token)).Scan(&id, &machineID, &revoked)
	if errors.Is(err, sql.ErrNoRows) {
		return auth.Principal{}, auth.ErrInvalidCredential
	}
	if err != nil {
		return auth.Principal{}, fmt.Errorf("machine token lookup: %w", err)
	}
	if revoked.Valid {
		return auth.Principal{}, auth.ErrInvalidCredential
	}
	if t.act != nil && !auth.IsRecheck(ctx) { // nil outside a server (admin commands)
		t.act.tokenUsed(id, t.now())
	}
	return auth.Principal{Kind: auth.KindMachine, MachineID: machineID}, nil
}

var _ auth.Verifier = (*Tokens)(nil)
