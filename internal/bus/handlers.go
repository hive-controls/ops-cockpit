package bus

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func writeJSON(w http.ResponseWriter, status int, v any) { httpapi.WriteJSON(w, status, v) }

func writeRefusal(w http.ResponseWriter, r *refusal) {
	httpapi.WriteError(w, r.status, r.msg, r.hint)
}

// readJSON reads the body of a route into v through the server's one body
// reader (httpapi.ReadJSON): 413 over the chain's whole-request cap, 400 for
// anything else wrong with it. It reports whether v is filled; when it is
// not, the answer is written.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	return httpapi.ReadJSON(w, r, httpapi.JSONBody{}, v)
}

// write runs fn in one transaction through the database's write gate
// (store.Writes.Do: one budget, store.WriteTimeout, for the wait in the queue,
// the wait for SQLite's lock and the write itself) and publishes the ids it
// reports changed after the commit. A refusal fn returns rolls the transaction
// back and is answered as itself; a database that is busy or failing is
// answered by httpapi.WriteDatabaseError (503 with Retry-After when busy;
// nothing was written); the caller may retry, since every route here is safe
// to repeat.
func (s *service) write(w http.ResponseWriter, r *http.Request, op string, fn func(ctx context.Context, tx *sql.Tx) (changed []string, err error)) bool {
	var changed []string
	err := s.writes.Do(r.Context(), func(ctx context.Context, tx *sql.Tx) (err error) {
		changed, err = fn(ctx, tx)
		return err
	})
	if err != nil {
		var ref *refusal
		if errors.As(err, &ref) {
			writeRefusal(w, ref)
			return false
		}
		httpapi.WriteDatabaseError(w, s.log, "bus: "+op, err)
		return false
	}
	for _, id := range changed {
		s.pub.Publish(cockpitapi.StreamEventBus, id)
	}
	return true
}

// handleSend is POST /v1/bus/messages: a JSON array of messages, stored all
// or none, each id at most once.
func (s *service) handleSend(w http.ResponseWriter, r *http.Request) {
	var in []cockpitapi.BusEnvelope
	if !readJSON(w, r, &in) {
		return
	}
	if in == nil {
		writeRefusal(w, bad("the body must be a JSON array of messages"))
		return
	}
	if len(in) == 0 {
		writeRefusal(w, bad("the array has no messages"))
		return
	}
	if len(in) > cockpitapi.BusMaxBatch {
		writeRefusal(w, refuse(http.StatusRequestEntityTooLarge, "too many messages in one request",
			"send at most "+strconv.Itoa(cockpitapi.BusMaxBatch)+" messages per request"))
		return
	}
	p, _ := httpapi.PrincipalFrom(r.Context())
	now := s.now()
	items := make([]sendItem, len(in))
	// Authorise every message before validating any, so a caller that may
	// not act as a machine learns that first (403), whatever else is wrong.
	machines := make([]string, len(in))
	for i, e := range in {
		id, ref := bindMachine(p, e.MachineID)
		if ref != nil {
			writeRefusal(w, withIndex(ref, i))
			return
		}
		machines[i] = id
	}
	for i, e := range in {
		it, ref := checkEnvelope(i, e, machines[i], now)
		if ref != nil {
			writeRefusal(w, ref)
			return
		}
		items[i] = it
	}
	var res sendResult
	if !s.write(w, r, "send", func(ctx context.Context, tx *sql.Tx) ([]string, error) {
		var err error
		res, err = send(ctx, tx, items, now)
		return res.stored, err
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"stored": len(res.stored), "duplicates": res.duplicates})
}

func withIndex(r *refusal, i int) *refusal {
	return &refusal{status: r.status, msg: "messages[" + strconv.Itoa(i) + "]: " + r.msg, hint: r.hint}
}

// checkAction validates the message id and the claimant of a claim, complete
// or release body.
func checkAction(id, agent string) (string, *refusal) {
	if ref := checkID(id); ref != nil {
		return "", ref
	}
	return checkAgent(agent)
}

