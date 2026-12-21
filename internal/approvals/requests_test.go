package approvals

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestUploadIsStoredAsSentAndRetried: 201 with the request exactly as sent,
// pending, the uploader from the credential (an "uploader" key in the body is
// ignored); an equal retry is 200 and changes nothing; the same id with a
// different body is 409; a GET returns it byte for byte.
func TestUploadIsStoredAsSentAndRetried(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	w := e.do("POST", cockpitapi.RouteApprovals, tokM1, withUploader(t, up, "admin"))
	e.want(w, http.StatusCreated, "upload")
	got := decode[cockpitapi.Approval](t, w)
	if got.ApprovalUpload.CommandText != up.CommandText || got.Challenge != up.Challenge || got.RequestID != up.RequestID ||
		got.State != cockpitapi.ApprovalStatePending || got.Uploader != cockpitapi.ApprovalUploaderMachine ||
		got.ReceivedAt == "" || got.DecidedAt != "" || got.MachineStatus == nil || len(got.MachineStatus) != 0 {
		t.Fatalf("stored %+v", got)
	}
	if !slices.Equal(e.wakes.take(), []string{"approvals:" + up.RequestID}) {
		t.Fatal("a stored upload did not publish exactly one approvals event with its id")
	}
	w = e.do("POST", cockpitapi.RouteApprovals, tokM1, withUploader(t, up, "admin"))
	e.want(w, http.StatusOK, "an equal retry")
	if r := decode[cockpitapi.Approval](t, w); r.ReceivedAt != got.ReceivedAt || r.Uploader != cockpitapi.ApprovalUploaderMachine {
		t.Fatalf("a retry changed the record: %+v", r)
	}
	other := up
	other.CommandText = "git push --force origin main"
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, other), http.StatusConflict, "same id, other body")
	if ev := e.wakes.take(); len(ev) != 0 {
		t.Fatalf("a retry or a refusal published %v", ev)
	}
	w = e.do("GET", path(up.RequestID, ""), tokRead, nil)
	e.want(w, http.StatusOK, "GET")
	if r := decode[cockpitapi.Approval](t, w); r.ApprovalUpload.CommandText != up.CommandText || !slices.Equal(r.Rules, up.Rules) {
		t.Fatalf("GET %+v", r)
	}
	e.want(e.do("GET", path(randHex(t, 16), ""), tokRead, nil), http.StatusNotFound, "GET an unknown id")
}

func withUploader(t *testing.T, up cockpitapi.ApprovalUpload, uploader string) string {
	t.Helper()
	raw := mustJSON(t, up)
	return strings.TrimSuffix(raw, "}") + `,"uploader":"` + uploader + `"}`
}

// TestUploadChecksInTheRoutesOrder: tier, body, binding, shape, state.
func TestUploadChecksInTheRoutesOrder(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m2", time.Minute)
	bad := up
	bad.CommandText = "line\nbreak"
	noID := up
	noID.MachineID = "" // the shared token has no id of its own to match an empty one
	for _, c := range []struct {
		name, cred string
		body       any
		want       int
	}{
		{"no credential", "", up, http.StatusUnauthorized},
		{"an unknown token", "nobody", up, http.StatusUnauthorized},
		{"the read token", tokRead, up, http.StatusForbidden},
		{"a session alone", person, up, http.StatusForbidden},
		{"not a JSON object, before the binding", tokM1, `[]`, http.StatusBadRequest},
		{"null is not an object", tokM1, `null`, http.StatusBadRequest},
		{"another machine's id, with a bad document: the binding first", tokM1, bad, http.StatusForbidden},
		{"the shared machine token: bound to no machine", tokShared, up, http.StatusForbidden},
		{"the shared machine token, an empty machine_id: the binding, not the shape", tokShared, noID, http.StatusForbidden},
		{"admin for an id that holds a token", tokAdmin, up, http.StatusForbidden},
		{"its own id, a bad document", tokM2, bad, http.StatusBadRequest},
	} {
		if w := e.do("POST", cockpitapi.RouteApprovals, c.cred, c.body); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body.String(), c.want)
		}
	}
	e.want(e.do("GET", path(up.RequestID, ""), tokRead, nil), http.StatusNotFound, "nothing of the refused uploads was stored")

	// The admin token passes the binding for an id with no token, so a
	// malformed id is then the shape's 400; a store that cannot say whether an
	// id holds a token counts it as holding one.
	malformed := e.upload("..", time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, malformed), http.StatusBadRequest, "admin, a malformed id")
	free := e.upload("m9", time.Minute)
	e.hold.fail = true
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, free), http.StatusForbidden, "admin when the token table cannot be read")
	e.hold.fail = false
	w := e.do("POST", cockpitapi.RouteApprovals, tokAdmin, withUploader(t, free, "machine"))
	e.want(w, http.StatusCreated, "admin for an id with no token")
	if got := decode[cockpitapi.Approval](t, w); got.Uploader != cockpitapi.ApprovalUploaderAdmin {
		t.Fatalf("uploader %q, want admin (from the credential, not the body)", got.Uploader)
	}

	// Ids are compared byte for byte: "M1" is not m1.
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, e.upload("M1", time.Minute)), http.StatusForbidden, "M1 with m1's token")

	// An expires_at more than 900 s after the server's clock is 400.
	far := e.upload("m1", time.Duration(cockpitapi.ApprovalMaxTTLSeconds)*time.Second)
	far.CreatedAt = e.clock.Now().Add(time.Second).Format(time.RFC3339)
	far.ExpiresAt = e.clock.Now().Add(time.Duration(cockpitapi.ApprovalMaxTTLSeconds+1) * time.Second).Format(time.RFC3339)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, far), http.StatusBadRequest, "expires_at 901 s after the server's clock")
	edge := e.upload("m1", time.Duration(cockpitapi.ApprovalMaxTTLSeconds)*time.Second)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, edge), http.StatusCreated, "expires_at exactly 900 s after the server's clock")
}

