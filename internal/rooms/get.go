package rooms

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The GET routes. They run on the database's read handle (s.db, which has no way
// to write) and never on the write gate, and they call no function of this package
// that writes: a guard test holds this file to that. The states a GET reports are
// derived at the moment of the request (rules.go), including the lapse of a turn,
// which a later write stores. Each reads a few queries, not one snapshot: the store
// offers no read transaction, and a wake event makes a reader fetch again.

// ---- facts of rooms -------------------------------------------------------

// roomSet is the facts deriveRoom needs for one room or for every room, loaded
// together. Its turns are the effective ones.
type roomSet struct {
	now    time.Time                          // when the facts were read
	active map[string]bool                    // a queued or running turn
	failed map[string][]turnRow               // latest turns that failed and were not dismissed
	asks   map[string][]cockpitapi.RoomPrompt // open asks, oldest first
}

// loadRoomSet reads the turns and asks that decide the state of the room, or of
// every room when room is "". It reads only the live and the failed turns, each by
// the index made for it.
func loadRoomSet(ctx context.Context, q queryer, now time.Time, room string) (roomSet, error) {
	set := roomSet{now: now, active: map[string]bool{}, failed: map[string][]turnRow{}, asks: map[string][]cockpitapi.RoomPrompt{}}
	args := []any{}
	// An ask to a room's lead is a prompt of the owner once it no longer waits
	// with the lead, and an ask with an open forward never is (contract 1.7,
	// rules A and C: withLead at now, which settleAsks stores).
	asks := `SELECT a.room_id, a.seq, a.handle FROM rooms_asks a WHERE a.state = 'open' AND NOT ` + forwarded +
		` AND (a.ask_to = '' OR NOT ` + withLead + `)`
	askArgs := leadArgs(now)
	live, failed := qLiveAll, qFailedAll
	if room != "" {
		args, askArgs = append(args, room), append(askArgs, sql.Named("room", room))
		live, failed, asks = qLiveByRoom, qFailedByRoom, asks+` AND a.room_id = @room`
	}
	asks += ` ORDER BY a.room_id, a.seq`
	turns, err := loadTurns(ctx, q, live, args...)
	if err != nil {
		return set, err
	}
	for _, t := range turns {
		switch e := effective(t, now); e.Status {
		case cockpitapi.TurnQueued, cockpitapi.TurnRunning:
			set.active[t.Room] = true
		case cockpitapi.TurnFailed:
			// A turn that lapsed is the seat's latest unless a later turn exists.
			var later int
			if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM rooms_turns WHERE room_id = ? AND handle = ? AND id > ?)`, t.Room, t.Handle, t.ID).Scan(&later); err != nil {
				return set, err
			}
			if later == 0 {
				set.failed[t.Room] = append(set.failed[t.Room], e)
			}
		}
	}
	if failedTurns, err := loadTurns(ctx, q, failed, args...); err != nil {
		return set, err
	} else {
		for _, t := range failedTurns {
			set.failed[t.Room] = append(set.failed[t.Room], t)
		}
	}
	rows, err := q.QueryContext(ctx, asks, askArgs...)
	if err != nil {
		return set, err
	}
	defer rows.Close()
	for rows.Next() {
		var r string
		p := cockpitapi.RoomPrompt{Kind: cockpitapi.PromptAsk}
		if err := rows.Scan(&r, &p.Seq, &p.Seat); err != nil {
			return set, err
		}
		set.asks[r] = append(set.asks[r], p)
	}
	return set, rows.Err()
}

func (set roomSet) facts(x roomRow) roomFacts {
	return roomFacts{Status: x.Status, BudgetBlockedSeat: x.BlockedSeat, Active: set.active[x.ID], OpenAsks: set.asks[x.ID], Failed: set.failed[x.ID]}
}

// membersOf lists the current members of every room, as plain seat infos, by room.
func membersOf(ctx context.Context, q queryer) (map[string][]cockpitapi.SeatInfo, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.room_id, s.handle, COALESCE(s.alias, ''), s.repo, s.machine_id, s.runtime, s.lane
		FROM rooms_members m JOIN rooms_seats s ON s.handle = m.handle WHERE m.left_at IS NULL ORDER BY m.room_id, m.joined_at, m.handle`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]cockpitapi.SeatInfo{}
	for rows.Next() {
		var room string
		var si cockpitapi.SeatInfo
		if err := rows.Scan(&room, &si.Handle, &si.Alias, &si.Repo, &si.MachineID, &si.Runtime, &si.Lane); err != nil {
			return nil, err
		}
		out[room] = append(out[room], si)
	}
	return out, rows.Err()
}

