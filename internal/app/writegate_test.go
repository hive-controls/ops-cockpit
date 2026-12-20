package app

import (
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func success(status int) bool { return status == 200 || status == 201 || status == 204 }

// TestEveryLaneWaitsOnTheDatabaseGateWithinOneBudget: while something else
// holds the database's write gate, a write of each lane (a bus send, a memory
// push, a node push, a sign-in) waits for it, for the one budget
// store.WriteTimeout and no longer, then answers the one busy answer (503,
// Retry-After, ErrorBody) and has written nothing; once the gate is free the
// same request succeeds. A lane that did not use the gate would not wait at all
// (its write would succeed at once), and a lane with a budget of its own would
// answer at another time.
func TestEveryLaneWaitsOnTheDatabaseGateWithinOneBudget(t *testing.T) {
	for _, lane := range lanes {
		t.Run(lane, func(t *testing.T) {
			t.Parallel()
			w := startLive(t)
			machine := lane + "-1"
			tok := w.token(machine)
			release := storetest.HoldGate(t, w.db)

			a := w.writeRequest(lane, machine, tok)
			if a.err != nil {
				t.Fatal(a.err)
			}
			storetest.RequireBusy(t, a.status, a.header, a.body)
			if a.took < store.WriteTimeout-250*time.Millisecond || a.took > store.WriteTimeout+time.Second {
				t.Errorf("the %s write answered after %v: want about the budget %v", lane, a.took, store.WriteTimeout)
			}
			if n := w.rows(lane); n != 0 {
				t.Errorf("the refused %s write left %d row(s)", lane, n)
			}

			release()
			if a := w.writeRequest(lane, machine, tok); !success(a.status) {
				t.Errorf("after the gate was released, the %s write answered %d %s", lane, a.status, a.body)
			}
			if n := w.rows(lane); n != 1 {
				t.Errorf("%d %s row(s) after the retry, want 1", n, lane)
			}
		})
	}
}

// TestShutdownReleasesWritersWaitingOnTheGate: when the server is told to stop
// while writes of every lane wait at the gate, they are answered at once, with
// the one busy answer (a client retries it, against the next process), and not
// held until their budget ends; the server then stops without having to close
// connections.
func TestShutdownReleasesWritersWaitingOnTheGate(t *testing.T) {
	w := startLive(t)
	storetest.HoldGate(t, w.db)
	gate := w.db.Writes()

	answers := make([]answer, len(lanes))
	var wg sync.WaitGroup
	for i, lane := range lanes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			machine := lane + "-1"
			answers[i] = w.writeRequest(lane, machine, w.token(machine))
		}()
	}
	deadline := time.Now().Add(10 * time.Second)
	for gate.Waiting() < len(lanes) {
		if time.Now().After(deadline) {
			t.Fatalf("only %d of %d writers reached the gate", gate.Waiting(), len(lanes))
		}
		time.Sleep(time.Millisecond)
	}
	stopped := time.Now()
	err := w.shutdown()
	wg.Wait()
	if err != nil {
		t.Errorf("Serve returned %v: the waiters were not released", err)
	}
	for i, lane := range lanes {
		a := answers[i]
		if a.err != nil {
			t.Errorf("%s: %v", lane, a.err)
			continue
		}
		storetest.RequireBusy(t, a.status, a.header, a.body)
		if a.took > store.WriteTimeout-250*time.Millisecond {
			t.Errorf("%s: answered after %v: it waited out its budget instead of being released by the shutdown", lane, a.took)
		}
	}
	if took := time.Since(stopped); took > store.WriteTimeout {
		t.Errorf("shutdown took %v", took)
	}
}

// TestReadsAreNeverBlockedByTheWriteGate: with the gate held and a write of
// the bus waiting behind it, every read route of the lanes that write answers
// at once.
func TestReadsAreNeverBlockedByTheWriteGate(t *testing.T) {
	w := startLive(t)
	tok := w.token("bus-1")
	for _, lane := range []string{"bus", "memory", "nodes"} { // something to read
		if a := w.writeRequest(lane, lane+"-1", w.token(lane+"-1")); !success(a.status) {
			t.Fatalf("seed %s: %d %s", lane, a.status, a.body)
		}
	}
	release := storetest.HoldGate(t, w.db)
	parked := make(chan answer, 1)
	go func() { parked <- w.writeRequest("bus", "bus-1", tok) }()
	for w.db.Writes().Waiting() < 1 {
		time.Sleep(time.Millisecond)
	}

	for _, r := range []struct{ name, path string }{
		{"bus list", cockpitapi.RouteBusMessages},
		{"memory search", cockpitapi.RouteMemorySearch + "?q=entry"},
		{"memory entry", cockpitapi.RouteMemory + "/missing"},
		{"nodes list", cockpitapi.RouteFleetNodes},
		{"nodes one", cockpitapi.RouteFleetNodes + "/memory-1"},
	} {
		a := w.do("GET", r.path, w.read, nil)
		if a.err != nil || a.status >= 500 || a.took > store.WriteTimeout/3 {
			t.Errorf("%s with the gate held: %d after %v (%v) %s", r.name, a.status, a.took, a.err, a.body)
		}
	}
	release()
	if a := <-parked; !success(a.status) {
		t.Errorf("the parked write answered %d after the gate was released", a.status)
	}
}
