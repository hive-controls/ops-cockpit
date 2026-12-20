package rooms

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// A seat that leaves a room while its turn runs there cannot pass or post any more;
// its turn ends (silent when it posted nothing), and the seat is free to start a turn elsewhere.
func TestLeavingEndsTheRunningTurnAsAPass(t *testing.T) {
	for _, wake := range []string{cockpitapi.WakeKindPoll, cockpitapi.WakeKindT3} {
		t.Run(wake, func(t *testing.T) {
			e := newEnv(t)
			seat := e.seat(wake)
			a, b := e.room(seat), e.room(seat)
			e.say(a, "@"+seat+" go")
			e.say(b, "@"+seat+" and here")
			if wake == cockpitapi.WakeKindT3 {
				e.claim("e1")
			} else {
				e.readAs(seat, a)
			}
			if s, _ := e.last(a, seat); s != "running" {
				t.Fatalf("turn in a is %q", s)
			}
			mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsLeave, target(a, seat)), 200)
			if s, _ := e.last(a, seat); s != "silent" {
				t.Fatalf("after leaving the turn is %q, want silent", s)
			}
			if wake == cockpitapi.WakeKindPoll {
				e.readAs(seat, b)
				if s, _ := e.last(b, seat); s != "running" {
					t.Fatalf("the seat could not start its turn in b: %q", s)
				}
			}
			// A repeat of the leave changes nothing.
			before := e.dump()
			mustStatus(t, e.post(e.tokA, cockpitapi.RouteRoomsLeave, target(a, seat)), 200)
			if e.dump() != before {
				t.Error("a repeated leave changed something")
			}
		})
	}
}

// TestHeldWaitsAreBounded: the stream's limiter, on waits: 16 for one credential
// (429), 512 in all (503), each with Retry-After, and a place is given back when a
// wait ends.
func TestHeldWaitsAreBounded(t *testing.T) {
	e := newEnv(t, withWait(3*time.Second, time.Minute))
	var seats []string
	for i := 0; i < 17; i++ {
		seats = append(seats, e.seat(cockpitapi.WakeKindPoll))
	}
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 17)
	for _, s := range seats[:16] {
		wg.Add(1)
		go func() { defer wg.Done(); results <- e.waitAs(e.tokA, s, 2) }()
	}
	time.Sleep(500 * time.Millisecond)
	refused(t, e.waitAs(e.tokA, seats[16], 1), http.StatusTooManyRequests)
	if r := e.waitAs(e.tokA, seats[16], 1); r.Header().Get("Retry-After") == "" {
		t.Error("a refused wait has no Retry-After")
	}
	// Another credential is not affected by this one's share.
	waitingOf(t, e.waitAs(e.creds.admin, seats[16], 1))
	wg.Wait()
	close(results)
	for r := range results {
		mustStatus(t, r, 200)
	}
	// The places are given back.
	waitingOf(t, e.waitAs(e.tokA, seats[16], 1))
}

// TestTheWaitLimitIsTheStreamsLimiter: the same type and numbers, and 503 over the total.
func TestTheWaitLimitIsTheStreamsLimiter(t *testing.T) {
	total, per := httpapi.NewHeldLimiter().Bounds()
	if total != httpapi.HeldTotal || per != httpapi.HeldPerIdentity {
		t.Fatalf("bounds %d, %d", total, per)
	}
	e := newEnv(t, withWait(2*time.Second, time.Minute), func(s *service) { s.holds = httpapi.NewLimiter(2, 2) })
	a, b, c := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	done := make(chan struct{}, 2)
	for _, s := range []string{a, b} {
		go func() { e.waitAs(e.creds.admin, s, 1); done <- struct{}{} }()
	}
	time.Sleep(400 * time.Millisecond)
	refused(t, e.waitAs(e.creds.admin, c, 1), http.StatusServiceUnavailable)
	<-done
	<-done
	waitingOf(t, e.waitAs(e.creds.admin, c, 1))
}

