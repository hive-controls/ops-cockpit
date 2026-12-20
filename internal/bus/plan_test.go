package bus

import (
	"context"
	"strings"
	"testing"
)

// TestQueryPlans: every list shape the kit and the web UI use is answered
// from an index in the list's own order (seq, newest first): no full scan of
// the table, no sort, and the filter on status or project is part of the
// index probe. The plans are logged (go test -v -run TestQueryPlans
// ./internal/bus); the migration says which index serves which shape.
func TestQueryPlans(t *testing.T) {
	e := newEnv(t)
	type shape struct {
		name  string
		q     listQuery
		after int64
		index string // the index the plan must use
		probe string // what the plan must say it searches on
	}
	shapes := []shape{
		{"default inbox of a project", listQuery{project: "p", limit: 50}, 0, "bus_messages_open_project", "to_project=?"},
		{"default inbox, all projects", listQuery{limit: 50}, 0, "bus_messages_open", ""},
		{"open, a project", listQuery{project: "p", status: "open", limit: 50}, 0, "bus_messages_open_project", "to_project=?"},
		{"open with read shown, a project", listQuery{project: "p", status: "open", includeRead: true, limit: 50}, 0, "bus_messages_open_project", "to_project=?"},
		{"open with read shown, all projects", listQuery{status: "open", includeRead: true, limit: 50}, 0, "bus_messages_open", ""},
		{"project, every status (id-prefix resolve: limit 200)", listQuery{project: "p", includeRead: true, limit: 200}, 0, "bus_messages_project", "to_project=?"},
		{"project, status all", listQuery{project: "p", status: "all", limit: 50}, 0, "bus_messages_project", "to_project=?"},
		{"every project, every status", listQuery{includeRead: true, limit: 50}, 0, "", ""},
		{"status done, a project", listQuery{project: "p", status: "done", limit: 50}, 0, "bus_messages_project_status", "to_project=? AND status=?"},
		{"status failed, a project", listQuery{project: "p", status: "failed", limit: 50}, 0, "bus_messages_project_status", "to_project=? AND status=?"},
		{"status in_progress, a project", listQuery{project: "p", status: "in_progress", limit: 50}, 0, "bus_messages_project_status", "to_project=? AND status=?"},
		{"status unread, a project", listQuery{project: "p", status: "unread", limit: 50}, 0, "bus_messages_project_status", "to_project=? AND status=?"},
		{"status done, all projects", listQuery{status: "done", limit: 50}, 0, "bus_messages_status", "status=?"},
		{"status failed, all projects", listQuery{status: "failed", limit: 50}, 0, "bus_messages_status", "status=?"},
		{"status in_progress, all projects", listQuery{status: "in_progress", limit: 50}, 0, "bus_messages_status", "status=?"},
		{"status unread, all projects", listQuery{status: "unread", limit: 50}, 0, "bus_messages_status", "status=?"},
		{"agent filter in a project", listQuery{project: "p", agent: "ag", limit: 50}, 0, "bus_messages_open_project", "to_project=?"},
		{"default inbox, next page", listQuery{project: "p", limit: 50}, 777, "bus_messages_open_project", "to_project=? AND seq<?"},
		{"project, next page", listQuery{project: "p", includeRead: true, limit: 50}, 777, "bus_messages_project", "to_project=? AND seq<?"},
		{"every project, next page", listQuery{includeRead: true, limit: 50}, 777, "", "rowid<?"},
		{"status done, next page", listQuery{status: "done", limit: 50}, 777, "bus_messages_status", "status=? AND seq<?"},
		{"by id", listQuery{id: "m1", includeRead: true, limit: 50}, 0, "sqlite_autoindex_bus_messages_1", "id=?"},
	}
	for _, s := range shapes {
		text, args := listSQL(s.q, s.after)
		rows, err := e.db.QueryContext(context.Background(), "EXPLAIN QUERY PLAN "+text, args...)
		if err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		rows.Close()
		joined := strings.Join(plan, " | ")
		t.Logf("%-56s %s", s.name, joined)
		if s.index != "" && !strings.Contains(joined, s.index) {
			t.Errorf("%s: plan does not use %s", s.name, s.index)
		}
		if s.index == "" && !strings.Contains(joined, "SCAN bus_messages") && !strings.Contains(joined, "SEARCH bus_messages USING INTEGER PRIMARY KEY") {
			t.Errorf("%s: expected the rowid order: %s", s.name, joined)
		}
		if s.probe != "" && !strings.Contains(joined, s.probe) {
			t.Errorf("%s: plan does not probe on %q: %s", s.name, s.probe, joined)
		}
		if strings.Contains(joined, "TEMP B-TREE") {
			t.Errorf("%s: plan sorts: %s", s.name, joined)
		}
		if strings.Contains(joined, "SCAN bus_messages") && !strings.Contains(joined, "USING") && s.index != "" {
			t.Errorf("%s: full table scan: %s", s.name, joined)
		}
	}
}

// TestBodyIsTheLastColumn: the long column sits last in the row, so a query
// that does not return the body reads only the short columns at the front.
func TestBodyIsTheLastColumn(t *testing.T) {
	e := newEnv(t)
	rows, err := e.db.Query(`SELECT name FROM pragma_table_info('bus_messages') ORDER BY cid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var last string
	for rows.Next() {
		if err := rows.Scan(&last); err != nil {
			t.Fatal(err)
		}
	}
	if last != "body" {
		t.Fatalf("the last column is %q, want body", last)
	}
}