// TestOneChallengeIsNeverOnTwoRequests: another request id, of any machine,
// with a held challenge is 409.
func TestOneChallengeIsNeverOnTwoRequests(t *testing.T) {
	e := newEnv(t)
	a := e.upload("m1", time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, a), http.StatusCreated, "first")
	b := e.upload("m2", time.Minute)
	b.Challenge = a.Challenge
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM2, b), http.StatusConflict, "another machine, the same challenge")
}

// TestLimitsCountEachUploaderApart: admin uploads for an id with no token use
// up the admin's pending slots and hourly count for that id, never the
// machine's own, even once the id gets its token; and the machine's limits
// hold for its own uploads.
func TestLimitsCountEachUploaderApart(t *testing.T) {
	e := newEnv(t)
	// Pending: three admin uploads for m9, the fourth is 409.
	for i := 0; i < cockpitapi.ApprovalMaxPendingPerMachine; i++ {
		e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, e.upload("m9", 10*time.Minute)), http.StatusCreated, "admin pending "+strconv.Itoa(i))
	}
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, e.upload("m9", 10*time.Minute)), http.StatusConflict, "a fourth admin pending")
	// m9 gets its token: the admin token is refused, and m9's own uploads
	// have all three slots.
	e.hold.issue("m9")
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, e.upload("m9", 10*time.Minute)), http.StatusForbidden, "admin once m9 holds a token")
	for i := 0; i < cockpitapi.ApprovalMaxPendingPerMachine; i++ {
		e.want(e.do("POST", cockpitapi.RouteApprovals, "mach:m9", e.upload("m9", 10*time.Minute)), http.StatusCreated, "m9 pending "+strconv.Itoa(i))
	}
	e.want(e.do("POST", cockpitapi.RouteApprovals, "mach:m9", e.upload("m9", 10*time.Minute)), http.StatusConflict, "a fourth m9 pending")

	// Hourly: ten admin uploads for m8 in one hour (each expires before the
	// next, so the pending limit is not reached), the eleventh is 429 with the
	// seconds until the oldest is an hour old.
	start := e.clock.Now()
	for i := 0; i < cockpitapi.ApprovalMaxPerHour; i++ {
		e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, e.upload("m8", time.Second)), http.StatusCreated, "admin hourly "+strconv.Itoa(i))
		e.clock.Advance(2 * time.Second)
	}
	w := e.do("POST", cockpitapi.RouteApprovals, tokAdmin, e.upload("m8", time.Second))
	e.want(w, http.StatusTooManyRequests, "an eleventh admin upload in the hour")
	wantRA := strconv.Itoa(int(start.Add(time.Hour).Sub(e.clock.Now()).Seconds()))
	if got := w.Header().Get("Retry-After"); got != wantRA {
		t.Fatalf("Retry-After %q, want %q", got, wantRA)
	}
	e.hold.issue("m8")
	e.want(e.do("POST", cockpitapi.RouteApprovals, "mach:m8", e.upload("m8", time.Second)), http.StatusCreated, "m8's own first upload of the hour")
	for i := 1; i < cockpitapi.ApprovalMaxPerHour; i++ {
		e.clock.Advance(2 * time.Second)
		e.want(e.do("POST", cockpitapi.RouteApprovals, "mach:m8", e.upload("m8", time.Second)), http.StatusCreated, "m8 hourly "+strconv.Itoa(i))
	}
	e.clock.Advance(2 * time.Second)
	e.want(e.do("POST", cockpitapi.RouteApprovals, "mach:m8", e.upload("m8", time.Second)), http.StatusTooManyRequests, "m8's eleventh")
	// An hour after the first admin upload, the admin count frees one slot
	// (the token is held now, so the admin is refused anyway: 403, not 429).
	e.clock.Advance(time.Hour)
	e.want(e.do("POST", cockpitapi.RouteApprovals, "mach:m8", e.upload("m8", time.Second)), http.StatusCreated, "m8 an hour later")
}