// TestTwoWaitsOnOneSeatEndTogetherOnTheSameAnswer: waits of one seat do not displace one
// another (a wait that lost its place would answer empty and its client would ask again at
// once, each ending the other forever): both are held, and a turn queued for the seat ends
// both with the same answer.
func TestTwoWaitsOnOneSeatEndTogetherOnTheSameAnswer(t *testing.T) {
	e := newEnv(t, withWait(10*time.Second, time.Minute))
	seat := e.seat(cockpitapi.WakeKindPoll)
	room := e.room(seat)
	first, second := make(chan []string, 1), make(chan []string, 1)
	go func() { first <- waitIn(t, e, e.tokA, seat, 10) }()
	go func() { second <- waitIn(t, e, e.tokA, seat, 10) }()
	select {
	case got := <-first:
		t.Fatalf("a wait ended with nothing waiting: %v", got)
	case got := <-second:
		t.Fatalf("a wait ended with nothing waiting: %v", got)
	case <-time.After(700 * time.Millisecond):
	}
	e.say(room, "@"+seat+" wake")
	for i, ch := range []chan []string{first, second} {
		select {
		case got := <-ch:
			if !slices.Equal(got, []string{room}) {
				t.Fatalf("wait %d answered %v", i, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("wait %d was not woken", i)
		}
	}
}

// TestADetailShowsATurnOnceAndAPageNeverEndsAboveItsLastSeq: while a seat's turns
// run, start and end, no read lists a turn twice or has a last_seq below its newest
// message.
func TestADetailShowsATurnOnceAndAPageNeverEndsAboveItsLastSeq(t *testing.T) {
	e := newEnv(t)
	seat, other := e.seat(cockpitapi.WakeKindPoll), e.seat(cockpitapi.WakeKindPoll)
	room := e.room(seat, other)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			e.say(room, "@"+seat+" again")
			e.readAs(seat, room)
			e.postOK(seat, room, "an answer")
		}
	}()
	deadline := time.Now().Add(1500 * time.Millisecond)
	for time.Now().Before(deadline) {
		seen := map[int64]bool{}
		for _, tu := range e.detail(room).Turns {
			if seen[tu.ID] {
				close(stop)
				wg.Wait()
				t.Fatalf("turn %d is listed twice", tu.ID)
			}
			seen[tu.ID] = true
		}
		page := e.transcript(room, "?limit=5")
		if n := len(page.Messages); n > 0 && page.Messages[n-1].Seq > page.LastSeq {
			close(stop)
			wg.Wait()
			t.Fatalf("a page ends at %d above its last_seq %d", page.Messages[n-1].Seq, page.LastSeq)
		}
	}
	close(stop)
	wg.Wait()
}

