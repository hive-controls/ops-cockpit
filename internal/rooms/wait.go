package rooms

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// waitRecheck is how often a held wait asks the credential's verifier again, so
// that a revoked credential ends the wait within this time (the stream does the
// same at each ping).
const waitRecheck = 5 * time.Second

// waiters are the held waits, any number per seat (the limiter bounds them): a write that
// queues a turn for a seat wakes every wait of that seat once it has committed (write).
// No waiter reads the database to find out whether anything changed, so a thousand held
// waits cost the database nothing until a turn is queued for one of them.
type waiters struct {
	mu sync.Mutex
	by map[string]map[chan struct{}]struct{}
}

func newWaiters() *waiters { return &waiters{by: map[string]map[chan struct{}]struct{}{}} }

// join registers a waiter for the seat: its channel holds one wake. leave must be called
// once.
func (w *waiters) join(seat string) (wake <-chan struct{}, leave func()) {
	ch := make(chan struct{}, 1)
	w.mu.Lock()
	if w.by[seat] == nil {
		w.by[seat] = map[chan struct{}]struct{}{}
	}
	w.by[seat][ch] = struct{}{}
	w.mu.Unlock()
	return ch, func() {
		w.mu.Lock()
		delete(w.by[seat], ch)
		if len(w.by[seat]) == 0 {
			delete(w.by, seat)
		}
		w.mu.Unlock()
	}
}

// wake wakes the waiters of the seats. A waiter that has not yet taken an earlier
// wake keeps that one (the channel holds one).
func (w *waiters) wake(seats ...string) {
	if len(seats) == 0 {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, seat := range seats {
		for ch := range w.by[seat] {
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}
}

// handleWait is POST /v1/rooms/wait. It answers at once when the seat has a turn
// waiting, and otherwise holds the request until one is queued for the seat, the
// wait ends (timeout_seconds, at most cockpitapi.RoomWaitMaxSeconds; none is the
// most), the credential stops being valid (401, as the stream ends) or the server
// shuts down (an empty answer; the client asks again). It is level-triggered: it
// reports the turns that are waiting when it looks, so a turn cancelled before the
// answer is not reported and one queued before the wait began is not missed. The
// wait is a sign of life of the seat (it counts as the seat looking at its rooms)
// and holds no database handle while it waits: the seat is looked up in one short
// write, then each look is one short read. At most as many waits are held as the
// stream allows per credential and in all; the waits of one seat all end on the same turn.
// A t3 seat's turns reach it through its daemon, so a wait for one names nothing.
func (s *service) handleWait(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.WaitRoomRequest
	if !readJSON(w, r, &in) {
		return
	}
	if in.Seat == "" || in.TimeoutSeconds < 0 {
		writeRefusal(w, bad("seat is required and timeout_seconds is not negative"))
		return
	}
	hold := s.waitMax
	if t := time.Duration(in.TimeoutSeconds) * time.Second; t > 0 && t < hold {
		hold = t
	}
	// A held wait takes a place of the same bound as a stream's (httpapi.Limiter: 512
	// in all, 16 for one machine or session, 448 for every static-token caller
	// together; 503 and 429, Retry-After). The place is
	// taken before the seat is looked up, because that is a write.
	p, now := principal(r), s.now()
	release, ok := s.holds.Admit(w, httpapi.IdentityKey(p))
	if !ok {
		return
	}
	defer release()
	var seat seatRow
	if !s.write(w, r, "wait", func(ctx context.Context, tx *sql.Tx, fx *effects) error {
		var err error
		if seat, err = seatFor(ctx, tx, p, roomTarget("", in.Seat, nil, "")); err != nil {
			return err
		}
		return touchSeat(ctx, tx, now, seat.Handle, true)
	}) {
		return
	}
	wake, leave := s.waiters.join(seat.Handle)
	defer leave()

	base := s.base
	if base == nil {
		base = r.Context()
	}
	deadline := time.NewTimer(hold)
	defer deadline.Stop()
	recheck := time.NewTicker(s.recheck)
	defer recheck.Stop()
	for {
		// The waiter is joined before the look, so a turn queued after the look wakes it.
		resp, err := s.look(r.Context(), seat)
		if !s.refused(w, "wait", err) {
			return
		}
		if resp.Waiting != nil {
			writeJSON(w, http.StatusOK, resp)
			return
		}
		select {
		case <-wake:
		case <-recheck.C:
			if !s.stillValid(r) {
				httpapi.WriteError(w, http.StatusUnauthorized, "the credential is no longer valid", "sign in again or use a valid token")
				return
			}
		case <-deadline.C:
			writeJSON(w, http.StatusOK, resp)
			return
		case <-base.Done():
			writeJSON(w, http.StatusOK, resp)
			return
		case <-r.Context().Done():
			return
		}
	}
}

// look reads the seat's waiting turns as they are at the moment (a poll seat's: a t3 seat's
// daemon claims its own).
func (s *service) look(ctx context.Context, seat seatRow) (cockpitapi.WaitRoomResponse, error) {
	var resp cockpitapi.WaitRoomResponse
	if seat.WakeKind != cockpitapi.WakeKindPoll {
		return resp, nil
	}
	waiting, err := waitingRooms(ctx, s.db, s.now(), seat.Handle)
	if err != nil || len(waiting) == 0 {
		return resp, err
	}
	resp.Waiting = waiting
	resp.Watcher = &cockpitapi.WatcherInfo{PollState: "woken", Waiting: waiting}
	return resp, nil
}

// stillValid asks the verifier about the request's credential again. Only an
// answer that the credential is gone ends the wait; a verifier that cannot decide
// leaves it held (as the stream does).
func (s *service) stillValid(r *http.Request) bool {
	if s.verify == nil {
		return true
	}
	_, err := s.verify.Verify(r.WithContext(auth.WithRecheck(r.Context())))
	switch {
	case err == nil:
		return true
	case errors.Is(err, auth.ErrNoCredential), errors.Is(err, auth.ErrInvalidCredential),
		errors.Is(err, auth.ErrUnrecognizedCredential), errors.Is(err, auth.ErrForbidden):
		return false
	}
	return true
}
