package approvals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// enrolment is one stored enrolment as its row holds it.
type enrolment struct {
	in          cockpitapi.EnrolmentIntent
	state       string // the stored state: 'open' may read expired
	receivedAt  string
	openUntilNs int64
	completedAt sql.NullString
	completion  *cockpitapi.EnrolmentCompletion
}

const enrolmentCols = `enrolment_id, machine_id, label, rp_id, reg_challenge, pop_challenge, created_at,
	expires_at, received_at, open_until_ns, state, completed_at, completion`

func loadEnrolment(ctx context.Context, q querier, id string) (enrolment, error) {
	var e enrolment
	var completion sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT `+enrolmentCols+` FROM approvals_enrolments WHERE enrolment_id = ?`, id).Scan(
		&e.in.EnrolmentID, &e.in.MachineID, &e.in.Label, &e.in.RPID, &e.in.RegChallenge, &e.in.PopChallenge,
		&e.in.CreatedAt, &e.in.ExpiresAt, &e.receivedAt, &e.openUntilNs, &e.state, &e.completedAt, &completion); err != nil {
		return enrolment{}, err
	}
	if completion.Valid {
		e.completion = &cockpitapi.EnrolmentCompletion{}
		if err := json.Unmarshal([]byte(completion.String), e.completion); err != nil {
			return enrolment{}, fmt.Errorf("approvals: stored completion: %w", err)
		}
	}
	return e, nil
}

// readState is the enrolment's state as a read of now reports it.
func (e enrolment) readState(now time.Time) string {
	if e.state == cockpitapi.EnrolmentOpen && now.UnixNano() >= e.openUntilNs {
		return cockpitapi.EnrolmentExpired
	}
	return e.state
}

func (e enrolment) wire(now time.Time) cockpitapi.Enrolment {
	return cockpitapi.Enrolment{EnrolmentIntent: e.in, State: e.readState(now), ReceivedAt: e.receivedAt,
		CompletedAt: e.completedAt.String, Completion: e.completion}
}

// handleEnrol is POST /v1/approval-enrolments: the machine tier only (the
// admin token is 403), the body, the binding, the shape, then the state.
func (s *service) handleEnrol(w http.ResponseWriter, r *http.Request) {
	p, _ := httpapi.PrincipalFrom(r.Context())
	if ref := notAdmin(p); ref != nil {
		writeRefusal(w, ref)
		return
	}
	var in cockpitapi.EnrolmentIntent
	if !readObject(w, r, &in) {
		return
	}
	if ref := bindMachine(p, in.MachineID); ref != nil {
		writeRefusal(w, ref)
		return
	}
	now := s.now()
	switch {
	case !auth.ValidMachineID(in.MachineID):
		writeRefusal(w, machineIDRefusal())
		return
	case in.Validate() != nil:
		writeRefusal(w, shapeRefusal(in.Validate()))
		return
	case tooFarAhead(in.ExpiresAt, now, cockpitapi.EnrolmentMaxTTLSeconds):
		writeRefusal(w, refuse(http.StatusBadRequest,
			"expires_at: want at most "+strconv.Itoa(cockpitapi.EnrolmentMaxTTLSeconds)+" seconds after the server's clock", "check the machine's clock"))
		return
	}
	var out cockpitapi.Enrolment
	created := false
	if !s.write(w, r, "enrol", func(ctx context.Context, tx *sql.Tx) error {
		// a: an enrolment id the server holds.
		old, err := loadEnrolment(ctx, tx, in.EnrolmentID)
		switch {
		case err == nil:
			if old.in != in {
				return refuse(http.StatusConflict, "the server holds another enrollment with this enrolment_id", "a new enrollment needs a new enrolment_id")
			}
			out = old.wire(now)
			return nil
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		// b: either challenge equal to either challenge of another enrolment.
		var one int
		switch err := tx.QueryRowContext(ctx, `SELECT 1 FROM approvals_enrolments
			WHERE reg_challenge IN (?, ?) OR pop_challenge IN (?, ?) LIMIT 1`,
			in.RegChallenge, in.PopChallenge, in.RegChallenge, in.PopChallenge).Scan(&one); {
		case err == nil:
			return refuse(http.StatusConflict, "another enrollment holds one of these challenges", "a new enrollment needs new challenges")
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		// c: open now, of this machine.
		var open int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM approvals_enrolments
			WHERE machine_id = ? AND state = 'open' AND open_until_ns > ?`, in.MachineID, now.UnixNano()).Scan(&open); err != nil {
			return err
		}
		if open >= cockpitapi.EnrolmentMaxOpenPerMachine {
			return refuse(http.StatusConflict, "this machine already has an open enrollment", "finish it on the phone, or wait until its link runs out (at most "+strconv.Itoa(cockpitapi.EnrolmentMaxTTLSeconds/60)+" minutes), then try again")
		}
		// d: stored new enrolments of this machine in the last hour.
		var n int
		var oldest sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), MIN(received_ns) FROM approvals_enrolments
			WHERE machine_id = ? AND received_ns > ?`, in.MachineID, now.Add(-time.Hour).UnixNano()).Scan(&n, &oldest); err != nil {
			return err
		}
		if n >= cockpitapi.EnrolmentMaxPerHour {
			wait := retryAfter(oldest.Int64, now)
			ref := refuse(http.StatusTooManyRequests, "this machine reached "+strconv.Itoa(cockpitapi.EnrolmentMaxPerHour)+" enrollments in an hour", tryAgainIn(wait))
			ref.retryAfter = wait
			return ref
		}
		until := lifeEnd(in.ExpiresAt, now, cockpitapi.EnrolmentMaxTTLSeconds)
		if _, err := tx.ExecContext(ctx, `INSERT INTO approvals_enrolments (enrolment_id, machine_id, label, rp_id,
			reg_challenge, pop_challenge, created_at, expires_at, received_at, received_ns, open_until_ns, state)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open')`,
			in.EnrolmentID, in.MachineID, in.Label, in.RPID, in.RegChallenge, in.PopChallenge, in.CreatedAt,
			in.ExpiresAt, stamp(now), now.UnixNano(), until.UnixNano()); err != nil {
			return err
		}
		stored, err := loadEnrolment(ctx, tx, in.EnrolmentID)
		if err != nil {
			return err
		}
		out, created = stored.wire(now), true
		return nil
	}) {
		return
	}
	if !created {
		httpapi.WriteJSON(w, http.StatusOK, out)
		return
	}
	s.log.Info("approvals: enrollment stored", "enrolment_id", out.EnrolmentID, "machine_id", out.MachineID, "state", out.State)
	httpapi.WriteJSON(w, http.StatusCreated, out)
}