// TestAnIdleClaimIsNoWriteAndTheStoredClaimStaysFresh: a claim with nothing to do, from
// a daemon whose stored claim is fresh, changes nothing; the stored claim is never older
// than half the time after which a daemon reads as not answering, so that reading is right.
func TestAnIdleClaimIsNoWriteAndTheStoredClaimStaysFresh(t *testing.T) {
	e := newEnv(t)
	e.claim("e1")
	before := e.dump()
	e.clock.Advance(2 * time.Second)
	// With the write gate held by someone else, an idle claim is still answered at once:
	// it is a read.
	release := storetest.HoldGate(t, e.db)
	answered := make(chan int, 1)
	go func() { answered <- e.claimAs(e.tokA, "machine-a", "e1").Code }()
	select {
	case code := <-answered:
		if code != 200 {
			t.Fatalf("an idle claim answered %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("an idle claim waited for the write gate")
	}
	release()
	if e.dump() != before {
		t.Fatal("an idle claim changed the database")
	}
	for i := 0; i < 60; i++ {
		e.clock.Advance(2 * time.Second)
		e.claim("e1")
		var at string
		if err := e.db.QueryRow(`SELECT last_claim_at FROM rooms_relays WHERE machine_id = 'machine-a'`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		// The claims come every 2 s: the stored one is never older than the heartbeat, so
		// that the stored time plus the heartbeat is never past the silent limit.
		if age := e.clock.Now().Sub(parseStamp(at)); age >= claimHeartbeat {
			t.Fatalf("after %d claims the stored claim is %v old", i, age)
		}
	}
	// A claim with a different epoch is stored at once, and so is one with a turn to hand out.
	e.claim("e2")
	if e.count(`SELECT COUNT(*) FROM rooms_relays WHERE epoch = 'e2'`) != 1 {
		t.Fatal("a new epoch was not stored")
	}
	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	if _, ok := handed(e.claim("e2"), room, seat); !ok {
		t.Fatal("a claim with a turn waiting handed nothing out")
	}
}

// TestADoneReasonIsOneLineOfText: control characters in the daemon's reason become spaces.
func TestADoneReasonIsOneLineOfText(t *testing.T) {
	e := newEnv(t)
	seat := e.seat(cockpitapi.WakeKindT3)
	room := e.room(seat)
	e.say(room, "@"+seat+" go")
	e.done(idOf(t, e.claim("e1")[0]), false, "line one\nline\ttwo\x1b[31m red")
	if _, r := e.last(room, seat); strings.ContainsAny(r, "\n\t\x1b") || !strings.Contains(r, "line one line") {
		t.Fatalf("reason %q", r)
	}
}

// TestYouIsReserved: the handle "you" (any case) is a word of the mention syntax of the
// kit's prompts and is not a seat's handle or alias.
func TestYouIsReserved(t *testing.T) {
	e := newEnv(t)
	for _, h := range []string{"you", "YOU", "You"} {
		r := e.takeReq(cockpitapi.WakeKindPoll)
		r.Handle = h
		refused(t, e.take(e.tokA, r), http.StatusBadRequest)
		r.Handle, r.Alias = "", h
		refused(t, e.take(e.tokA, r), http.StatusBadRequest)
	}
	if got := defaultHandle("you", ""); got == "you" {
		t.Fatalf("a repo named you got the handle %q", got)
	}
}

// TestAClaimingDaemonIsNeverReadAsSilent: whatever the interval a daemon claims at (2 s
// is the kit's default, 15 s a service's), at no moment between its claims does a t3 seat
// with a queued turn read "daemon not answering"; one that stopped does, once the stored
// claim is older than daemonSilent plus claimHeartbeat, and not before daemonSilent.
func TestAClaimingDaemonIsNeverReadAsSilent(t *testing.T) {
	e := newEnv(t)
	e.claim("e1")
	read := func() (string, string) {
		var at string
		if err := e.db.QueryRow(`SELECT last_claim_at FROM rooms_relays WHERE machine_id = 'machine-a'`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return deriveSeat(seatFacts{Wake: cockpitapi.WakeKindT3, HasSession: true, Queued: true, LastClaim: parseStamp(at)}, e.clock.Now())
	}
	for _, every := range []time.Duration{2 * time.Second, 15 * time.Second, 40 * time.Second} {
		for i := 0; i < 40; i++ {
			e.clock.Advance(every)
			if _, detail := read(); detail != "" {
				t.Fatalf("a daemon claiming every %v read as %q at claim %d", every, detail, i)
			}
			e.claim("e1")
		}
	}
	last := e.clock.Now()
	for _, c := range []struct {
		after time.Duration
		quiet bool
	}{{daemonSilent, true}, {daemonSilent + claimHeartbeat + time.Second, false}} {
		e.clock.Advance(last.Add(c.after).Sub(e.clock.Now()))
		if _, detail := read(); (detail == "") != c.quiet {
			t.Fatalf("%v after the last claim: %q", c.after, detail)
		}
	}
}
