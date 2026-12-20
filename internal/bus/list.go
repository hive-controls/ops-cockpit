package bus

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// listQuery is a parsed GET /v1/bus/messages.
type listQuery struct {
	project     string // to_project; empty: every project
	id          string // exact message id
	agent       string // to_agent: that agent's messages and unaddressed ones
	status      string // "", all, open, unread, in_progress, done, failed
	includeRead bool
	limit       int
	cursor      string // raw; decoded against the fingerprint
}

// openStatus selects open work: unread or in_progress. Its text is the WHERE
// of the partial indexes in migration 0001 and must stay identical to it, or
// the planner cannot use them. The default inbox adds "AND read_at IS NULL"
// to it.
const openStatus = `status IN ('unread', 'in_progress')`

func parseList(v url.Values) (listQuery, *refusal) {
	q := listQuery{
		project: v.Get(cockpitapi.QueryToProject), id: v.Get(cockpitapi.QueryID),
		agent: v.Get(cockpitapi.QueryToAgent), status: v.Get(cockpitapi.QueryStatus),
		cursor: v.Get(cockpitapi.QueryCursor), limit: defaultLimit,
	}
	for _, f := range []struct {
		name, value string
		max         int
	}{
		{cockpitapi.QueryToProject, q.project, cockpitapi.BusMaxProjectBytes},
		{cockpitapi.QueryID, q.id, maxIDBytes},
		{cockpitapi.QueryToAgent, q.agent, cockpitapi.BusMaxAgentBytes},
	} {
		if f.value != "" && !validIdent(f.value, f.max) {
			return q, bad("%s must match the identifier rule", f.name)
		}
	}
	switch q.status {
	case "", "all", "open", statusUnread, statusInProgress, statusDone, statusFailed:
	default:
		return q, bad("status must be one of unread, open, in_progress, done, failed, all")
	}
	if raw := v.Get(cockpitapi.QueryIncludeRead); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			return q, bad("include_read must be true or false")
		}
		q.includeRead = b
	}
	if raw := v.Get(cockpitapi.QueryLimit); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			return q, bad("limit must be a positive integer")
		}
		q.limit = min(n, maxLimit)
	}
	return q, nil
}

// statusClause is the status and read filter, mirroring the kit's local
// store (store.MessageStore.Inbox) and its own post-filter
// (bus.inboxHeaderMatches): include_read governs the read_at filter of the
// default, "open" and "unread" views; a terminal or in_progress status
// filter is exact and ignores it.
func statusClause(q listQuery) string {
	const unread = `read_at IS NULL`
	switch q.status {
	case "":
		if !q.includeRead {
			return openStatus + ` AND ` + unread
		}
	case "open":
		if q.includeRead {
			return openStatus
		}
		return openStatus + ` AND ` + unread
	case statusUnread:
		if q.includeRead {
			return `status = 'unread'`
		}
		return `status = 'unread' AND ` + unread
	case statusInProgress, statusDone, statusFailed:
		return `status = '` + q.status + `'` // a validated constant, never input
	}
	return ""
}

// listSQL builds the query: newest arrival first (seq descending), one more
// row than the page so the caller can tell whether older messages remain.
// after, when not zero, is the seq of the last message of the previous page.
func listSQL(q listQuery, after int64) (string, []any) {
	var where []string
	var args []any
	if q.project != "" {
		where, args = append(where, "to_project = ?"), append(args, q.project)
	}
	if q.id != "" {
		where, args = append(where, "id = ?"), append(args, q.id)
	}
	if c := statusClause(q); c != "" {
		where = append(where, c)
	}
	if q.agent != "" {
		where, args = append(where, "(to_agent = '' OR to_agent = ?)"), append(args, q.agent)
	}
	if after != 0 {
		where, args = append(where, "seq < ?"), append(args, after)
	}
	sqlText := `SELECT ` + columns + ` FROM bus_messages`
	// Without a stats table the planner prefers the plain status index for
	// "status IN (...)" across all projects and then sorts every open message.
	// The open views name their partial index, which lists open messages in
	// seq order. (An id lookup keeps its own index, so it is not hinted.)
	if q.id == "" && strings.HasPrefix(statusClause(q), openStatus) {
		if q.project != "" {
			sqlText += ` INDEXED BY bus_messages_open_project`
		} else {
			sqlText += ` INDEXED BY bus_messages_open`
		}
	}
	if len(where) > 0 {
		sqlText += ` WHERE ` + strings.Join(where, ` AND `)
	}
	sqlText += ` ORDER BY seq DESC LIMIT ?`
	return sqlText, append(args, q.limit+1)
}

// list answers a parsed query: one page and the cursor of the next, if
// older messages remain.
func (s *service) list(ctx context.Context, q listQuery) (cockpitapi.BusListResponse, *refusal, error) {
	empty := cockpitapi.BusListResponse{Messages: []cockpitapi.BusEnvelope{}}
	instance, err := s.instanceID(ctx)
	if err != nil {
		return empty, nil, err
	}
	var after int64
	if q.cursor != "" {
		after, err = decodeCursor(instance, q, q.cursor)
		if err != nil {
			return empty, bad("cursor is not valid for this request"), nil
		}
	}
	text, args := listSQL(q, after)
	rows, err := s.db.QueryContext(ctx, text, args...)
	if err != nil {
		return empty, nil, err
	}
	defer rows.Close()

	resp, size, more := empty, 0, false
	var lastSeq int64
	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return empty, nil, err
		}
		if len(resp.Messages) == q.limit {
			more = true
			break
		}
		env := m.envelope()
		enc, err := json.Marshal(env)
		if err != nil {
			return empty, nil, err
		}
		// The reply must stay under the kit client's read cap: stop before
		// the page outgrows maxListBytes, but always return one message.
		if len(resp.Messages) > 0 && size+len(enc)+1 > maxListBytes {
			more = true
			break
		}
		size += len(enc) + 1
		resp.Messages = append(resp.Messages, env)
		lastSeq = m.Seq
	}
	if err := rows.Err(); err != nil {
		return empty, nil, err
	}
	if more {
		resp.NextCursor = encodeCursor(instance, q, lastSeq)
	}
	return resp, nil, nil
}

func (s *service) handleList(w http.ResponseWriter, r *http.Request) {
	q, ref := parseList(r.URL.Query())
	if ref != nil {
		writeRefusal(w, ref)
		return
	}
	resp, ref, err := s.list(r.Context(), q)
	switch {
	case ref != nil:
		writeRefusal(w, ref)
	case err != nil:
		httpapi.WriteDatabaseError(w, s.log, "bus: list", err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, resp)
	}
}
