package approvals

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The tests of contract 1.10's two upload fields, rp_id and credential_ids:
// required on every upload and checked by the contract's Validate, stored and
// returned as sent, in the order sent, part of retry equality, and compared
// with nothing.

// TestHintsAreRequiredAndCheckedByTheContract: each bad or missing value is
// 400 and stores nothing, for a machine's own upload and for the admin's; the
// values at their limits are stored.
func TestHintsAreRequiredAndCheckedByTheContract(t *testing.T) {
	e := newEnv(t)
	ids := func(n, size int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = randB64(t, size)
		}
		return out
	}
	twin := randB64(t, 16)
	for _, c := range []struct {
		name string
		edit func(up *cockpitapi.ApprovalUpload)
		drop string // a key taken out of the body instead
	}{
		{name: "no rp_id", drop: "rp_id"},
		{name: "an empty rp_id", edit: func(up *cockpitapi.ApprovalUpload) { up.RPID = "" }},
		{name: "an rp_id one byte over", edit: func(up *cockpitapi.ApprovalUpload) {
			up.RPID = strings.Repeat("a", cockpitapi.ApprovalMaxRPIDBytes+1)
		}},
		{name: "an rp_id with a capital", edit: func(up *cockpitapi.ApprovalUpload) { up.RPID = "Cockpit.example.com" }},
		{name: "an rp_id with a port", edit: func(up *cockpitapi.ApprovalUpload) { up.RPID = "cockpit.example.com:443" }},
		{name: "an rp_id with an underscore", edit: func(up *cockpitapi.ApprovalUpload) { up.RPID = "a_b.example.com" }},
		{name: "no credential_ids", drop: "credential_ids"},
		{name: "credential_ids null", edit: func(up *cockpitapi.ApprovalUpload) { up.CredentialIDs = nil }},
		{name: "credential_ids empty", edit: func(up *cockpitapi.ApprovalUpload) { up.CredentialIDs = []string{} }},
		{name: "one entry too many", edit: func(up *cockpitapi.ApprovalUpload) {
			up.CredentialIDs = ids(cockpitapi.ApprovalMaxCredentialIDs+1, 16)
		}},
		{name: "an empty entry", edit: func(up *cockpitapi.ApprovalUpload) { up.CredentialIDs = []string{randB64(t, 16), ""} }},
		{name: "a padded entry", edit: func(up *cockpitapi.ApprovalUpload) { up.CredentialIDs = []string{randB64(t, 16) + "=="} }},
		{name: "a standard base64 entry", edit: func(up *cockpitapi.ApprovalUpload) { up.CredentialIDs = []string{"ab+/"} }},
		{name: "an entry one byte over", edit: func(up *cockpitapi.ApprovalUpload) {
			up.CredentialIDs = []string{randB64(t, cockpitapi.ApprovalMaxCredentialIDBytes+1)}
		}},
		{name: "two equal entries", edit: func(up *cockpitapi.ApprovalUpload) { up.CredentialIDs = []string{twin, randB64(t, 8), twin} }},
	} {
		for _, u := range []struct{ who, tok, machine string }{{"machine", tokM1, "m1"}, {"admin", tokAdmin, "m9"}} {
			up := e.upload(u.machine, time.Minute)
			if c.edit != nil {
				c.edit(&up)
			}
			body := mustJSON(t, up)
			if c.drop != "" {
				var doc map[string]any
				_ = json.Unmarshal([]byte(body), &doc)
				delete(doc, c.drop)
				body = mustJSON(t, doc)
			}
			before := e.snapshot()
			if w := e.do("POST", cockpitapi.RouteApprovals, u.tok, body); w.Code != http.StatusBadRequest {
				t.Errorf("%s, by %s: %d %s, want 400", c.name, u.who, w.Code, w.Body.String())
			}
			if e.snapshot() != before {
				t.Errorf("%s, by %s: the store changed", c.name, u.who)
			}
		}
	}
	for _, u := range []struct{ who, tok, machine string }{{"machine", tokM1, "m1"}, {"admin", tokAdmin, "m9"}} {
		up := e.upload(u.machine, time.Minute)
		up.RPID = strings.Repeat("a", cockpitapi.ApprovalMaxRPIDBytes)
		up.CredentialIDs = append(ids(cockpitapi.ApprovalMaxCredentialIDs-1, cockpitapi.ApprovalMaxCredentialIDBytes), randB64(t, 1))
		w := e.do("POST", cockpitapi.RouteApprovals, u.tok, up)
		e.want(w, http.StatusCreated, "the values at their limits, by "+u.who)
		if got := decode[cockpitapi.Approval](t, w); got.RPID != up.RPID || !slices.Equal(got.CredentialIDs, up.CredentialIDs) {
			t.Errorf("by %s: stored rp_id %q and %d ids", u.who, got.RPID, len(got.CredentialIDs))
		}
	}
}

