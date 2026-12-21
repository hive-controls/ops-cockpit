package approvals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// querier is what a read needs: the database outside a transaction, or the
// transaction of a write.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// request is one stored request as its row holds it.
type request struct {
	up             cockpitapi.ApprovalUpload
	uploader       string
	state          string // the stored state: 'pending' may read expired
	receivedAt     string
	pendingUntilNs int64
	decidedAt      sql.NullString
	reason         sql.NullString
	assertion      *cockpitapi.ApprovalAssertion
	statuses       []cockpitapi.ApprovalStatus
}

// requestCols reads a row and its statuses in one statement, so a read never
// sees a status without the move it made, or the reverse.
const requestCols = `r.request_id, r.machine_id, r.uploader, r.approval_code, r.challenge, r.command_digest,
	r.command_text, r.created_at, r.expires_at, r.folder, r.harness, r.repo_name, r.rules, r.session_hint,
	r.rp_id, r.credential_ids, r.received_at, r.pending_until_ns, r.state, r.decided_at, r.reason,
	r.assertion_authenticator_data, r.assertion_client_data_json, r.assertion_credential_id,
	r.assertion_signature, r.assertion_user_handle,
	(SELECT json_group_array(json_object('at', s.at, 'check', s.check_name, 'state', s.state))
	   FROM (SELECT at, check_name, state FROM approvals_statuses WHERE request_id = r.request_id ORDER BY n) AS s)`

func scanRequest(row interface{ Scan(...any) error }) (request, error) {
	var q request
	var rules, credentialIDs, statuses string
	var ad, cd, ci, sg, uh sql.NullString
	if err := row.Scan(&q.up.RequestID, &q.up.MachineID, &q.uploader, &q.up.ApprovalCode, &q.up.Challenge,
		&q.up.CommandDigest, &q.up.CommandText, &q.up.CreatedAt, &q.up.ExpiresAt, &q.up.Folder, &q.up.Harness,
		&q.up.RepoName, &rules, &q.up.SessionHint, &q.up.RPID, &credentialIDs, &q.receivedAt, &q.pendingUntilNs, &q.state, &q.decidedAt,
		&q.reason, &ad, &cd, &ci, &sg, &uh, &statuses); err != nil {
		return request{}, err
	}
	if err := json.Unmarshal([]byte(rules), &q.up.Rules); err != nil {
		return request{}, fmt.Errorf("approvals: stored rules: %w", err)
	}
	// credential_ids is the upload's array as sent, in its order; a row stored
	// before contract 1.10 holds [] (migration 0002), never null.
	if err := json.Unmarshal([]byte(credentialIDs), &q.up.CredentialIDs); err != nil {
		return request{}, fmt.Errorf("approvals: stored credential_ids: %w", err)
	}
	if q.up.CredentialIDs == nil {
		q.up.CredentialIDs = []string{}
	}
	if err := json.Unmarshal([]byte(statuses), &q.statuses); err != nil {
		return request{}, fmt.Errorf("approvals: stored statuses: %w", err)
	}
	if ci.Valid {
		q.assertion = &cockpitapi.ApprovalAssertion{AuthenticatorData: ad.String, ClientDataJSON: cd.String,
			CredentialID: ci.String, Signature: sg.String, UserHandle: uh.String}
	}
	return q, nil
}

func loadRequest(ctx context.Context, q querier, id string) (request, error) {
	return scanRequest(q.QueryRowContext(ctx, `SELECT `+requestCols+` FROM approvals_requests AS r WHERE r.request_id = ?`, id))
}

// readState is the request's state as a read of now reports it (the time
// rule), and its decided_at.
func (q request) readState(now time.Time) (state, decidedAt string) {
	if q.state == cockpitapi.ApprovalStatePending {
		if now.UnixNano() >= q.pendingUntilNs {
			return cockpitapi.ApprovalStateExpired, stamp(time.Unix(0, q.pendingUntilNs))
		}
		return cockpitapi.ApprovalStatePending, ""
	}
	return q.state, q.decidedAt.String
}