// TestTheTimeRule: a pending request reads expired at its expires_at by the
// server's clock, with decided_at that time; nothing then moves it to a
// decision, a machine's expired is a same-state retry and its denied a 409.
// No event is published for the expiry.
func TestTheTimeRule(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	e.wakes.take()
	e.clock.Advance(time.Minute - time.Nanosecond)
	if a := decode[cockpitapi.Approval](t, e.do("GET", path(up.RequestID, ""), tokRead, nil)); a.State != cockpitapi.ApprovalStatePending {
		t.Fatalf("a nanosecond before expires_at: %s", a.State)
	}
	e.clock.Advance(time.Nanosecond)
	a := decode[cockpitapi.Approval](t, e.do("GET", path(up.RequestID, ""), tokRead, nil))
	if a.State != cockpitapi.ApprovalStateExpired || a.DecidedAt != up.ExpiresAt {
		t.Fatalf("at expires_at: state %s decided_at %q, want expired at %q", a.State, a.DecidedAt, up.ExpiresAt)
	}
	list := decode[cockpitapi.ApprovalListResponse](t, e.do("GET", cockpitapi.RouteApprovals+"?state=pending", tokRead, nil))
	if len(list.Approvals) != 0 {
		t.Fatalf("an expired request is listed as pending")
	}
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsApproveSuffix), person, e.assertion()), http.StatusConflict, "approve after expiry")
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsDenySuffix), person, "{}"), http.StatusConflict, "deny after expiry")
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsStatusSuffix), tokM1, status("denied", "")), http.StatusConflict, "machine denied after expiry")
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsStatusSuffix), tokM1, status("expired", "")), http.StatusNoContent, "machine expired: same state")
	if ev := e.wakes.take(); len(ev) != 0 {
		t.Fatalf("an expiry by time published %v", ev)
	}
	// An upload already past its expires_at is stored, and reads expired.
	late := e.upload("m1", time.Second)
	late.CreatedAt = e.clock.Now().Add(-2 * time.Second).Format(time.RFC3339)
	late.ExpiresAt = e.clock.Now().Format(time.RFC3339)
	w := e.do("POST", cockpitapi.RouteApprovals, tokM1, late)
	e.want(w, http.StatusCreated, "an upload already expired")
	if a := decode[cockpitapi.Approval](t, w); a.State != cockpitapi.ApprovalStateExpired {
		t.Fatalf("an upload already expired reads %s", a.State)
	}
}

// TestLifeEndIsTheEarlierTime is the read rule itself: the end of a pending
// life is the earlier of expires_at and received_at plus the maximum. (On
// arrival this server refuses an expires_at more than the maximum after its
// clock, so through the routes the second time is never the earlier one; the
// rule is kept and held here.)
func TestLifeEndIsTheEarlierTime(t *testing.T) {
	received := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		expires string
		want    time.Time
	}{
		{"2026-12-20T12:05:00Z", received.Add(5 * time.Minute)},
		{"2026-12-20T12:15:00Z", received.Add(15 * time.Minute)},
		{"2026-12-20T12:40:00Z", received.Add(time.Duration(cockpitapi.ApprovalMaxTTLSeconds) * time.Second)},
		{"2026-12-20T12:00:00.25Z", received.Add(250 * time.Millisecond)},
	} {
		if got := lifeEnd(c.expires, received, cockpitapi.ApprovalMaxTTLSeconds); !got.Equal(c.want) {
			t.Errorf("lifeEnd(%s) = %v, want %v", c.expires, got, c.want)
		}
	}
	q := request{state: cockpitapi.ApprovalStatePending, pendingUntilNs: received.Add(time.Duration(cockpitapi.ApprovalMaxTTLSeconds) * time.Second).UnixNano()}
	if st, at := q.readState(received.Add(time.Duration(cockpitapi.ApprovalMaxTTLSeconds) * time.Second)); st != cockpitapi.ApprovalStateExpired || at != "2026-12-20T12:15:00Z" {
		t.Fatalf("at received_at + max: %s %q", st, at)
	}
}

