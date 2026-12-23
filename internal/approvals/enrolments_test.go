package approvals

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

func (e *env) completion() cockpitapi.EnrolmentCompletion {
	return cockpitapi.EnrolmentCompletion{
		ClientDataJSON: randB64(e.t, 100),
		CredentialID:   randB64(e.t, 16),
		Proof:          e.assertion(),
		PublicKeyAlg:   cockpitapi.ApprovalAlgES256,
		PublicKeySPKI:  randB64(e.t, 91),
	}
}

func enrolPath(id, suffix string) string {
	return cockpitapi.RouteApprovalEnrolments + "/" + id + suffix
}

// TestEnrolmentIsTheMachinesAndCompletedOnceByAPerson: create's order (admin
// 403, body 400, binding 403, shape 400), retry and conflict, one challenge
// per enrolment, the open limit; complete is person-only, stores the
// completion as sent with transports [] when absent, and is 409 the second
// time and after expiry. No enrolment publishes an event.
func TestEnrolmentIsTheMachinesAndCompletedOnceByAPerson(t *testing.T) {
	e := newEnv(t)
	in := e.intent("m1", 5*time.Minute)
	noID := in
	noID.MachineID = ""
	for _, c := range []struct {
		name, cred string
		body       any
		want       int
	}{
		{"no credential", "", in, 401},
		{"read", tokRead, in, 403},
		{"admin", tokAdmin, in, 403},
		{"admin, not an object: the tier step before the body", tokAdmin, `"x"`, 403},
		{"the shared machine token, an empty machine_id", tokShared, noID, 403},
		{"a session", person, in, 403},
		{"not an object", tokM1, `"x"`, 400},
		{"another machine", tokM2, in, 403},
		{"the shared machine token", tokShared, in, 403},
	} {
		if w := e.do("POST", cockpitapi.RouteApprovalEnrolments, c.cred, c.body); w.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body.String(), c.want)
		}
	}
	bad := in
	bad.RPID = "Cockpit.Example.com"
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, bad), http.StatusBadRequest, "a bad rp_id")
	far := in
	far.CreatedAt = e.clock.Now().Add(time.Second).Format(time.RFC3339)
	far.ExpiresAt = e.clock.Now().Add(time.Duration(cockpitapi.EnrolmentMaxTTLSeconds+1) * time.Second).Format(time.RFC3339)
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, far), http.StatusBadRequest, "expires_at 601 s ahead")

	w := e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, in)
	e.want(w, http.StatusCreated, "create")
	if got := decode[cockpitapi.Enrolment](t, w); got.EnrolmentIntent != in || got.State != cockpitapi.EnrolmentOpen || got.Completion != nil {
		t.Fatalf("created %+v", got)
	}
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, in), http.StatusOK, "an equal retry")
	other := in
	other.Label = "another"
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, other), http.StatusConflict, "same id, other body")
	reuse := e.intent("m2", 5*time.Minute)
	reuse.PopChallenge = in.RegChallenge
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM2, reuse), http.StatusConflict, "a challenge another enrolment holds")
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, e.intent("m1", 5*time.Minute)), http.StatusConflict, "a second open enrolment")

	c := e.completion()
	cp := enrolPath(in.EnrolmentID, cockpitapi.EnrolmentsCompleteSuffix)
	for _, cred := range []string{"", tokRead, tokM1, tokShared, tokAdmin} {
		want := http.StatusForbidden
		if cred == "" {
			want = http.StatusUnauthorized
		}
		if w := e.do("POST", cp, cred, c); w.Code != want {
			t.Errorf("complete with %q: %d, want %d", cred, w.Code, want)
		}
	}
	e.want(e.do("POST", enrolPath(randHex(t, 16), cockpitapi.EnrolmentsCompleteSuffix), person, c), http.StatusNotFound, "complete an unknown id")
	e.want(e.do("POST", cp, person, `{"public_key_alg":1}`), http.StatusBadRequest, "a bad completion")
	w = e.do("POST", cp, person, c)
	e.want(w, http.StatusOK, "complete")
	got := decode[cockpitapi.Enrolment](t, w)
	if got.State != cockpitapi.EnrolmentCompleted || got.CompletedAt == "" || got.Completion == nil ||
		got.Completion.Proof != c.Proof || got.Completion.PublicKeySPKI != c.PublicKeySPKI || got.Completion.Transports == nil {
		t.Fatalf("completed %+v", got)
	}
	if !strings.Contains(e.do("GET", enrolPath(in.EnrolmentID, ""), tokRead, nil).Body.String(), `"transports":[]`) {
		t.Fatal("an absent transports does not read back as []")
	}
	e.want(e.do("POST", cp, person, c), http.StatusConflict, "complete again")

	// An enrolment that ran out of time cannot be completed, and frees the
	// machine's open slot.
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM2, e.intent("m2", time.Minute)), http.StatusCreated, "m2 create")
	late := e.intent("m2", time.Minute)
	e.clock.Advance(time.Minute)
	w = e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM2, late)
	e.want(w, http.StatusCreated, "an intent already past its expires_at is stored")
	if st := decode[cockpitapi.Enrolment](t, w).State; st != cockpitapi.EnrolmentExpired {
		t.Fatalf("an intent already past reads %s, want expired", st)
	}
	e.want(e.do("POST", enrolPath(late.EnrolmentID, cockpitapi.EnrolmentsCompleteSuffix), person, e.completion()), http.StatusConflict, "complete an expired enrolment")
	late = e.intent("m2", time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM2, late), http.StatusCreated, "the slot is free after expiry")
	if ev := e.wakes.take(); len(ev) != 0 {
		t.Fatalf("enrolments published %v", ev)
	}
}