func (q request) approval(now time.Time) cockpitapi.Approval {
	state, decided := q.readState(now)
	a := cockpitapi.Approval{
		ApprovalUpload: q.up,
		State:          state,
		DecidedAt:      decided,
		Reason:         q.reason.String,
		Assertion:      q.assertion,
		MachineStatus:  q.statuses,
		ReceivedAt:     q.receivedAt,
		Uploader:       q.uploader,
	}
	if a.MachineStatus == nil {
		a.MachineStatus = []cockpitapi.ApprovalStatus{}
	}
	return a
}

// bindUpload is step 3 of an upload: the binding, which also sets the
// uploader. A machine token uploads for its own id only. The admin token
// uploads only for an id that holds no machine token at this moment; when the
// server cannot tell, the id counts as holding one.
func (s *service) bindUpload(ctx context.Context, p auth.Principal, machineID string) (string, *refusal) {
	switch p.Kind {
	case auth.KindMachine:
		if ref := bindMachine(p, machineID); ref != nil {
			return "", ref
		}
		return cockpitapi.ApprovalUploaderMachine, nil
	case auth.KindAdmin:
		holds := true
		if s.tokens != nil {
			var err error
			if holds, err = s.tokens.HoldsMachineToken(ctx, machineID); err != nil {
				s.log.Warn("approvals: could not tell whether a machine id holds a token; the admin upload is refused", "err", err)
				holds = true
			}
		}
		if holds {
			return "", refuse(http.StatusForbidden, "forbidden", "this machine id holds a machine token, or the server cannot tell: only that machine's own token may upload for it")
		}
		return cockpitapi.ApprovalUploaderAdmin, nil
	}
	return "", refuse(http.StatusForbidden, "forbidden", "only a machine token, or the admin token for a machine id with no token, may upload")
}