func status(state, check string) cockpitapi.ApprovalStatus {
	return cockpitapi.ApprovalStatus{At: "2026-12-20T12:00:01Z", Check: check, State: state}
}

// TestDecisionsArePersonOnlyAndTheFirstWins: every bearer is refused on
// approve and deny (the admin token too); a person's approve stores the
// assertion exactly as sent and publishes; deny after approve and approve
// after deny are 409.
func TestDecisionsArePersonOnlyAndTheFirstWins(t *testing.T) {
	e := newEnv(t)
	a, b := e.upload("m1", 5*time.Minute), e.upload("m1", 5*time.Minute)
	for _, up := range []cockpitapi.ApprovalUpload{a, b} {
		e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	}
	e.wakes.take()
	as := e.assertion()
	for _, suffix := range []string{cockpitapi.ApprovalsApproveSuffix, cockpitapi.ApprovalsDenySuffix} {
		for _, c := range []struct {
			cred string
			want int
		}{{"", 401}, {"nobody", 401}, {tokRead, 403}, {tokShared, 403}, {tokM1, 403}, {tokAdmin, 403}} {
			if w := e.do("POST", path(a.RequestID, suffix), c.cred, as); w.Code != c.want {
				t.Errorf("%s with %q: %d, want %d", suffix, c.cred, w.Code, c.want)
			}
		}
	}
	e.want(e.do("POST", path(randHex(t, 16), cockpitapi.ApprovalsApproveSuffix), person, as), http.StatusNotFound, "approve an unknown id")
	e.want(e.do("POST", path(a.RequestID, cockpitapi.ApprovalsApproveSuffix), person, `{"credential_id":"!"}`), http.StatusBadRequest, "approve a bad assertion")
	w := e.do("POST", path(a.RequestID, cockpitapi.ApprovalsApproveSuffix), person, as)
	e.want(w, http.StatusOK, "approve")
	got := decode[cockpitapi.Approval](t, w)
	if got.State != cockpitapi.ApprovalStateApproved || got.Assertion == nil || *got.Assertion != as || got.DecidedAt == "" {
		t.Fatalf("approved %+v", got)
	}
	e.want(e.do("POST", path(a.RequestID, cockpitapi.ApprovalsDenySuffix), person, "{}"), http.StatusConflict, "deny after approve")
	e.want(e.do("POST", path(a.RequestID, cockpitapi.ApprovalsApproveSuffix), person, as), http.StatusConflict, "approve again")
	w = e.do("POST", path(b.RequestID, cockpitapi.ApprovalsDenySuffix), person, `{"reason":"not now"}`)
	e.want(w, http.StatusOK, "deny")
	if d := decode[cockpitapi.Approval](t, w); d.State != cockpitapi.ApprovalStateDenied || d.Reason != "not now" || d.Assertion != nil {
		t.Fatalf("denied %+v", d)
	}
	e.want(e.do("POST", path(b.RequestID, cockpitapi.ApprovalsApproveSuffix), person, as), http.StatusConflict, "approve after deny")
	if ev := e.wakes.take(); !slices.Equal(ev, []string{"approvals:" + a.RequestID, "approvals:" + b.RequestID}) {
		t.Fatalf("events %v, want one for the approve and one for the deny", ev)
	}
}

