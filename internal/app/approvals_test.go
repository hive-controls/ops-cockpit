package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func liveRand(t *testing.T, n int, b64 bool) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	if b64 {
		return base64.RawURLEncoding.EncodeToString(b)
	}
	return hex.EncodeToString(b)
}

func liveUpload(t *testing.T, machine string) cockpitapi.ApprovalUpload {
	now := time.Now().UTC()
	return cockpitapi.ApprovalUpload{
		ApprovalCode: liveRand(t, 4, false), Challenge: liveRand(t, cockpitapi.ApprovalChallengeBytes, true),
		CommandDigest: liveRand(t, 32, false), CommandText: "git push --force", CreatedAt: now.Format(time.RFC3339),
		ExpiresAt: now.Add(5 * time.Minute).Format(time.RFC3339), Folder: "sub", Harness: "claude", MachineID: machine,
		RepoName: "repo", RequestID: liveRand(t, 16, false),
		Rules: []cockpitapi.ApprovalRule{{RuleID: "git-force-push", Words: "force push"}}, SessionHint: "abcd1234",
	}
}

func liveIntent(t *testing.T, machine string) cockpitapi.EnrolmentIntent {
	now := time.Now().UTC()
	return cockpitapi.EnrolmentIntent{CreatedAt: now.Format(time.RFC3339), EnrolmentID: liveRand(t, 16, false),
		ExpiresAt: now.Add(5 * time.Minute).Format(time.RFC3339), Label: "phone", MachineID: machine,
		PopChallenge: liveRand(t, cockpitapi.ApprovalChallengeBytes, true), RegChallenge: liveRand(t, cockpitapi.ApprovalChallengeBytes, true),
		RPID: "cockpit.example.com"}
}

func liveAssertion(t *testing.T) cockpitapi.ApprovalAssertion {
	return cockpitapi.ApprovalAssertion{AuthenticatorData: liveRand(t, 37, true), ClientDataJSON: liveRand(t, 120, true),
		CredentialID: liveRand(t, 16, true), Signature: liveRand(t, 70, true)}
}