// handleUpload is POST /v1/approvals (routes.go RouteApprovals, steps 1 to 5).
func (s *service) handleUpload(w http.ResponseWriter, r *http.Request) {
	p, _ := httpapi.PrincipalFrom(r.Context()) // step 1 is the router's machine tier
	var up cockpitapi.ApprovalUpload
	if !readObject(w, r, &up) { // step 2
		return
	}
	uploader, ref := s.bindUpload(r.Context(), p, up.MachineID) // step 3
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	now := s.now()
	switch { // step 4
	case !auth.ValidMachineID(up.MachineID):
		writeRefusal(w, machineIDRefusal())
		return
	case up.Validate() != nil:
		writeRefusal(w, shapeRefusal(up.Validate()))
		return
	case tooFarAhead(up.ExpiresAt, now, cockpitapi.ApprovalMaxTTLSeconds):
		writeRefusal(w, refuse(http.StatusBadRequest,
			"expires_at: want at most "+strconv.Itoa(cockpitapi.ApprovalMaxTTLSeconds)+" seconds after the server's clock", "check the machine's clock"))
		return
	}
	rules, err := json.Marshal(up.Rules)
	if err != nil {
		httpapi.WriteError(w, http.StatusInternalServerError, "internal server error", "")
		return
	}
	credentialIDs, err := json.Marshal(up.CredentialIDs) // Validate: 1 to 16 entries, so never null
	if err != nil {
		httpapi.WriteError(w, http.StatusInternalServerError, "internal server error", "")
		return
	}
	var out cockpitapi.Approval
	var until time.Time
	created := false
	if !s.write(w, r, "upload", func(ctx context.Context, tx *sql.Tx) error {
		// 5a: a request id the server holds.
		old, err := loadRequest(ctx, tx, up.RequestID)
		switch {
		case err == nil:
			if !reflect.DeepEqual(old.up, up) {
				return refuse(http.StatusConflict, "the server holds another request with this request_id", "a new request needs a new request_id")
			}
			out = old.approval(now) // a retry: nothing changes or counts
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		// 5b: one challenge is never on two requests.
		var one int
		switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM approvals_requests WHERE challenge = ?`, up.Challenge).Scan(&one); {
		case err == nil:
			return refuse(http.StatusConflict, "another request holds this challenge", "a new request needs a new challenge")
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		// 5c: pending now, of this machine id and this uploader.
		var pending int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals_requests
			WHERE machine_id = ? AND uploader = ? AND state = 'pending' AND pending_until_ns > ?`,
			up.MachineID, uploader, now.UnixNano()).Scan(&pending); err != nil {
			return err
		}
		if pending >= cockpitapi.ApprovalMaxPendingPerMachine {
			return refuse(http.StatusConflict, "this machine already has "+strconv.Itoa(pending)+" pending requests",
				"wait until one is decided or expires")
		}
		// 5d: stored new requests in the last hour, of this machine id and uploader.
		var n int
		var oldest sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), MIN(received_ns) FROM approvals_requests
			WHERE machine_id = ? AND uploader = ? AND received_ns > ?`,
			up.MachineID, uploader, now.Add(-time.Hour).UnixNano()).Scan(&n, &oldest); err != nil {
			return err
		}
		if n >= cockpitapi.ApprovalMaxPerHour {
			ref := refuse(http.StatusTooManyRequests, "this machine reached "+strconv.Itoa(cockpitapi.ApprovalMaxPerHour)+" requests in an hour", "retry after the Retry-After seconds")
			ref.retryAfter = retryAfter(oldest.Int64, now)
			return ref
		}
		until = lifeEnd(up.ExpiresAt, now, cockpitapi.ApprovalMaxTTLSeconds)
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals_requests (request_id, machine_id, uploader,
			approval_code, challenge, command_digest, command_text, created_at, expires_at, folder, harness,
			repo_name, rules, session_hint, rp_id, credential_ids, received_at, received_ns, pending_until_ns, state)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending')`,
			up.RequestID, up.MachineID, uploader, up.ApprovalCode, up.Challenge, up.CommandDigest, up.CommandText,
			up.CreatedAt, up.ExpiresAt, up.Folder, up.Harness, up.RepoName, string(rules), up.SessionHint,
			up.RPID, string(credentialIDs), stamp(now), now.UnixNano(), until.UnixNano()); err != nil {
			return err
		}
		stored, err := loadRequest(ctx, tx, up.RequestID)
		if err != nil {
			return err
		}
		out, created = stored.approval(now), true
		return nil
	}) {
		return
	}
	if !created {
		httpapi.WriteJSON(w, http.StatusOK, out)
		return
	}
	s.log.Info("approvals: request stored", "request_id", out.RequestID, "machine_id", out.MachineID,
		"uploader", out.Uploader, "state", out.State)
	s.publish(out.RequestID)
	s.notifyWaiting(out, until, now)
	httpapi.WriteJSON(w, http.StatusCreated, out)
}