// TestTwoApprovesRacing: two approves of one pending request that arrive
// together: exactly one is 200, the other 409, and the stored assertion is
// the winner's.
func TestTwoApprovesRacing(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	release := storetest.HoldGate(t, e.db) // both reach the gate before either writes
	as := []cockpitapi.ApprovalAssertion{e.assertion(), e.assertion()}
	codes := make([]int, 2)
	bodies := make([]string, 2)
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := e.do("POST", path(up.RequestID, cockpitapi.ApprovalsApproveSuffix), person, as[i])
			codes[i], bodies[i] = w.Code, w.Body.String()
		}()
	}
	time.Sleep(100 * time.Millisecond)
	release()
	wg.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{http.StatusOK, http.StatusConflict}) {
		t.Fatalf("racing approves answered %v (%v), want one 200 and one 409", codes, bodies)
	}
	got := decode[cockpitapi.Approval](t, e.do("GET", path(up.RequestID, ""), tokRead, nil))
	if got.Assertion == nil || (*got.Assertion != as[0] && *got.Assertion != as[1]) {
		t.Fatalf("stored assertion %+v is neither sent one", got.Assertion)
	}
}

// TestStatusIsTheMachinesOwnAndFollowsTheMoves: order (admin 403, 404,
// another machine 403, body 400), then the move table, a same-state retry 204
// that publishes nothing, and the first rejection's check standing.
func TestStatusIsTheMachinesOwnAndFollowsTheMoves(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	st := path(up.RequestID, cockpitapi.ApprovalsStatusSuffix)
	e.want(e.do("POST", st, tokAdmin, status("applied", "")), http.StatusForbidden, "admin")
	e.want(e.do("POST", path(randHex(t, 16), cockpitapi.ApprovalsStatusSuffix), tokAdmin, "not json"), http.StatusForbidden, "admin, an unknown id: the tier step before the 404")
	e.want(e.do("POST", st, tokRead, status("applied", "")), http.StatusForbidden, "read")
	e.want(e.do("POST", st, person, status("applied", "")), http.StatusForbidden, "a session")
	e.want(e.do("POST", path(randHex(t, 16), cockpitapi.ApprovalsStatusSuffix), tokM2, "not json"), http.StatusNotFound, "unknown id, before the body")
	e.want(e.do("POST", st, tokM2, "not json"), http.StatusForbidden, "another machine, before the body")
	e.want(e.do("POST", st, tokShared, status("applied", "")), http.StatusForbidden, "the shared machine token")
	e.want(e.do("POST", st, tokM1, status("bogus", "")), http.StatusBadRequest, "a bad state")
	e.want(e.do("POST", st, tokM1, status("rejected", "")), http.StatusBadRequest, "rejected without a check")
	e.want(e.do("POST", st, tokM1, status("applied", "")), http.StatusConflict, "pending to applied")
	e.wakes.take()
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsApproveSuffix), person, e.assertion()), http.StatusOK, "approve")
	e.wakes.take()
	e.want(e.do("POST", st, tokM1, status("rejected", "V5")), http.StatusNoContent, "approved to rejected")
	e.want(e.do("POST", st, tokM1, status("rejected", "V3")), http.StatusNoContent, "rejected again, another check")
	e.want(e.do("POST", st, tokM1, status("applied", "")), http.StatusConflict, "rejected is final")
	if ev := e.wakes.take(); !slices.Equal(ev, []string{"approvals:" + up.RequestID}) {
		t.Fatalf("events %v, want one, for the move only", ev)
	}
	a := decode[cockpitapi.Approval](t, e.do("GET", path(up.RequestID, ""), tokRead, nil))
	if a.State != cockpitapi.ApprovalStateRejected || len(a.MachineStatus) != 1 || a.MachineStatus[0].Check != "V5" {
		t.Fatalf("after the statuses: %+v", a)
	}

	// approved, applied, consumed; then nothing moves.
	b := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, b), http.StatusCreated, "upload b")
	e.want(e.do("POST", path(b.RequestID, cockpitapi.ApprovalsApproveSuffix), person, e.assertion()), http.StatusOK, "approve b")
	sb := path(b.RequestID, cockpitapi.ApprovalsStatusSuffix)
	for _, s := range []struct {
		state string
		want  int
	}{{"applied", 204}, {"applied", 204}, {"consumed", 204}, {"expired", 409}, {"denied", 409}} {
		e.want(e.do("POST", sb, tokM1, status(s.state, "")), s.want, "b to "+s.state)
	}
	got := decode[cockpitapi.Approval](t, e.do("GET", path(b.RequestID, ""), tokRead, nil))
	if got.State != cockpitapi.ApprovalStateConsumed || len(got.MachineStatus) != 2 {
		t.Fatalf("b: %+v", got)
	}
	// The machine's own refusal: pending to denied, with no reason, decided.
	c := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, c), http.StatusCreated, "upload c")
	e.want(e.do("POST", path(c.RequestID, cockpitapi.ApprovalsStatusSuffix), tokM1, status("denied", "")), http.StatusNoContent, "machine denied")
	if got := decode[cockpitapi.Approval](t, e.do("GET", path(c.RequestID, ""), tokRead, nil)); got.State != cockpitapi.ApprovalStateDenied || got.Reason != "" || got.DecidedAt == "" ||
		got.MachineStatus[len(got.MachineStatus)-1].State != cockpitapi.ApprovalStateDenied {
		t.Fatalf("c: %+v", got)
	}
}