// handleClaim is POST /v1/bus/claim. The claim is a compare-and-swap: one
// caller wins (200, claimed 1); every other gets 202 with claimed 0 and the
// message's status and claimant. That is what the kit's ClaimBusMessage
// reads as a conflict (client.go: any claimed other than 1).
func (s *service) handleClaim(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.BusClaimRequest
	if !readJSON(w, r, &in) {
		return
	}
	agent, ref := checkAction(in.ID, in.Agent)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	lease := defaultLeaseSeconds
	switch {
	case in.LeaseSeconds < 0 || in.LeaseSeconds > maxLeaseSeconds:
		writeRefusal(w, bad("lease_seconds must be between 1 and %d", maxLeaseSeconds))
		return
	case in.LeaseSeconds > 0:
		lease = in.LeaseSeconds
	}
	p, _ := httpapi.PrincipalFrom(r.Context())
	now := s.now()
	var out claimOutcome
	if !s.write(w, r, "claim", func(ctx context.Context, tx *sql.Tx) ([]string, error) {
		var err error
		out, err = claim(ctx, tx, in.ID, agent, callerMachine(p), time.Duration(lease)*time.Second, now)
		if err == nil && out.claimed {
			return []string{in.ID}, nil
		}
		return nil, err
	}) {
		return
	}
	resp := cockpitapi.BusClaimResponse{Status: out.status, ClaimedBy: out.claimedBy}
	if !out.claimed {
		writeJSON(w, http.StatusAccepted, resp)
		return
	}
	resp.Claimed = 1
	writeJSON(w, http.StatusOK, resp)
}

// handleComplete is POST /v1/bus/complete.
func (s *service) handleComplete(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.BusCompleteRequest
	if !readJSON(w, r, &in) {
		return
	}
	agent, ref := checkAction(in.ID, in.Agent)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	if in.Outcome != statusDone && in.Outcome != statusFailed {
		writeRefusal(w, bad(`outcome must be "done" or "failed"`))
		return
	}
	if len(in.Note) > cockpitapi.BusMaxNoteBytes || !freeText(in.Note) {
		writeRefusal(w, refuse(http.StatusRequestEntityTooLarge, "note is over "+strconv.Itoa(cockpitapi.BusMaxNoteBytes)+" bytes or not text", "send a shorter note"))
		return
	}
	p, _ := httpapi.PrincipalFrom(r.Context())
	now := s.now()
	var out completeOutcome
	if !s.write(w, r, "complete", func(ctx context.Context, tx *sql.Tx) ([]string, error) {
		var err error
		out, err = complete(ctx, tx, in.ID, agent, callerMachine(p), in.Outcome, in.Note, now)
		if err == nil && out.changed {
			return []string{in.ID}, nil
		}
		return nil, err
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": in.ID, "status": out.status})
}

// handleRelease is POST /v1/bus/release.
func (s *service) handleRelease(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.BusReleaseRequest
	if !readJSON(w, r, &in) {
		return
	}
	agent, ref := checkAction(in.ID, in.Agent)
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	p, _ := httpapi.PrincipalFrom(r.Context())
	now := s.now()
	var changed bool
	if !s.write(w, r, "release", func(ctx context.Context, tx *sql.Tx) ([]string, error) {
		var err error
		changed, err = release(ctx, tx, in.ID, agent, callerMachine(p), now)
		if err == nil && changed {
			return []string{in.ID}, nil
		}
		return nil, err
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": in.ID, "status": statusUnread, "released": changed})
}

// handleRead is POST /v1/bus/read: set read_at on the given ids.
func (s *service) handleRead(w http.ResponseWriter, r *http.Request) {
	var in cockpitapi.BusReadRequest
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.IDs) == 0 || len(in.IDs) > cockpitapi.BusMaxReadIDs {
		writeRefusal(w, bad("ids must hold 1 to %d message ids", cockpitapi.BusMaxReadIDs))
		return
	}
	seen := make(map[string]bool, len(in.IDs))
	ids := make([]string, 0, len(in.IDs))
	for _, id := range in.IDs {
		if ref := checkID(id); ref != nil {
			writeRefusal(w, ref)
			return
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	now := s.now()
	var changed []string
	if !s.write(w, r, "read", func(ctx context.Context, tx *sql.Tx) ([]string, error) {
		var err error
		changed, err = markRead(ctx, tx, ids, now)
		return changed, err
	}) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"marked": len(changed), "already_read": len(ids) - len(changed)})
}