// TestPersonRoutesRefuseEveryBearerThroughTheRealChain: approve, deny and
// complete, served by the real verifier chain, refuse each bearer tier (the
// read token, the shared machine token, a per-machine token, the admin token)
// with 403, an unknown bearer and no credential with 401, and a session cookie
// sent with no Origin or another Origin with 403. The admin token sent beside
// a session cookie is still 403: the cookie is ignored when an Authorization
// header is present. Only a session with the server's Origin passes.
func TestPersonRoutesRefuseEveryBearerThroughTheRealChain(t *testing.T) {
	w := startLiveWith(t, liveOpts{approvals: true, tiers: true})
	m1 := w.token("m1")
	signIn := w.writeRequest("session", "", "")
	if signIn.status != http.StatusNoContent {
		t.Fatalf("sign-in: %d %s", signIn.status, signIn.body)
	}
	var cookie string
	for _, c := range (&http.Response{Header: signIn.header}).Cookies() {
		cookie = c.Name + "=" + c.Value
	}
	if cookie == "" {
		t.Fatal("sign-in set no cookie")
	}

	newRequest := func() string {
		up := liveUpload(t, "m1")
		if a := w.do("POST", cockpitapi.RouteApprovals, m1, mustMarshal(t, up)); a.status != http.StatusCreated {
			t.Fatalf("upload: %d %s", a.status, a.body)
		}
		return up.RequestID
	}
	newEnrolment := func() string {
		in := liveIntent(t, "m1")
		if a := w.do("POST", cockpitapi.RouteApprovalEnrolments, m1, mustMarshal(t, in)); a.status != http.StatusCreated {
			t.Fatalf("enrol: %d %s", a.status, a.body)
		}
		return in.EnrolmentID
	}
	completion := cockpitapi.EnrolmentCompletion{ClientDataJSON: liveRand(t, 100, true), CredentialID: liveRand(t, 16, true),
		Proof: liveAssertion(t), PublicKeyAlg: cockpitapi.ApprovalAlgES256, PublicKeySPKI: liveRand(t, 91, true)}
	routes := []struct {
		name string
		path func() string
		body []byte
		ok   int
	}{
		{"approve", func() string {
			return cockpitapi.RouteApprovals + "/" + newRequest() + cockpitapi.ApprovalsApproveSuffix
		}, mustMarshal(t, liveAssertion(t)), http.StatusOK},
		{"deny", func() string { return cockpitapi.RouteApprovals + "/" + newRequest() + cockpitapi.ApprovalsDenySuffix }, []byte(`{}`), http.StatusOK},
		{"complete", func() string {
			return cockpitapi.RouteApprovalEnrolments + "/" + newEnrolment() + cockpitapi.EnrolmentsCompleteSuffix
		}, mustMarshal(t, completion), http.StatusOK},
	}
	unknown := strings.Repeat("u", auth.MinTokenLength)
	for _, r := range routes {
		p := r.path()
		for _, c := range []struct {
			who  string
			want int
			hdr  []string
			tok  string
		}{
			{"read token", http.StatusForbidden, nil, w.read},
			{"shared machine token", http.StatusForbidden, nil, w.shared},
			{"per-machine token", http.StatusForbidden, nil, m1},
			{"admin token", http.StatusForbidden, nil, w.admin},
			{"admin token beside a session", http.StatusForbidden, []string{"Cookie", cookie, "Origin", w.origin}, w.admin},
			{"unknown bearer", http.StatusUnauthorized, nil, unknown},
			{"no credential", http.StatusUnauthorized, nil, ""},
			{"session, no Origin", http.StatusForbidden, []string{"Cookie", cookie}, ""},
			{"session, another Origin", http.StatusForbidden, []string{"Cookie", cookie, "Origin", "http://other.example"}, ""},
		} {
			if a := w.do("POST", p, c.tok, r.body, c.hdr...); a.status != c.want {
				t.Errorf("%s by %s: %d %s, want %d", r.name, c.who, a.status, a.body, c.want)
			}
		}
		if a := w.do("POST", p, "", r.body, "Cookie", cookie, "Origin", w.origin); a.status != r.ok {
			t.Errorf("%s by a session with the server's Origin: %d %s, want %d", r.name, a.status, a.body, r.ok)
		}
	}
}

// TestAdminUploadForAMachineWithARevokedTokenIsRefused: an id whose only token
// is revoked still holds one, so the admin token may not upload for it (403);
// an id that never held a token may (201).
func TestAdminUploadForAMachineWithARevokedTokenIsRefused(t *testing.T) {
	w := startLiveWith(t, liveOpts{approvals: true, tiers: true})
	tok := w.issue("m-revoked")
	if _, err := w.toks.Revoke(context.Background(), tok.id); err != nil {
		t.Fatal(err)
	}
	if a := w.do("POST", cockpitapi.RouteApprovals, tok.tok, mustMarshal(t, liveUpload(t, "m-revoked"))); a.status != http.StatusUnauthorized {
		t.Errorf("the revoked token itself: %d, want 401", a.status)
	}
	if a := w.do("POST", cockpitapi.RouteApprovals, w.admin, mustMarshal(t, liveUpload(t, "m-revoked"))); a.status != http.StatusForbidden {
		t.Errorf("admin upload for an id with a revoked token: %d %s, want 403", a.status, a.body)
	}
	if a := w.do("POST", cockpitapi.RouteApprovals, w.admin, mustMarshal(t, liveUpload(t, "m-never"))); a.status != http.StatusCreated {
		t.Errorf("admin upload for an id that never held a token: %d %s, want 201", a.status, a.body)
	}
}

