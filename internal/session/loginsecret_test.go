package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"net/http"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
)

// TestAnotherLoginSecretEndsTheSessions: a restart with the same login secret
// keeps the signed-in sessions; a restart with another one, or with none,
// ends every one of them; and a database from before the secret was recorded
// ends its sessions on the first start that records it (the safe side). The
// record is a keyed fingerprint: neither the secret nor its plain hash.
func TestAnotherLoginSecretEndsTheSessions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	restart := func(secret string) *Sessions {
		t.Helper()
		cfg := e.cfg
		cfg.LoginSecret = config.Secret(secret)
		vs, err := verifiers(e.db, cfg, e.clock.Now)
		if err != nil {
			t.Fatal(err)
		}
		return vs[1].(*Sessions)
	}
	live := func(s *Sessions, cookie string) bool {
		t.Helper()
		r, _ := http.NewRequest("GET", "/", nil)
		r.AddCookie(&http.Cookie{Name: CookieName(testOrigin), Value: cookie})
		p, err := s.Verify(r)
		if err != nil && err != auth.ErrNoCredential {
			t.Fatal(err)
		}
		return err == nil && p.Kind == auth.KindHuman
	}
	rows := func() int {
		t.Helper()
		var n int
		if err := e.db.QueryRow(`SELECT count(*) FROM session_human_sessions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	c := e.signIn()
	s := restart(e.login)
	if !live(s, c) {
		t.Fatal("a restart with the same login secret ended the session")
	}
	if s.endedAtStart != 0 {
		t.Fatalf("a restart with the same secret reports %d ended sessions", s.endedAtStart)
	}

	var stored []byte
	if err := e.db.QueryRow(`SELECT value FROM session_settings WHERE name = 'login_secret_check'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	plain := sha256.Sum256([]byte(e.login))
	if len(stored) != sha256.Size || bytes.Equal(stored, plain[:]) || bytes.Contains(stored, []byte(e.login)) {
		t.Fatalf("the record is not a keyed fingerprint: %x", stored)
	}

	other := randSecret(t)
	s = restart(other)
	if live(s, c) || rows() != 0 || s.endedAtStart != 1 {
		t.Fatalf("a restart with another login secret kept the session (live %v, rows %d, ended %d)", live(s, c), rows(), s.endedAtStart)
	}

	c2, err := s.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s = restart(""); live(s, c2) || rows() != 0 {
		t.Fatal("a restart without a login secret kept the session")
	}

	// A database from before the record: its sessions end once.
	c3, err := s.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Unguarded().Exec(`DELETE FROM session_settings WHERE name = 'login_secret_check'`); err != nil {
		t.Fatal(err)
	}
	if s = restart(""); live(s, c3) || rows() != 0 {
		t.Fatal("a session from before the record outlived the first start that records it")
	}
	c4, err := s.Create(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s = restart(""); !live(s, c4) {
		t.Fatal("a session made after the record ended on a restart with the same secret")
	}
}