// TestTryAgainInRoundsUp: the hint's minutes are the Retry-After seconds rounded
// up, so the hint never names a wait shorter than the header's.
func TestTryAgainInRoundsUp(t *testing.T) {
	for _, c := range []struct {
		secs int
		want string
	}{{1, "try again in 1 minute"}, {60, "try again in 1 minute"}, {61, "try again in 2 minutes"}, {3590, "try again in 60 minutes"}, {3600, "try again in 60 minutes"}} {
		if got := tryAgainIn(c.secs); got != c.want {
			t.Errorf("tryAgainIn(%d) = %q, want %q", c.secs, got, c.want)
		}
	}
}

// TestHourlyEnrolmentLimit: the sixth enrolment of one machine in an hour is
// 429 with the seconds until the oldest is an hour old, and the limit counts
// per machine.
func TestHourlyEnrolmentLimit(t *testing.T) {
	e := newEnv(t)
	start := e.clock.Now()
	for i := 0; i < cockpitapi.EnrolmentMaxPerHour; i++ {
		e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, e.intent("m1", time.Second)), http.StatusCreated, "enrol "+strconv.Itoa(i))
		e.clock.Advance(2 * time.Second) // each expires before the next, so the open limit is not reached
	}
	w := e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, e.intent("m1", time.Second))
	e.want(w, http.StatusTooManyRequests, "a sixth in the hour")
	if got, want := w.Header().Get("Retry-After"), strconv.Itoa(int(start.Add(time.Hour).Sub(e.clock.Now()).Seconds())); got != want {
		t.Fatalf("Retry-After %q, want %q", got, want)
	}
	// The hint, which a person reads at the terminal, says the same wait in minutes, rounded up.
	secs, err := strconv.Atoi(w.Header().Get("Retry-After"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := decode[cockpitapi.ErrorBody](t, w).Hint, "try again in "+strconv.Itoa((secs+59)/60)+" minutes"; got != want {
		t.Fatalf("hint %q, want %q (Retry-After %d s)", got, want, secs)
	}
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM2, e.intent("m2", time.Second)), http.StatusCreated, "another machine")
	e.clock.Advance(time.Hour - 10*time.Second + time.Nanosecond)
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, e.intent("m1", time.Second)), http.StatusCreated, "once the oldest is an hour old")
}
