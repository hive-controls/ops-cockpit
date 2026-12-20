package bus

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// writeRoutes are the five write routes, each as a request that changes a
// message in the state given by setup.
func writeRoutes(e *env) map[string]func() *httptest.ResponseRecorder {
	return map[string]func() *httptest.ResponseRecorder{
		"send": func() *httptest.ResponseRecorder {
			return e.post(e.tokA, cockpitapi.RouteBusMessages, []cockpitapi.BusEnvelope{env1("w-new", "p")})
		},
		"claim":    func() *httptest.ResponseRecorder { return e.claim(e.tokB, "w-open", worker) },
		"complete": func() *httptest.ResponseRecorder { return e.complete(e.tokB, "w-claimed", worker, "done") },
		"release":  func() *httptest.ResponseRecorder { return e.release(e.tokB, "w-claimed", worker) },
		"read": func() *httptest.ResponseRecorder {
			return e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"w-open"}})
		},
	}
}

func seedWriteRoutes(t *testing.T, e *env) {
	t.Helper()
	e.sendOK(env1("w-open", "p"), env1("w-claimed", "p"))
	mustStatus(t, e.claim(e.tokB, "w-claimed", worker), 200)
	e.wakes.take()
}

// TestNoWakeWhenTheCommitFails: a wake event says "the inbox changed", so a
// change that was not committed publishes nothing. Every write route runs
// with a commit that fails: the answer is 500 in the error shape, the
// stored messages are unchanged, and no event is published.
func TestNoWakeWhenTheCommitFails(t *testing.T) {
	var fail atomic.Bool
	e := newEnv(t)
	e.db.Writes().SetHooks(store.Hooks{Commit: func(tx *sql.Tx) error {
		if fail.Load() {
			_ = tx.Rollback()
			return errors.New("disk full")
		}
		return tx.Commit()
	}})
	seedWriteRoutes(t, e)
	before := map[string]cockpitapi.BusEnvelope{"w-open": e.one("w-open"), "w-claimed": e.one("w-claimed")}
	total := e.total()

	fail.Store(true)
	for name, do := range writeRoutes(e) {
		w := do()
		if w.Code != http.StatusInternalServerError {
			t.Errorf("%s with a failing commit: %d, want 500 (%s)", name, w.Code, w.Body.String())
			continue
		}
		errorBody(t, w)
	}
	if ev := e.wakes.take(); len(ev) != 0 {
		t.Errorf("a failed commit published %v", ev)
	}
	for id, was := range before {
		if got := e.one(id); got != was {
			t.Errorf("%s changed although its commit failed: %+v", id, got)
		}
	}
	if e.total() != total {
		t.Error("a failed send stored a message")
	}
	// The same requests succeed and publish once the commit works.
	fail.Store(false)
	routes := writeRoutes(e)
	for _, name := range []string{"send", "claim", "read", "complete", "release"} {
		mustStatus(t, routes[name](), 200)
		if ev := e.wakes.take(); len(ev) != 1 {
			t.Errorf("%s published %v", name, ev)
		}
	}
}

// TestWokenSubscriberCanReadTheChange: when the event reaches a subscriber the
// change is already visible to every reader. The subscriber here reads the
// row from the database, on its own connection, inside Publish, which runs as
// the event is published; for each route it must find the state the route
// produced.
func TestWokenSubscriberCanReadTheChange(t *testing.T) {
	e := newEnv(t)
	seedWriteRoutes(t, e)
	var mu sync.Mutex
	seen := map[string]string{}
	e.wakes.hook = func(_, id string) {
		var status, read string
		var attempts int
		err := e.db.QueryRow(`SELECT status, COALESCE(read_at, ''), attempts FROM bus_messages WHERE id = ?`, id).Scan(&status, &read, &attempts)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			seen[id] = "absent: " + err.Error()
			return
		}
		seen[id] = status
		if read != "" {
			seen[id] += "+read"
		}
		if attempts > 0 {
			seen[id] += "+attempt"
		}
	}
	routes := writeRoutes(e)
	cases := []struct{ route, id, want string }{
		{"send", "w-new", "unread"},
		{"claim", "w-open", "in_progress"},
		{"read", "w-open", "in_progress+read"},
		{"complete", "w-claimed", "done+read"},
		{"release", "w-claimed", "unread+attempt"},
	}
	for _, c := range cases {
		mustStatus(t, routes[c.route](), 200)
		mu.Lock()
		got := seen[c.id]
		mu.Unlock()
		if got != c.want {
			t.Errorf("%s: a subscriber woken for %s read %q, want %q", c.route, c.id, got, c.want)
		}
	}
}

// TestABatchOfNMessagesIsNWakeEvents: contract 1.4 (stream.go): a batch of n
// stored messages is n "bus" wake events, one per message and each with the
// message's id, published after the commit; a message of the batch that is a
// duplicate of one already stored is not stored and publishes nothing.
func TestABatchOfNMessagesIsNWakeEvents(t *testing.T) {
	e := newEnv(t)
	e.sendOK(env1("dup", "p"))
	e.wakes.take()
	batch := []cockpitapi.BusEnvelope{env1("n-1", "p"), env1("n-2", "p"), env1("dup", "p"), env1("n-3", "p"), env1("n-4", "p")}
	e.sendOK(batch...)
	got := e.wakes.take()
	want := []string{"n-1", "n-2", "n-3", "n-4"}
	if len(got) != len(want) {
		t.Fatalf("a batch of 5 with one duplicate published %d events %v, want %d", len(got), got, len(want))
	}
	for i, id := range want {
		if got[i] != cockpitapi.StreamEventBus+":"+id {
			t.Errorf("event %d is %q, want %q", i, got[i], cockpitapi.StreamEventBus+":"+id)
		}
	}
}
