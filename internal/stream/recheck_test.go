package stream

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// switchVerifier is the static tier tokens plus a switch: while the switch
// holds an error, every verification answers it, as a revoked credential does
// (the revoking command runs in another process, so the verifier reads it from
// the database on every call). It counts the requests that begin a stream and
// the re-verifications the handler makes.
type switchVerifier struct {
	inner    auth.Verifier
	fail     atomic.Pointer[error]
	begins   atomic.Int64
	rechecks atomic.Int64
}

func (v *switchVerifier) Verify(r *http.Request) (auth.Principal, error) {
	if auth.IsRecheck(r.Context()) {
		v.rechecks.Add(1)
	} else {
		v.begins.Add(1)
	}
	if e := v.fail.Load(); e != nil {
		return auth.Principal{}, *e
	}
	return v.inner.Verify(r)
}

func (v *switchVerifier) set(err error) { v.fail.Store(&err) }

func newSwitchEnv(t *testing.T) (*env, *switchVerifier, *fakeTicker) {
	t.Helper()
	static, err := auth.NewStaticTokens(readTok, machTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	v := &switchVerifier{inner: auth.Chain{static}}
	ft := newFakeTicker()
	e := newEnvWith(t, func(s *Stream) { s.newTicker = ft.ticker }, 0, v)
	return e, v, ft
}

// tick delivers one ping tick to the server.
func (ft *fakeTicker) tick(t *testing.T) {
	t.Helper()
	select {
	case ft.c <- time.Now():
	case <-time.After(5 * time.Second):
		t.Fatal("the server took no tick")
	}
}

// startPinging opens a stream and reads up to its first ping.
func startPinging(t *testing.T, e *env, ft *fakeTicker) *sseClient {
	t.Helper()
	c := e.open(t, readTok, "")
	c.next(t) // cursor frame
	if f := c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("first frame after the cursor: %+v", f)
	}
	select {
	case <-ft.asked:
	case <-time.After(5 * time.Second):
		t.Fatal("the server never asked for a ticker")
	}
	return c
}

// TestAStreamWhoseCredentialStaysValidIsNotDroppedAndIsCheckedOncePerPing: a
// still-valid credential's stream survives many pings, and the credential is
// asked about exactly once per ping, never between pings, and never as the
// credential's use.
func TestAStreamWhoseCredentialStaysValidIsNotDroppedAndIsCheckedOncePerPing(t *testing.T) {
	e, v, ft := newSwitchEnv(t)
	c := startPinging(t, e, ft)
	time.Sleep(100 * time.Millisecond)
	if n := v.rechecks.Load(); n != 0 {
		t.Fatalf("%d re-verifications before any ping was due", n)
	}
	const pings = 6
	for i := 1; i <= pings; i++ {
		// Wakes between the pings are not pings: they must not re-verify.
		for w := 0; w < 3; w++ {
			e.st.Publish(cockpitapi.StreamEventBus, fmt.Sprintf("m%d-%d", i, w))
		}
		for w := 0; w < 3; w++ { // three distinct ids: three wake frames
			if f := c.next(t); f.event != cockpitapi.StreamEventBus {
				t.Fatalf("before ping %d: %+v, want a wake", i, f)
			}
		}
		time.Sleep(20 * time.Millisecond)
		if n := v.rechecks.Load(); n != int64(i-1) {
			t.Fatalf("after the wakes before ping %d the credential was re-verified %d times, want %d: only a ping re-verifies", i, n, i-1)
		}
		ft.tick(t)
		if f := c.next(t); f.event != cockpitapi.StreamEventPing {
			t.Fatalf("ping %d: %+v", i, f)
		}
		if n := v.rechecks.Load(); n != int64(i) {
			t.Fatalf("after ping %d the credential was re-verified %d times, want once per ping", i, n)
		}
	}
	if n := v.begins.Load(); n != 1 {
		t.Fatalf("%d verifications began a request, want the one that opened the stream", n)
	}
	if e.st.subscribers() != 1 {
		t.Fatal("the stream was dropped")
	}
}

// TestAStreamEndsWhenItsCredentialStopsBeingValid: the next ping that is due
// ends the stream instead, whatever refusal the verifier answers (a revoked
// token, a session that is gone, a credential that may no longer be used).
func TestAStreamEndsWhenItsCredentialStopsBeingValid(t *testing.T) {
	for name, refusal := range map[string]error{
		"invalid":       auth.ErrInvalidCredential,
		"no credential": auth.ErrNoCredential,
		"unrecognized":  auth.ErrUnrecognizedCredential,
		"forbidden":     &auth.ForbiddenError{Hint: "no"},
	} {
		t.Run(name, func(t *testing.T) {
			e, v, ft := newSwitchEnv(t)
			c := startPinging(t, e, ft)
			ft.tick(t) // valid: one more ping
			if f := c.next(t); f.event != cockpitapi.StreamEventPing {
				t.Fatalf("%+v", f)
			}
			v.set(refusal)
			ft.tick(t)
			f, ok, closed := c.try(5 * time.Second)
			if ok || !closed {
				t.Fatalf("the due ping was sent (%+v) or the stream stayed open; want it ended with no ping", f)
			}
			deadline := time.Now().Add(5 * time.Second)
			for e.st.subscribers() != 0 {
				if time.Now().After(deadline) {
					t.Fatal("the subscriber was not released")
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

// TestAStreamStaysOpenWhenTheCredentialCannotBeChecked: a verifier that cannot
// decide (its store failed) says nothing about the credential, so the stream
// is kept and the next ping decides.
func TestAStreamStaysOpenWhenTheCredentialCannotBeChecked(t *testing.T) {
	e, v, ft := newSwitchEnv(t)
	c := startPinging(t, e, ft)
	v.set(errors.New("database is busy"))
	ft.tick(t)
	if f := c.next(t); f.event != cockpitapi.StreamEventPing {
		t.Fatalf("%+v", f)
	}
	v.set(auth.ErrInvalidCredential)
	ft.tick(t)
	if _, ok, closed := c.try(5 * time.Second); ok || !closed {
		t.Fatal("the next ping did not end the stream")
	}
}