// handleList is GET /v1/approvals: the tier (router), then the query.
func (s *service) handleList(w http.ResponseWriter, r *http.Request) {
	v := r.URL.Query()
	one := func(name string) (string, bool, *refusal) {
		vals, ok := v[name]
		if !ok {
			return "", false, nil
		}
		if len(vals) != 1 {
			return "", true, refuse(http.StatusBadRequest, name+": give it at most once", "")
		}
		return vals[0], true, nil
	}
	where, args := "1", []any{}
	now := s.now()
	machine, has, ref := one(cockpitapi.QueryMachineID)
	if ref == nil && has {
		if !auth.ValidMachineID(machine) {
			ref = refuse(http.StatusBadRequest, cockpitapi.QueryMachineID+": want "+auth.MachineIDRule, "")
		} else {
			where, args = where+" AND r.machine_id = ?", append(args, machine)
		}
	}
	if ref == nil {
		var state string
		state, has, ref = one(cockpitapi.QueryState)
		if ref == nil && has {
			switch state {
			case cockpitapi.ApprovalListPending:
				where, args = where+" AND r.state = 'pending' AND r.pending_until_ns > ?", append(args, now.UnixNano())
			case cockpitapi.ApprovalListDecided:
				where, args = where+" AND NOT (r.state = 'pending' AND r.pending_until_ns > ?)", append(args, now.UnixNano())
			case cockpitapi.ApprovalListAll:
			default:
				ref = refuse(http.StatusBadRequest, cockpitapi.QueryState+": want pending, decided or all", "")
			}
		}
	}
	limit := cockpitapi.ApprovalListDefaultLimit
	if ref == nil {
		var raw string
		raw, has, ref = one(cockpitapi.QueryLimit)
		if ref == nil && has {
			n, err := strconv.Atoi(raw)
			if err != nil || raw[0] == '+' || n < 1 || n > cockpitapi.ApprovalListMaxLimit {
				ref = refuse(http.StatusBadRequest, cockpitapi.QueryLimit+": want an integer from 1 to "+strconv.Itoa(cockpitapi.ApprovalListMaxLimit), "")
			} else {
				limit = n
			}
		}
	}
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT `+requestCols+` FROM approvals_requests AS r WHERE `+where+
		` ORDER BY r.received_ns DESC, r.seq DESC LIMIT ?`, append(args, limit)...)
	if err != nil {
		httpapi.WriteDatabaseError(w, s.log, "approvals: list", err)
		return
	}
	defer rows.Close()
	out := cockpitapi.ApprovalListResponse{Approvals: []cockpitapi.Approval{}}
	for rows.Next() {
		q, err := scanRequest(rows)
		if err != nil {
			httpapi.WriteDatabaseError(w, s.log, "approvals: list", err)
			return
		}
		out.Approvals = append(out.Approvals, q.approval(now))
	}
	if err := rows.Err(); err != nil {
		httpapi.WriteDatabaseError(w, s.log, "approvals: list", err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// handleGet is GET /v1/approvals/{id}: the tier (router), then 404.
func (s *service) handleGet(w http.ResponseWriter, r *http.Request) {
	q, ok := s.find(w, r)
	if !ok {
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, q.approval(s.now()))
}

// find loads the path's request, answering 404 or a database error itself.
func (s *service) find(w http.ResponseWriter, r *http.Request) (request, bool) {
	q, err := loadRequest(r.Context(), s.db, r.PathValue("id"))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeRefusal(w, notFound())
		return request{}, false
	case err != nil:
		httpapi.WriteDatabaseError(w, s.log, "approvals: read", err)
		return request{}, false
	}
	return q, true
}

// decide is the common part of approve and deny, after the tier (the
// router's person tier), the 404 and the body: the state check and the move
// in one transaction, so the first decision wins.
func (s *service) decide(w http.ResponseWriter, r *http.Request, id, to string, set func(ctx context.Context, tx *sql.Tx, decidedAt string) error) {
	now := s.now()
	var out cockpitapi.Approval
	if !s.write(w, r, to, func(ctx context.Context, tx *sql.Tx) error {
		q, err := loadRequest(ctx, tx, id)
		if err != nil {
			return err // the 404 was checked; no row is ever deleted
		}
		if st, _ := q.readState(now); st != cockpitapi.ApprovalStatePending {
			return refuse(http.StatusConflict, "the request is "+st+", not pending", "read the request: the first decision stands")
		}
		if err := set(ctx, tx, stamp(now)); err != nil {
			return err
		}
		if q, err = loadRequest(ctx, tx, id); err != nil {
			return err
		}
		out = q.approval(now)
		return nil
	}) {
		return
	}
	s.log.Info("approvals: request decided by a person", "request_id", id, "state", out.State)
	s.publish(id)
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// handleApprove is POST /v1/approvals/{id}/approve: person tier, 404, 400, 409.
func (s *service) handleApprove(w http.ResponseWriter, r *http.Request) {
	q, ok := s.find(w, r)
	if !ok {
		return
	}
	var a cockpitapi.ApprovalAssertion
	if !readObject(w, r, &a) {
		return
	}
	if err := a.Validate(); err != nil {
		writeRefusal(w, shapeRefusal(err))
		return
	}
	var uh any
	if a.UserHandle != "" {
		uh = a.UserHandle
	}
	s.decide(w, r, q.up.RequestID, cockpitapi.ApprovalStateApproved, func(ctx context.Context, tx *sql.Tx, at string) error {
		_, err := tx.ExecContext(ctx, `UPDATE approvals_requests SET state = 'approved', decided_at = ?,
			assertion_authenticator_data = ?, assertion_client_data_json = ?, assertion_credential_id = ?,
			assertion_signature = ?, assertion_user_handle = ? WHERE request_id = ?`,
			at, a.AuthenticatorData, a.ClientDataJSON, a.CredentialID, a.Signature, uh, q.up.RequestID)
		return err
	})
}

// handleDeny is POST /v1/approvals/{id}/deny: the same checks as approve.
func (s *service) handleDeny(w http.ResponseWriter, r *http.Request) {
	q, ok := s.find(w, r)
	if !ok {
		return
	}
	var d cockpitapi.ApprovalDenyRequest
	if !readObject(w, r, &d) {
		return
	}
	if err := d.Validate(); err != nil {
		writeRefusal(w, shapeRefusal(err))
		return
	}
	var reason any
	if d.Reason != "" {
		reason = d.Reason
	}
	s.decide(w, r, q.up.RequestID, cockpitapi.ApprovalStateDenied, func(ctx context.Context, tx *sql.Tx, at string) error {
		_, err := tx.ExecContext(ctx, `UPDATE approvals_requests SET state = 'denied', decided_at = ?, reason = ? WHERE request_id = ?`,
			at, reason, q.up.RequestID)
		return err
	})
}

// handleStatus is POST /v1/approvals/{id}/status: the machine tier only, 404,
// the binding, the body, then the state.
func (s *service) handleStatus(w http.ResponseWriter, r *http.Request) {
	p, _ := httpapi.PrincipalFrom(r.Context())
	if ref := notAdmin(p); ref != nil {
		writeRefusal(w, ref)
		return
	}
	q, ok := s.find(w, r)
	if !ok {
		return
	}
	if ref := bindMachine(p, q.up.MachineID); ref != nil {
		writeRefusal(w, ref)
		return
	}
	var st cockpitapi.ApprovalStatus
	if !readObject(w, r, &st) {
		return
	}
	if err := st.Validate(); err != nil {
		writeRefusal(w, shapeRefusal(err))
		return
	}
	now := s.now()
	id := q.up.RequestID
	var from string
	moved := false
	if !s.write(w, r, "status", func(ctx context.Context, tx *sql.Tx) error {
		q, err := loadRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		from, _ = q.readState(now)
		if st.State == from {
			return nil // a retry: the first status stands
		}
		if !cockpitapi.ApprovalMoveAllowed(from, st.State, cockpitapi.ApprovalByMachine) {
			return refuse(http.StatusConflict, "the request is "+from+"; the machine may not move it to "+st.State,
				"the server's record differs from the machine's")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals_statuses (request_id, n, at, state, check_name)
			VALUES (?, (SELECT COUNT(*) + 1 FROM approvals_statuses WHERE request_id = ?), ?, ?, ?)`,
			id, id, st.At, st.State, st.Check); err != nil {
			return err
		}
		if from == cockpitapi.ApprovalStatePending {
			_, err = tx.ExecContext(ctx, `UPDATE approvals_requests SET state = ?, decided_at = ? WHERE request_id = ?`, st.State, stamp(now), id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE approvals_requests SET state = ? WHERE request_id = ?`, st.State, id)
		}
		moved = err == nil
		return err
	}) {
		return
	}
	if moved {
		s.log.Info("approvals: request moved by its machine", "request_id", id, "from", from, "to", st.State, "check", st.Check)
		s.publish(id)
	}
	w.WriteHeader(http.StatusNoContent)
}