// tryAgainIn is the hint of the hourly enrollment limit: opskit prints it at the
// terminal, where no header is seen, so it says the Retry-After wait itself, in
// whole minutes rounded up.
func tryAgainIn(seconds int) string {
	m := (seconds + 59) / 60
	if m == 1 {
		return "try again in 1 minute"
	}
	return "try again in " + strconv.Itoa(m) + " minutes"
}

// findEnrolment loads the path's enrolment, answering 404 or a database
// error itself.
func (s *service) findEnrolment(w http.ResponseWriter, r *http.Request) (enrolment, bool) {
	e, err := loadEnrolment(r.Context(), s.db, r.PathValue("id"))
	switch {
	case errors.Is(err, sql.ErrNoRows):
		writeRefusal(w, notFound())
		return enrolment{}, false
	case err != nil:
		httpapi.WriteDatabaseError(w, s.log, "approvals: read enrollment", err)
		return enrolment{}, false
	}
	return e, true
}

// handleGetEnrolment is GET /v1/approval-enrolments/{id}.
func (s *service) handleGetEnrolment(w http.ResponseWriter, r *http.Request) {
	e, ok := s.findEnrolment(w, r)
	if !ok {
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, e.wire(s.now()))
}

// handleComplete is POST /v1/approval-enrolments/{id}/complete: person tier,
// 404, 400, then 409 unless the enrolment reads open now.
func (s *service) handleComplete(w http.ResponseWriter, r *http.Request) {
	e, ok := s.findEnrolment(w, r)
	if !ok {
		return
	}
	var c cockpitapi.EnrolmentCompletion
	if !readObject(w, r, &c) {
		return
	}
	if err := c.Validate(); err != nil {
		writeRefusal(w, shapeRefusal(err))
		return
	}
	if c.Transports == nil {
		c.Transports = []string{} // absent or null is stored and returned as []
	}
	blob, err := json.Marshal(c)
	if err != nil {
		httpapi.WriteError(w, http.StatusInternalServerError, "internal server error", "")
		return
	}
	now := s.now()
	id := e.in.EnrolmentID
	var out cockpitapi.Enrolment
	if !s.write(w, r, "complete", func(ctx context.Context, tx *sql.Tx) error {
		e, err := loadEnrolment(ctx, tx, id)
		if err != nil {
			return err
		}
		if st := e.readState(now); st != cockpitapi.EnrolmentOpen {
			return refuse(http.StatusConflict, "the enrollment is "+st+", not open", "start again at the machine's terminal")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE approvals_enrolments SET state = 'completed', completed_at = ?, completion = ?
			WHERE enrolment_id = ?`, stamp(now), string(blob), id); err != nil {
			return err
		}
		if e, err = loadEnrolment(ctx, tx, id); err != nil {
			return err
		}
		out = e.wire(now)
		return nil
	}) {
		return
	}
	s.log.Info("approvals: enrollment completed by a person", "enrolment_id", id)
	httpapi.WriteJSON(w, http.StatusOK, out)
}
