package approvals

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestTheNotifierIsToldOnlyOfANewMachineUpload: one notice for a machine's
// new upload stored pending with more than 5 seconds of life left, with its
// id, machine id and life end; none for a retry, an admin upload, a refused
// upload, a request about to expire, an answer, a status or an expiry.
func TestTheNotifierIsToldOnlyOfANewMachineUpload(t *testing.T) {
	e := newEnv(t)
	up := e.upload("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusCreated, "upload")
	got := e.notes.take()
	end := e.clock.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339Nano)
	if len(got) != 1 || got[0] != up.RequestID+" m1 "+end {
		t.Fatalf("notices %q, want one for %s", got, up.RequestID)
	}
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, up), http.StatusOK, "retry")
	if got := e.notes.take(); len(got) != 0 {
		t.Fatalf("a retry told the notifier: %q", got)
	}
	// The admin token, for an id that holds no token: stored, never told.
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokAdmin, e.upload("m9", 5*time.Minute)), http.StatusCreated, "admin upload")
	if got := e.notes.take(); len(got) != 0 {
		t.Fatalf("an admin upload told the notifier: %q", got)
	}
	// Refused: nothing stored, nothing told.
	bad := e.upload("m1", 5*time.Minute)
	bad.ApprovalCode = "not-hex"
	if w := e.do("POST", cockpitapi.RouteApprovals, tokM1, bad); w.Code != http.StatusBadRequest {
		t.Fatalf("a bad upload: %d", w.Code)
	}
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM2, up), http.StatusForbidden, "another machine's id")
	if got := e.notes.take(); len(got) != 0 {
		t.Fatalf("a refused upload told the notifier: %q", got)
	}
	// About to expire: 5 seconds of life is not enough, 6 is.
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM2, e.upload("m2", 5*time.Second)), http.StatusCreated, "5 s of life")
	if got := e.notes.take(); len(got) != 0 {
		t.Fatalf("a request with 5 seconds left told the notifier: %q", got)
	}
	six := e.upload("m2", 6*time.Second)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM2, six), http.StatusCreated, "6 s of life")
	if got := e.notes.take(); len(got) != 1 || !strings.HasPrefix(got[0], six.RequestID+" m2 ") {
		t.Fatalf("a request with 6 seconds left: %q", got)
	}
	// Answers, a status and an expiry by time.
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsApproveSuffix), person, e.assertion()), http.StatusOK, "approve")
	e.want(e.do("POST", path(up.RequestID, cockpitapi.ApprovalsStatusSuffix), tokM1, status("applied", "")), http.StatusNoContent, "status")
	e.want(e.do("POST", path(six.RequestID, cockpitapi.ApprovalsDenySuffix), person, `{}`), http.StatusOK, "deny")
	e.clock.Advance(10 * time.Minute)
	e.want(e.do("GET", cockpitapi.RouteApprovals, tokRead, nil), http.StatusOK, "list after the expiry")
	if got := e.notes.take(); len(got) != 0 {
		t.Fatalf("an answer, a status or an expiry told the notifier: %q", got)
	}
}
