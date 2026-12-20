package session

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// Files the lane generates in the data directory when the deployer supplies
// no value (see the package comment, "Server secrets").
const (
	SessionKeyFile  = "session-key"
	TokenPepperFile = "token-pepper"
)

// Where a secret came from, as logged at start-up. Supplied secrets keep
// config's words (config.SourceEnvironment, config.SourceFile).
const (
	sourceGenerated = "generated"  // created in the data directory by this start
	sourceReused    = "reused"     // read from the data directory, created earlier
	sourceAbsent    = "absent"     // not set
	sourceNotLoaded = "not-loaded" // not resolved by this process
)

// errSecretFileMissing: the data-directory file is absent and may not be
// generated.
var errSecretFileMissing = errors.New("secret file missing")

// resolveSecret returns the supplied value with its source, or the one in
// dataDir/name: "reused" when the file existed, "generated" when this call
// created it (32 random bytes, base64url, 0600, created exclusively so
// concurrent starters agree). With mayGenerate false a missing file is
// errSecretFileMissing. tightened is the file's path when its mode was
// loosened and has been restricted to 0600 (the caller warns), else empty.
func resolveSecret(dataDir, name string, supplied config.Secret, suppliedSource string, mayGenerate bool) (value []byte, source, tightened string, err error) {
	if supplied != "" {
		if suppliedSource == "" {
			suppliedSource = config.SourceEnvironment
		}
		return []byte(supplied.Reveal()), suppliedSource, "", nil
	}
	if dataDir == "" {
		return nil, "", "", fmt.Errorf("session: no data directory for the %s file", name)
	}
	path := filepath.Join(dataDir, name)
	source = sourceReused
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if !mayGenerate {
			return nil, "", "", errSecretFileMissing
		}
		created, gerr := generate(path)
		if gerr != nil {
			return nil, "", "", gerr
		}
		if created {
			source = sourceGenerated
		}
		b, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("read %s: %w", path, err)
	}
	changed, err := tightenFile(path)
	if err != nil {
		return nil, "", "", err
	}
	if changed {
		tightened = path
	}
	v := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if err := config.CheckSecretValue(name+" file "+path, config.Secret(v)); err != nil {
		return nil, "", "", err
	}
	return []byte(v), source, tightened, nil
}

// generate creates path with a new random value; created is false when
// another process created it first.
func generate(path string) (bool, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create %s: %w", path, err)
	}
	_, werr := f.WriteString(base64.RawURLEncoding.EncodeToString(raw) + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(path)
		return false, fmt.Errorf("write %s: %w", path, werr)
	}
	return true, nil
}

// tightenFile keeps a data-directory secret file at 0600 on Unix, like the
// store does for the database. Windows modes do not express this; the data
// directory's ACL is the deployer's. It reports whether it changed the mode.
func tightenFile(path string) (bool, error) {
	if runtime.GOOS == "windows" {
		return false, nil
	}
	st, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if st.Mode().Perm()&0o077 == 0 {
		return false, nil
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return false, fmt.Errorf("restrict %s to 0600: %w", path, err)
	}
	return true, nil
}

const pepperCheckLabel = "ops-cockpit token pepper check v1"

// RecoveryCommand is the one way out when the pepper is lost.
const RecoveryCommand = "ops-cockpit token revoke --all"

// ErrPepperMismatch: the pepper differs from the one the database's active
// machine tokens were issued under, so none of them could verify.
var ErrPepperMismatch = errors.New("the token pepper differs from the one this database's active machine tokens were issued under")

// ErrPepperMissing: the database has active machine tokens issued under a
// recorded pepper, none was supplied and the data directory has no pepper
// file (lost, or a database restored without it). A new pepper is never
// generated while such tokens exist.
var ErrPepperMissing = errors.New("the database has active machine tokens issued under a token pepper, but no pepper was supplied and the pepper file is missing")

func pepperAdvice(dataDir string) string {
	return fmt.Sprintf("supply the original pepper through OPS_COCKPIT_TOKEN_PEPPER or --token-pepper-file, or restore %s; "+
		"if it is lost, run `%s` (it revokes every machine token and lets a new pepper be adopted; then issue new tokens)",
		filepath.Join(dataDir, TokenPepperFile), RecoveryCommand)
}

func fingerprint(pepper []byte) []byte {
	mac := hmac.New(sha256.New, pepper)
	mac.Write([]byte(pepperCheckLabel))
	return mac.Sum(nil)
}

func readFingerprint(ctx context.Context, db *store.DB) ([]byte, error) {
	var fp []byte
	err := db.QueryRowContext(ctx, "SELECT value FROM session_settings WHERE name = 'token_pepper_check'").Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return fp, err
}

// resolvePepper returns the pepper to hash tokens with: the supplied one,
// else the data directory's file, generated only when the database records
// no pepper or has no active token (the condition under which checkPepper
// adopts a different pepper too). It then checks the pepper against the
// record (checkPepper).
func resolvePepper(ctx context.Context, db *store.DB, dataDir string, supplied config.Secret, suppliedSource string) (pepper []byte, source, tightened string, err error) {
	fp, err := readFingerprint(ctx, db)
	if err != nil {
		return nil, "", "", fmt.Errorf("read token pepper record: %w", err)
	}
	active, err := activeTokens(ctx, db)
	if err != nil {
		return nil, "", "", err
	}
	pepper, source, tightened, err = resolveSecret(dataDir, TokenPepperFile, supplied, suppliedSource, fp == nil || active == 0)
	if errors.Is(err, errSecretFileMissing) {
		return nil, "", "", fmt.Errorf("%w (%d active); %s", ErrPepperMissing, active, pepperAdvice(dataDir))
	}
	if err != nil {
		return nil, "", "", err
	}
	if err := checkPepper(ctx, db, pepper, dataDir); err != nil {
		return nil, "", "", err
	}
	return pepper, source, tightened, nil
}

type queryer interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func activeTokens(ctx context.Context, q queryer) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM session_machine_tokens WHERE revoked_at IS NULL").Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count active machine tokens: %w", err)
	}
	return n, nil
}

// checkPepper records the pepper's fingerprint on first use and refuses a
// different pepper while any active token exists. With no active token a
// different pepper replaces the record.
func checkPepper(ctx context.Context, db *store.DB, pepper []byte, dataDir string) error {
	fp := fingerprint(pepper)
	tx, err := db.Unguarded().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var stored []byte
	err = tx.QueryRowContext(ctx, "SELECT value FROM session_settings WHERE name = 'token_pepper_check'").Scan(&stored)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return err
	case hmac.Equal(stored, fp):
		return nil
	default:
		active, err := activeTokens(ctx, tx)
		if err != nil {
			return err
		}
		if active > 0 {
			return fmt.Errorf("%w (%d active); %s", ErrPepperMismatch, active, pepperAdvice(dataDir))
		}
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO session_settings (name, value) VALUES ('token_pepper_check', ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value", fp); err != nil {
		return err
	}
	return tx.Commit()
}