// summary is the room as a list shows it, with its latest discussion as it is at
// the time the set was read (contract 1.8: an ended one too).
func summary(x roomRow, members []cockpitapi.SeatInfo, set roomSet) cockpitapi.RoomSummary {
	state, waiting, _ := deriveRoom(set.facts(x))
	return cockpitapi.RoomSummary{ID: x.ID, Name: x.Name, Purpose: x.Purpose, State: state, Status: x.Status, WaitingReason: waiting,
		MemberCount: len(members), Members: members, Lead: x.Lead, Discussion: discussionWire(x.Disc, set.now)}
}

// listRooms returns the rooms that match where (a condition on rooms_rooms, with
// its args), oldest first.
func (s *service) listRooms(ctx context.Context, where string, args ...any) ([]cockpitapi.RoomSummary, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+roomCols+` FROM rooms_rooms WHERE `+where+` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	var all []roomRow
	for rows.Next() {
		x, err := scanRoom(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	set, err := loadRoomSet(ctx, s.db, s.now(), "")
	if err != nil {
		return nil, err
	}
	members, err := membersOf(ctx, s.db)
	if err != nil {
		return nil, err
	}
	out := make([]cockpitapi.RoomSummary, 0, len(all))
	for _, x := range all {
		out = append(out, summary(x, members[x.ID], set))
	}
	return out, nil
}

// handleList is GET /v1/rooms: the rooms that are not closed (open or paused),
// or with status=closed the closed ones; with seat=<handle> only those the seat
// is a current member of.
func (s *service) handleList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	where := `status <> 'closed'`
	switch q.Get(cockpitapi.QueryStatus) {
	case "":
	case cockpitapi.RoomStatusClosed:
		where = `status = 'closed'`
	default:
		httpapi.WriteError(w, http.StatusBadRequest, "status must be \"closed\" or absent", "")
		return
	}
	var args []any
	if seat := q.Get(cockpitapi.QuerySeat); seat != "" {
		where += ` AND id IN (SELECT room_id FROM rooms_members WHERE handle = ? AND left_at IS NULL)`
		args = append(args, seat)
	}
	list, err := s.listRooms(r.Context(), where, args...)
	if !s.refused(w, "list", err) {
		return
	}
	writeJSON(w, http.StatusOK, cockpitapi.RoomListResponse{Rooms: list})
}

// handleListed is GET /v1/rooms/listed: the rooms a seat may ask to join, those
// the owner listed that are not closed.
func (s *service) handleListed(w http.ResponseWriter, r *http.Request) {
	list, err := s.listRooms(r.Context(), `listed = 1 AND status <> 'closed'`)
	if !s.refused(w, "listed", err) {
		return
	}
	writeJSON(w, http.StatusOK, cockpitapi.RoomListResponse{Rooms: list})
}

// ---- requests ---------------------------------------------------------------

// handleRequests is GET /v1/rooms/requests: the requests, newest first. status
// is a request status or "all" (absent: pending ones); seat limits them to one
// seat's. A pending request older than 24 hours is reported expired.
func (s *service) handleRequests(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	status := q.Get(cockpitapi.QueryStatus)
	switch status {
	case "":
		status = cockpitapi.RequestStatusPending
	case cockpitapi.RequestStatusAll, cockpitapi.RequestStatusPending, cockpitapi.RequestStatusApproved,
		cockpitapi.RequestStatusDenied, cockpitapi.RequestStatusExpired:
	default:
		httpapi.WriteError(w, http.StatusBadRequest, "status must be all, pending, approved, denied or expired", "")
		return
	}
	where, args := `1 = 1`, []any{}
	if seat := q.Get(cockpitapi.QuerySeat); seat != "" {
		where, args = `handle = ?`, append(args, seat)
	}
	rows, err := s.db.QueryContext(r.Context(), `SELECT `+reqCols+`, COALESCE((SELECT name FROM rooms_rooms WHERE id = room_id), '')
		FROM rooms_requests WHERE `+where+` ORDER BY n DESC`, args...)
	if !s.refused(w, "requests", err) {
		return
	}
	defer rows.Close()
	now := s.now()
	out := []cockpitapi.RoomRequestSummary{}
	var ns []int64
	for rows.Next() {
		var x reqRow
		var roomName string
		if err := rows.Scan(&x.N, &x.Handle, &x.Kind, &x.Room, &x.Name, &x.Purpose, &x.Members, &x.Note, &x.Status, &x.Reason,
			&x.Result, &x.CreatedAt, &x.DecidedAt, &roomName); !s.refused(w, "requests", err) {
			return
		}
		x = effectiveRequest(x, now)
		if status == cockpitapi.RequestStatusAll || x.Status == status {
			out = append(out, summarize(x, roomName))
			ns = append(ns, x.N)
		}
	}
	if !s.refused(w, "requests", rows.Err()) {
		return
	}
	_ = rows.Close()
	invites, err := requestInvites(r.Context(), s.db, where, args...)
	if !s.refused(w, "requests", err) {
		return
	}
	for i := range out {
		out[i].Invites = invites[ns[i]]
	}
	writeJSON(w, http.StatusOK, cockpitapi.RoomRequestListResponse{Requests: out})
}

// ---- detail -------------------------------------------------------------------

// handleDetail is GET /v1/rooms/{id}: the room with its members and their
// derived state, its budget, its turns (every turn that is not ended, and the
// cockpitapi.RoomRecentTurns most recently ended), what waits on the owner, and
// its briefing. It writes nothing and moves no cursor.
func (s *service) handleDetail(w http.ResponseWriter, r *http.Request) {
	room, err := loadRoom(r.Context(), s.db, r.PathValue("id"))
	if !s.refused(w, "detail", err) {
		return
	}
	resp, err := s.detail(r.Context(), room, s.now())
	if !s.refused(w, "detail", err) {
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func turnWire(t turnRow) cockpitapi.RoomTurn {
	return cockpitapi.RoomTurn{ID: t.ID, Room: t.Room, Seat: t.Handle, Trigger: t.Trigger, Status: t.Status, Reason: t.Reason,
		TriggerSeq: t.TriggerSeq, RequestedAt: t.Requested, StartedAt: t.Started, EndedAt: t.Ended}
}

func (s *service) detail(ctx context.Context, room roomRow, now time.Time) (cockpitapi.RoomDetailResponse, error) {
	var resp cockpitapi.RoomDetailResponse
	set, err := loadRoomSet(ctx, s.db, now, room.ID)
	if err != nil {
		return resp, err
	}
	// The turns to show: every live one and the newest ended ones, read in one statement
	// (one snapshot), so that a turn that ends meanwhile is not listed twice.
	shown, err := loadTurns(ctx, s.db, qShownByRoom, room.ID, room.ID, cockpitapi.RoomRecentTurns)
	if err != nil {
		return resp, err
	}
	turns := make([]turnRow, 0, len(shown))
	for _, t := range shown {
		turns = append(turns, effective(t, now))
	}
	slices.SortFunc(turns, func(a, b turnRow) int { return int(a.ID - b.ID) })
	failed := map[string]bool{}
	for _, t := range set.failed[room.ID] {
		failed[t.Handle] = true
	}

	rows, err := s.db.QueryContext(ctx, `SELECT m.muted, m.doing, COALESCE(m.doing_at, ''), COALESCE(rl.last_claim_at, ''), `+seatColsAs("s")+`
		FROM rooms_members m JOIN rooms_seats s ON s.handle = m.handle LEFT JOIN rooms_relays rl ON rl.machine_id = s.machine_id
		WHERE m.room_id = ? AND m.left_at IS NULL ORDER BY m.joined_at, m.handle`, room.ID)
	if err != nil {
		return resp, err
	}
	defer rows.Close()
	var plain []cockpitapi.SeatInfo
	for rows.Next() {
		var (
			muted                     bool
			doing, doingAt, lastClaim string
			seat                      seatRow
		)
		if err := rows.Scan(append([]any{&muted, &doing, &doingAt, &lastClaim}, seat.dests()...)...); err != nil {
			return resp, err
		}
		f := seatFacts{Wake: seat.WakeKind, Muted: muted, HasSession: seat.hasSession(), Failed: failed[seat.Handle],
			LastClaim: parseStamp(lastClaim), LastChecked: parseStamp(seat.LastChecked)}
		for _, t := range turns {
			if t.Handle == seat.Handle {
				f.Running = f.Running || t.Status == cockpitapi.TurnRunning
				f.Queued = f.Queued || t.Status == cockpitapi.TurnQueued
			}
		}
		si := seatInfo(seat)
		plain = append(plain, si)
		si.State, si.StateDetail = deriveSeat(f, now)
		si.WakeKind, si.Doing, si.DoingAt = seat.WakeKind, doing, doingAt
		if until := parseStamp(seat.BusyUntil); until.After(now) {
			si.BusyUntil = seat.BusyUntil
		}
		resp.Members = append(resp.Members, si)
	}
	if err := rows.Err(); err != nil {
		return resp, err
	}
	_, _, resp.Prompts = deriveRoom(set.facts(room))
	resp.Room = summary(room, plain, set)
	resp.Brief = briefOf(room)
	resp.TurnBudget, resp.TurnsUsed, resp.LastSeq = &room.Budget, &room.Used, room.LastSeq
	for _, t := range turns {
		resp.Turns = append(resp.Turns, turnWire(t))
	}
	// The room's invites that are pending or open, never with a code.
	invites, err := loadInvites(ctx, s.db, `room_id = ? AND status IN ('pending', 'open')`, room.ID)
	if err != nil {
		return resp, err
	}
	for _, x := range invites {
		if v := view(x, now); v.Status == cockpitapi.InvitePending || v.Status == cockpitapi.InviteOpen {
			resp.Invites = append(resp.Invites, v)
		}
	}
	return resp, nil
}

// ---- messages -----------------------------------------------------------------

// wholeNumber parses a query value that is a whole number of at least min.
func wholeNumber(q url.Values, key string, min int) (n int, present bool, err error) {
	if !q.Has(key) {
		return 0, false, nil
	}
	n, err = strconv.Atoi(q.Get(key))
	if err != nil || n < min {
		return 0, true, bad("%s must be a whole number of at least %d", key, min)
	}
	return n, true, nil
}

// handleMessages is GET /v1/rooms/{id}/messages: the transcript, newest page by
// default, or the messages after since_seq (oldest first), or the page before
// before_seq; limit is 1 to cockpitapi.RoomMessagesMaxLimit (default
// cockpitapi.RoomMessagesDefaultLimit). Nothing moves a read cursor.
func (s *service) handleMessages(w http.ResponseWriter, r *http.Request) {
	ctx, now := r.Context(), s.now()
	q := r.URL.Query()
	limit, present, err := wholeNumber(q, cockpitapi.QueryLimit, 1)
	if err == nil && !present {
		limit = cockpitapi.RoomMessagesDefaultLimit
	}
	if err == nil && limit > cockpitapi.RoomMessagesMaxLimit {
		err = bad("limit must be 1 to %d", cockpitapi.RoomMessagesMaxLimit)
	}
	since, hasSince, err2 := wholeNumber(q, cockpitapi.QuerySinceSeq, 0)
	before, hasBefore, err3 := wholeNumber(q, cockpitapi.QueryBeforeSeq, 0)
	switch {
	case err != nil:
	case err2 != nil:
		err = err2
	case err3 != nil:
		err = err3
	case hasSince && hasBefore:
		err = bad("send since_seq or before_seq, not both")
	}
	if !s.refused(w, "messages", err) {
		return
	}
	room, err := loadRoom(ctx, s.db, r.PathValue("id"))
	if !s.refused(w, "messages", err) {
		return
	}
	var msgs []msgRow
	switch {
	case hasSince:
		msgs, err = loadMessages(ctx, s.db, `SELECT `+msgCols+` FROM rooms_messages WHERE room_id = ? AND seq > ? ORDER BY seq LIMIT ?`, room.ID, since, limit)
	case hasBefore:
		msgs, err = loadMessages(ctx, s.db, `SELECT `+msgCols+` FROM rooms_messages WHERE room_id = ? AND seq < ? ORDER BY seq DESC LIMIT ?`, room.ID, before, limit)
		slices.Reverse(msgs)
	default:
		msgs, err = loadMessages(ctx, s.db, `SELECT `+msgCols+` FROM rooms_messages WHERE room_id = ? ORDER BY seq DESC LIMIT ?`, room.ID, limit)
		slices.Reverse(msgs)
	}
	if !s.refused(w, "messages", err) {
		return
	}
	recs, err := records(ctx, s.db, s.now(), room.ID, msgs, false)
	if !s.refused(w, "messages", err) {
		return
	}
	resp := cockpitapi.RoomMessagesResponse{Messages: recs, LastSeq: room.LastSeq}
	if n := len(msgs); n > 0 {
		resp.LastSeq = max(resp.LastSeq, msgs[n-1].Seq) // the room row was read before the page
	}
	if resp.Messages == nil {
		resp.Messages = []cockpitapi.RoomMessageRecord{}
	}
	if !hasSince && len(msgs) > 0 {
		resp.HasMoreBefore = msgs[0].Seq > 1
	}
	// The turns the page refers to.
	seen := map[int64]bool{}
	for _, m := range msgs {
		if m.TurnID != 0 && !seen[m.TurnID] {
			seen[m.TurnID] = true
			t, err := loadTurn(ctx, s.db, m.TurnID)
			if !s.refused(w, "messages", err) {
				return
			}
			resp.Turns = append(resp.Turns, turnWire(effective(t, now)))
		}
	}
	slices.SortFunc(resp.Turns, func(a, b cockpitapi.RoomTurn) int { return int(a.ID - b.ID) })
	writeJSON(w, http.StatusOK, resp)
}