// TestHintsReadBackAsSentInOrder: the upload's reply, the single read and the
// list return rp_id and credential_ids exactly as sent, the ids in the order
// sent (not sorted); an assertion naming a credential outside the list is
// still stored.
func TestHintsReadBackAsSentInOrder(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	// "_w" is one byte (0xFF), fixed: a random byte could equal "zw" (0xCF) or "AA" (0x00).
	up.CredentialIDs = []string{"zw", randB64(t, 64), "AA", "mm-_", "_w"}
	check := func(what string, got cockpitapi.Approval) {
		t.Helper()
		if got.RPID != up.RPID || !slices.Equal(got.CredentialIDs, up.CredentialIDs) {
			t.Errorf("%s: rp_id %q, credential_ids %q; sent %q, %q", what, got.RPID, got.CredentialIDs, up.RPID, up.CredentialIDs)
		}
	}
	w := e.do("POST", cockpitapi.RouteApprovals, tokM1, up)
	e.want(w, http.StatusCreated, "upload")
	check("the upload's reply", decode[cockpitapi.Approval](t, w))
	w = e.do("GET", path(up.RequestID, ""), tokRead, nil)
	e.want(w, http.StatusOK, "GET")
	check("GET", decode[cockpitapi.Approval](t, w))
	w = e.do("GET", cockpitapi.RouteApprovals, tokRead, nil)
	e.want(w, http.StatusOK, "list")
	list := decode[cockpitapi.ApprovalListResponse](t, w).Approvals
	if len(list) != 1 {
		t.Fatalf("the list holds %d", len(list))
	}
	check("the list", list[0])

	as := e.assertion() // its credential id is in no list
	if slices.Contains(up.CredentialIDs, as.CredentialID) {
		t.Fatal("the assertion's credential is in the list")
	}
	w = e.do("POST", path(up.RequestID, cockpitapi.ApprovalsApproveSuffix), person, as)
	e.want(w, http.StatusOK, "an approve naming a credential outside the list")
	got := decode[cockpitapi.Approval](t, w)
	if got.State != cockpitapi.ApprovalStateApproved || got.Assertion == nil || got.Assertion.CredentialID != as.CredentialID {
		t.Fatalf("approved %+v", got)
	}
	check("after the approve", got)
}

// TestHintsArePartOfRetryEquality: an equal retry is 200; another rp_id, the
// ids in another order, one id fewer or one more under the held request id is
// 409, and the stored request is unchanged.
func TestHintsArePartOfRetryEquality(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	up.CredentialIDs = []string{randB64(t, 16), randB64(t, 16), randB64(t, 16)}
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusOK, "an equal retry")
	before := e.snapshot()
	ids := up.CredentialIDs
	for _, c := range []struct {
		name string
		edit func(o *cockpitapi.ApprovalUpload)
	}{
		{"another rp_id", func(o *cockpitapi.ApprovalUpload) { o.RPID = "other.example.com" }},
		{"the ids in another order", func(o *cockpitapi.ApprovalUpload) { o.CredentialIDs = []string{ids[1], ids[0], ids[2]} }},
		{"one id fewer", func(o *cockpitapi.ApprovalUpload) { o.CredentialIDs = ids[:2] }},
		{"one id more", func(o *cockpitapi.ApprovalUpload) { o.CredentialIDs = append(slices.Clone(ids), randB64(t, 16)) }},
		{"one id changed", func(o *cockpitapi.ApprovalUpload) { o.CredentialIDs = []string{ids[0], randB64(t, 16), ids[2]} }},
	} {
		other := up
		c.edit(&other)
		if w := e.do("POST", cockpitapi.RouteApprovals, tokM1, other); w.Code != http.StatusConflict {
			t.Errorf("%s: %d %s, want 409", c.name, w.Code, w.Body.String())
		}
		if e.snapshot() != before {
			t.Errorf("%s: the store changed", c.name)
		}
	}
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusOK, "the equal retry still")
}