// TestApprovalsMigrateAnExistingDatabase: a database written before the
// approvals lane existed opens with the new binary; the approvals tables
// appear empty, the other lanes' data and versions are untouched, and a second
// open changes nothing.
func TestApprovalsMigrateAnExistingDatabase(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: dir, PublicOrigin: "http://127.0.0.1:8740",
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime}
	all := features(cfg, stream.New(), session.New(cfg))
	var before []feature.Feature
	for _, f := range all {
		if f.Name != "approvals" {
			before = append(before, f)
		}
	}
	if len(before) != len(all)-1 {
		t.Fatalf("%d features without approvals, want %d", len(before), len(all)-1)
	}
	ctx := context.Background()
	old, err := openStore(ctx, dir, before, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Unguarded().Exec(`INSERT INTO bus_messages (id, to_project, subject, created_at, received_at) VALUES ('m-1', 'p', 'kept', '2026-12-14T10:00:00Z', '2026-12-14T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	oldVersions, err := store.Versions(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := oldVersions["approvals"]; has {
		t.Fatalf("the old database already has approvals: %v", oldVersions)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		db, err := openStore(ctx, dir, all, quiet, false)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		versions, err := store.Versions(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		for owner, v := range oldVersions {
			if versions[owner] != v {
				t.Errorf("pass %d: %s is at version %d, was %d", pass, owner, versions[owner], v)
			}
		}
		if versions["approvals"] != 1 {
			t.Errorf("pass %d: approvals is at version %d, want 1", pass, versions["approvals"])
		}
		if len(versions) != len(oldVersions)+1 {
			t.Errorf("pass %d: owners %v, want the old ones and approvals", pass, versions)
		}
		var subject string
		if err := db.QueryRow(`SELECT subject FROM bus_messages WHERE id = 'm-1'`).Scan(&subject); err != nil || subject != "kept" {
			t.Errorf("pass %d: the bus message: %q, %v", pass, subject, err)
		}
		for _, tbl := range []string{"approvals_requests", "approvals_statuses", "approvals_enrolments"} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil || n != 0 {
				t.Errorf("pass %d: %s: %d rows, %v", pass, tbl, n, err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// adminWrites is every state-changing route the admin token may call, with
// what it does. ADR-0008 A11: the admin token can neither issue nor revoke a
// machine token nor remove a machine over HTTP (tokens are issued and revoked
// only by the ops-cockpit token command on the host, and a machine is removed
// only by ops-cockpit nodes forget). A route added to this list must be read
// against that rule first; the test fails until it is listed.
var adminWrites = map[string]string{
	"POST " + cockpitapi.RouteApprovals:                                              "upload an approval request (only for an id that never held a machine token)",
	"POST " + cockpitapi.RouteApprovals + "/{id}" + cockpitapi.ApprovalsStatusSuffix: "machine status: the admin token is refused in the handler",
	"POST " + cockpitapi.RouteApprovalEnrolments:                                     "enrol: the admin token is refused in the handler",
	"POST " + cockpitapi.RouteSession:                                                "session: sign in (Optional tier; the login secret, not the admin token)",
	"DELETE " + cockpitapi.RouteSession:                                              "session: sign out (Optional tier)",

	"POST /v1/bus/claim":             "bus: claim a message",
	"POST /v1/bus/complete":          "bus: complete a message",
	"POST /v1/bus/messages":          "bus: push messages",
	"POST /v1/bus/read":              "bus: mark read",
	"POST /v1/bus/release":           "bus: release a claim",
	"POST /v1/fleet/nodes":           "nodes: push an inventory (adds or replaces; never removes)",
	"POST /v1/memory":                "memory: push entries",
	"POST /v1/rooms/brief":           "rooms: seat action",
	"POST /v1/rooms/busy":            "rooms: seat action",
	"POST /v1/rooms/join":            "rooms: seat action",
	"POST /v1/rooms/leave":           "rooms: seat action",
	"POST /v1/rooms/owner/{action}":  "rooms: the owner actions of owner.go; they touch rooms tables only (seats are room seats, not machines)",
	"POST /v1/rooms/pass":            "rooms: seat action",
	"POST /v1/rooms/pin":             "rooms: seat action",
	"POST /v1/rooms/post":            "rooms: seat action",
	"POST /v1/rooms/react":           "rooms: seat action",
	"POST /v1/rooms/read":            "rooms: seat action",
	"POST /v1/rooms/relay/claim":     "rooms: relay",
	"POST /v1/rooms/relay/done":      "rooms: relay",
	"POST /v1/rooms/relay/started":   "rooms: relay",
	"POST /v1/rooms/request":         "rooms: seat request",
	"POST /v1/rooms/request/confirm": "rooms: seat request",
	"POST /v1/rooms/seats/accept":    "rooms: redeem a room invite",
	"POST /v1/rooms/seats/invites":   "rooms: list a seat's room invites",
	"POST /v1/rooms/seats/take":      "rooms: take a room seat",
	"POST /v1/rooms/wait":            "rooms: wait for a turn",
}

// TestAdminTokenCannotManageMachinesOverHTTP builds the full router with every
// lane on and lists the state-changing routes the admin token's tier admits.
// The list must equal adminWrites, whose entries were each read against A11.
func TestAdminTokenCannotManageMachinesOverHTTP(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: dir, PublicOrigin: "http://127.0.0.1:8740",
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime, Approvals: true}
	st, sess := stream.New(), session.New(cfg)
	feats := features(cfg, st, sess)
	db, err := openStore(context.Background(), dir, feats, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sess.Open(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	deps := newDeps(cfg, quiet, db, auth.Chain{}, st, sess)
	base, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	deps.BaseContext = base
	rt := httpapi.NewRouter(auth.Chain{}, quiet)
	for _, f := range feats {
		if f.Register != nil {
			f.Register(rt, deps)
		}
	}
	admin := auth.Principal{Kind: auth.KindAdmin}
	var got []string
	for pattern, tier := range rt.Tiers() {
		method, _, _ := strings.Cut(pattern, " ")
		if method == http.MethodGet || method == http.MethodHead {
			continue
		}
		if admin.SatisfiesRequest(tier, method) {
			got = append(got, pattern)
		}
	}
	sort.Strings(got)
	var want []string
	for p := range adminWrites {
		want = append(want, p)
	}
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("state-changing routes the admin token may call:\n%s\nwant (each read against ADR-0008 A11):\n%s",
			strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, p := range got {
		low := strings.ToLower(p)
		for _, word := range []string{"token", "/nodes/", "forget", "revoke"} {
			if strings.Contains(low, word) {
				t.Errorf("admin-tier write %q names %q", p, word)
			}
		}
	}
}

// TestMachineTokensAndNodeRemovalAreHostOnly: the statements that issue or
// revoke a machine token, and the one that removes a machine's inventory,
// live in one file each, and the functions that run them are called only
// from the ops-cockpit command (the host), never from a lane under internal/.
func TestMachineTokensAndNodeRemovalAreHostOnly(t *testing.T) {
	statements := map[string]string{
		"INSERT INTO session_machine_tokens":           "session/tokens.go",
		"UPDATE session_machine_tokens SET revoked_at": "session/tokens.go",
		"DELETE FROM nodes_inventory":                  "nodes/store.go",
	}
	callers := []string{"tokens.Issue(", "store.RevokeAll(", "store.Revoke(", "nodes.Forget(", ".Issue(ctx", ".RevokeAll(ctx"}
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n == "node_modules" || n == "web" || n == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(strings.TrimPrefix(path, root+string(filepath.Separator)))
		for stmt, home := range statements {
			if strings.Contains(string(b), stmt) && rel != "internal/"+home {
				t.Errorf("%s runs %q; only internal/%s may", rel, stmt, home)
			}
		}
		if strings.HasPrefix(rel, "internal/") {
			for _, c := range callers {
				if strings.Contains(string(b), c) {
					t.Errorf("%s calls %q; only cmd/ may", rel, c)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
