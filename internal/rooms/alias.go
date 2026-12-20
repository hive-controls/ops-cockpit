package rooms

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Aliases (contract 1.8, capability rooms.alias). A seat's alias is the name
// others see next to its handle; only the handle is a mention name. The owner sets
// or clears it with set_alias, and a take sets it (seats.go). Every alias that is
// set, by either, follows the same rules, in checkAlias: the handle rule (400),
// cockpitapi.AliasPassesFor, the contract's one rule for an alias that passes for
// a reserved name (400) or for the handle of another seat or of an open invite
// (409), and nameFree (409 for a name another seat or an open invite holds). An
// alias the seat already has is never judged again. A change writes one line in
// each room of the seat that is not closed (aliasChanged).

// applySetAlias is the owner action set_alias, with the checks in the contract's
// order: seat required (the check of the row) and existing (404); an alias that is
// the seat's current one is in effect (2xx, no line, not judged again); an empty
// one clears the alias; any other follows checkAlias. The reply's room is empty.
func applySetAlias(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, in *cockpitapi.RoomOwnerRequest, _ *cockpitapi.RoomOwnerResponse) error {
	seat, err := seatOf(ctx, tx, in.Seat)
	if err != nil {
		return err
	}
	if in.Alias == seat.Alias {
		return nil
	}
	if in.Alias != "" {
		if err := checkAlias(ctx, tx, now, in.Alias, seat.Handle); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE rooms_seats SET alias = ? WHERE handle = ?`, nullable(in.Alias), seat.Handle); err != nil {
		return err
	}
	fx.seatOnly = true
	return aliasChanged(ctx, tx, now, fx, seat.Handle, in.Alias)
}

// checkAlias is nil when alias (not empty) may become the alias of the seat self
// ("" for a seat that does not exist yet): the handle rule, then AliasPassesFor
// against the handles of every other seat and of every invite that has not ended,
// then nameFree. A refusal names the name the alias passes for.
func checkAlias(ctx context.Context, tx *sql.Tx, now time.Time, alias, self string) error {
	if !validHandle(alias) || cockpitapi.ReservedHandle(alias) {
		return bad("alias must be 2 to 40 of a-z 0-9 - (starting with a letter or digit) and not a reserved word")
	}
	handles, err := otherHandles(ctx, tx, now, self)
	if err != nil {
		return err
	}
	if name := cockpitapi.AliasPassesFor(alias, handles); name != "" {
		if cockpitapi.ReservedHandle(name) {
			return refuse(http.StatusBadRequest, "the alias "+alias+" passes for the reserved name "+name, "choose a name that does not start with "+name)
		}
		return conflict("the alias "+alias+" passes for @"+name, "choose a name that does not start with "+name)
	}
	return nameFree(ctx, tx, now, "", alias, self)
}

// otherHandles are the handles AliasPassesFor reads for an alias of the seat self:
// every other seat's, and the handle of every invite that has not ended at now.
func otherHandles(ctx context.Context, q queryer, now time.Time, self string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT handle FROM rooms_seats WHERE handle <> ?
		UNION SELECT handle FROM rooms_invites WHERE `+liveInvite, append([]any{self}, liveArgs(now)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// aliasChanged writes the line of an alias change (alias "" for a cleared one) in
// each room the seat is a member of that is not closed, and records those rooms.
func aliasChanged(ctx context.Context, tx *sql.Tx, now time.Time, fx *effects, handle, alias string) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.room_id FROM rooms_members m JOIN rooms_rooms r ON r.id = m.room_id
		WHERE m.handle = ? AND m.left_at IS NULL AND r.status <> 'closed' ORDER BY m.room_id`, handle)
	if err != nil {
		return err
	}
	var rooms []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		rooms = append(rooms, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	line := "@" + handle + " is now shown as " + alias + " (mention it as @" + handle + ")"
	if alias == "" {
		line = "@" + handle + " is no longer shown by another name"
	}
	for _, id := range rooms {
		// Like every write into a room, the lapse of its turns is stored first.
		if err := expireTurns(ctx, tx, now, fx, scope{room: id}); err != nil {
			return err
		}
		if _, err := systemLine(ctx, tx, now, id, line, 0); err != nil {
			return err
		}
		fx.room(id)
	}
	return nil
}