// TestHintsMigrationKeepsAnOlderRequest: a database at the lane's first
// migration (what the server wrote before contract 1.10) with a stored
// request opens with every migration; the request keeps its data and reads
// with rp_id "" and credential_ids [] (never null); a second open changes
// nothing.
func TestHintsMigrationKeepsAnOlderRequest(t *testing.T) {
	dir := t.TempDir()
	first := fstest.MapFS{}
	name := "0001_approvals_tables.sql"
	sql, err := fs.ReadFile(migrationsFS(), name)
	if err != nil {
		t.Fatal(err)
	}
	first[name] = &fstest.MapFile{Data: sql}
	old := storetest.Open(t, dir, store.MigrationSet{Owner: "approvals", FS: first})
	at := time.Date(2026, 12, 20, 11, 59, 0, 0, time.UTC)
	id, challenge := randHex(t, 16), randB64(t, cockpitapi.ApprovalChallengeBytes)
	if _, err := old.Unguarded().Exec(`INSERT INTO approvals_requests (request_id, machine_id, uploader, approval_code,
		challenge, command_digest, command_text, created_at, expires_at, folder, harness, repo_name, rules, session_hint,
		received_at, received_ns, pending_until_ns, state) VALUES (?, 'm1', 'machine', 'abcd1234', ?, ?, 'git push --force',
		?, ?, 'sub', 'claude', 'repo', '[{"rule_id":"git-force-push","words":"force push"}]', 'abcd1234', ?, ?, ?, 'pending')`,
		id, challenge, randHex(t, 32), at.Format(time.RFC3339), at.Add(10*time.Minute).Format(time.RFC3339),
		stamp(at), at.UnixNano(), at.Add(10*time.Minute).UnixNano()); err != nil {
		t.Fatal(err)
	}
	versions, err := store.Versions(t.Context(), old)
	if err != nil || versions["approvals"] != 1 {
		t.Fatalf("the old database: %v, %v", versions, err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	for pass := 1; pass <= 2; pass++ {
		e := newEnvAt(t, dir)
		if v, err := store.Versions(t.Context(), e.db); err != nil || v["approvals"] != 2 {
			t.Fatalf("pass %d: versions %v, %v", pass, v, err)
		}
		for _, r := range []struct{ what, route string }{{"GET", path(id, "")}, {"the list", cockpitapi.RouteApprovals}} {
			w := e.do("GET", r.route, tokRead, nil)
			e.want(w, http.StatusOK, r.what)
			if !strings.Contains(w.Body.String(), `"rp_id":""`) || !strings.Contains(w.Body.String(), `"credential_ids":[]`) {
				t.Errorf("pass %d, %s: %s", pass, r.what, w.Body.String())
			}
		}
		got := decode[cockpitapi.Approval](t, e.do("GET", path(id, ""), tokRead, nil))
		if got.RequestID != id || got.Challenge != challenge || got.CommandText != "git push --force" ||
			got.State != cockpitapi.ApprovalStatePending || got.ReceivedAt != stamp(at) || got.CredentialIDs == nil {
			t.Errorf("pass %d: the older request reads %+v", pass, got)
		}
		// A 1.10 retry under its id differs from it, so it is 409.
		retry := e.upload("m1", 5*time.Minute)
		retry.RequestID = id
		e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, retry), http.StatusConflict, "a 1.10 upload under the older id")
		if err := e.db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