// TestListFiltersAndLimit: the machine, state and limit filters, newest first,
// and every bad query a 400.
func TestListFiltersAndLimit(t *testing.T) {
	e := newEnv(t)
	var ids []string
	for i := 0; i < 3; i++ {
		up := e.upload("m1", 5*time.Minute)
		e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
		ids = append(ids, up.RequestID)
		e.clock.Advance(time.Second)
	}
	other := e.upload("m2", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM2, other), http.StatusCreated, "upload m2")
	e.want(e.do("POST", path(ids[0], cockpitapi.ApprovalsDenySuffix), person, "{}"), http.StatusOK, "deny the oldest")
	list := func(q string) []string {
		t.Helper()
		w := e.do("GET", cockpitapi.RouteApprovals+q, tokRead, nil)
		e.want(w, http.StatusOK, "list "+q)
		var out []string
		for _, a := range decode[cockpitapi.ApprovalListResponse](t, w).Approvals {
			out = append(out, a.RequestID)
		}
		return out
	}
	for q, want := range map[string][]string{
		"":                             {other.RequestID, ids[2], ids[1], ids[0]},
		"?state=all":                   {other.RequestID, ids[2], ids[1], ids[0]},
		"?machine_id=m1":               {ids[2], ids[1], ids[0]},
		"?machine_id=m1&state=pending": {ids[2], ids[1]},
		"?state=decided":               {ids[0]},
		"?limit=2":                     {other.RequestID, ids[2]},
		"?machine_id=M1":               nil,
	} {
		if got := list(q); !slices.Equal(got, want) {
			t.Errorf("list %q = %v, want %v", q, got, want)
		}
	}
	if w := e.do("GET", cockpitapi.RouteApprovals+"?machine_id=nobody", person, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"approvals":[]`) {
		t.Errorf("a session reads the list; an empty one is []: %d %s", w.Code, w.Body.String())
	}
	for _, q := range []string{"?limit=0", "?limit=101", "?limit=abc", "?limit=+5", "?limit=", "?limit=1&limit=2",
		"?state=open", "?state=", "?machine_id=..", "?machine_id=a%20b"} {
		if w := e.do("GET", cockpitapi.RouteApprovals+q, tokRead, nil); w.Code != http.StatusBadRequest {
			t.Errorf("list %q: %d, want 400", q, w.Code)
		}
	}
	e.want(e.do("GET", cockpitapi.RouteApprovals+"?limit=100", tokRead, nil), http.StatusOK, "limit 100")
	e.want(e.do("GET", cockpitapi.RouteApprovals, "", nil), http.StatusUnauthorized, "no credential")
}

// TestLogsCarryNoContent: a whole flow logs ids and states, never the command
// text, the repository, the folder, a label, a reason or an assertion.
func TestLogsCarryNoContent(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	as := e.assertion()
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsApproveSuffix), person, as), http.StatusOK, "approve")
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsStatusSuffix), tokM1, status("rejected", "V5")), http.StatusNoContent, "status")
	d := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, d), http.StatusCreated, "upload d")
	e.want(e.do("POST", path(d.RequestID, cockpitapi.ApprovalsDenySuffix), person, `{"reason":"reason-secret"}`), http.StatusOK, "deny")
	in := e.intent("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, in), http.StatusCreated, "enrol")
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments+"/"+in.EnrolmentID+cockpitapi.EnrolmentsCompleteSuffix, person, e.completion()), http.StatusOK, "complete")
	logs := e.logs.String()
	if !strings.Contains(logs, up.RequestID) {
		t.Fatalf("the log does not name the request id: %s", logs)
	}
	for _, secret := range []string{up.CommandText, "topic-secret", "repo-secret", "folder-secret", "label-secret", "reason-secret",
		as.ClientDataJSON, as.Signature, as.CredentialID, as.AuthenticatorData, up.Challenge, in.RegChallenge,
		"rp-secret", up.CredentialIDs[0], up.CredentialIDs[1]} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log carries %q", secret)
		}
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
