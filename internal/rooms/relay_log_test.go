package rooms

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// claimLevel sends one claim and returns the level of the request log's line for
// it, and its status.
func (e *env) claimLevel(tok, machine, epoch string) (level string, status int) {
	e.t.Helper()
	before := len(e.logs.String())
	status = e.claimAs(tok, machine, epoch).Code
	var lines []string
	for _, l := range strings.Split(e.logs.String()[before:], "\n") {
		if strings.Contains(l, "msg=request") && strings.Contains(l, "path="+cockpitapi.RouteRoomsRelayClaim) {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		e.t.Fatalf("want one request line for the claim, got %q", lines)
	}
	for _, f := range strings.Fields(lines[0]) {
		if v, ok := strings.CutPrefix(f, "level="); ok {
			return v, status
		}
	}
	e.t.Fatalf("no level in %q", lines[0])
	return "", 0
}

// TestTheRequestLogQuietensOnlyAClaimThatChangedNothing: a daemon's claim is
// logged below info only when it changed nothing an operator needs to see (an
// idle claim, or a write that only refreshed the claim time). A machine's first
// claim, a new epoch, new start settings, a claim that hands out or fails a turn,
// and a refused claim are logged at info.
func TestTheRequestLogQuietensOnlyAClaimThatChangedNothing(t *testing.T) {
	e := newEnv(t)
	want := func(what, wantLevel string, tok, machine, epoch string, wantStatus int) {
		t.Helper()
		if lv, st := e.claimLevel(tok, machine, epoch); lv != wantLevel || st != wantStatus {
			t.Errorf("%s: logged at %s with %d, want %s with %d", what, lv, st, wantLevel, wantStatus)
		}
	}
	a := func(what, level, epoch string) {
		t.Helper()
		want(what, level, e.tokA, "machine-a", epoch, http.StatusOK)
	}

	a("the machine's first claim", "INFO", "e1")
	a("an idle claim (a read)", "DEBUG", "e1")

	e.clock.Advance(claimHeartbeat + time.Second)
	a("a claim that only refreshes the claim time", "DEBUG", "e1")
	if e.count(`SELECT COUNT(*) FROM rooms_relays WHERE machine_id = 'machine-a' AND last_claim_at = ?`, stamp(e.clock.Now())) != 1 {
		t.Fatal("the heartbeat claim did not store the claim time: it was not the write it is meant to test")
	}

	a("a claim with a new epoch", "INFO", "e2")
	a("the old epoch again (two daemons, one machine id)", "INFO", "e1")
	if lv, st := e.claimLevel(e.tokA, "machine-a", "e1"); lv != "DEBUG" || st != http.StatusOK {
		t.Errorf("an idle claim after the flapping: %s %d, want DEBUG 200", lv, st)
	}

	mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsRelayClaim, cockpitapi.RelayClaimRequest{
		Label: "test", MachineID: "machine-a", RelayStartedAt: "e1", Repos: []string{"repo-x"}, Runtimes: []string{}, StartSessions: true}), http.StatusOK)
	if !strings.Contains(e.lastClaimLine(), "level=INFO") {
		t.Error("a claim with new start settings was not logged at info")
	}
	a("back to no starts (new settings)", "INFO", "e1")

	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	before := len(e.logs.String())
	if _, ok := handed(e.claim("e1"), room, seat); !ok {
		t.Fatal("the turn was not handed out")
	}
	if l := e.logs.String()[before:]; !strings.Contains(l, "level=INFO") || strings.Contains(l, "level=DEBUG msg=request") {
		t.Errorf("a claim that hands out a turn was not logged at info: %q", l)
	}
	a("a claim while the turn runs, changing nothing", "DEBUG", "e1")
	a("a new epoch that fails the running turn", "INFO", "e3")
	if st, _ := e.last(room, seat); st != "failed" {
		t.Fatalf("the running turn is %s, want failed", st)
	}

	want("a refused claim (another machine's id)", "INFO", e.tokA, "machine-b", "e3", http.StatusForbidden)
	want("a refused claim (no machine id)", "INFO", e.creds.mach, "", "e3", http.StatusBadRequest)
}

// lastClaimLine is the request log's newest line for a claim.
func (e *env) lastClaimLine() string {
	e.t.Helper()
	ls := strings.Split(strings.TrimSpace(e.logs.String()), "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		if strings.Contains(ls[i], "msg=request") && strings.Contains(ls[i], "path="+cockpitapi.RouteRoomsRelayClaim) {
			return ls[i]
		}
	}
	e.t.Fatal("no claim line in the log")
	return ""
}
