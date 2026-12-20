package bus

import (
	"fmt"
	"math/rand"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"
)

// TestListLatencyAtScale measures every list shape the kit and the web UI use
// on a large table. It is skipped unless BUS_BENCH_ROWS is set (for example
// 1000000; the database is then a few GiB in the test's temporary directory):
//
//	BUS_BENCH_ROWS=1000000 go test -count=1 -run TestListLatencyAtScale -v -timeout 60m ./internal/bus
//
// The rows are loaded straight into bus_messages with the migration's own
// schema and indexes: 50 projects, 20 agents, bodies of 1 to 4 KiB, and a
// status mix of 70% done, 5% failed, 3% in_progress and 22% unread (a tenth of
// the unread ones, and every finished one, marked read). Each shape is then
// asked through the whole server (router, credentials, handler, JSON) and
// timed; no ANALYZE is run, as in a fresh deployment.
func TestListLatencyAtScale(t *testing.T) {
	raw := os.Getenv("BUS_BENCH_ROWS")
	if raw == "" {
		t.Skip("set BUS_BENCH_ROWS to measure list latency at scale")
	}
	rows, err := strconv.Atoi(raw)
	if err != nil || rows < 1000 {
		t.Fatalf("BUS_BENCH_ROWS=%q", raw)
	}
	e := newEnv(t)
	const batch = 100_000
	t0 := time.Now()
	for from := 1; from <= rows; from += batch {
		to := min(from+batch-1, rows)
		_, err := e.db.Unguarded().Exec(`
WITH RECURSIVE c(n) AS (SELECT ?1 UNION ALL SELECT n + 1 FROM c WHERE n < ?2),
 m(n, st) AS (SELECT n, CASE WHEN n % 100 < 70 THEN 'done' WHEN n % 100 < 75 THEN 'failed' WHEN n % 100 < 78 THEN 'in_progress' ELSE 'unread' END FROM c)
INSERT INTO bus_messages (id, to_project, status, read_at, to_agent, from_agent, claimed_by, claimed_at, lease_until, completed_at,
                          created_at, received_at, from_project, from_session, machine_id, kind, subject, body)
SELECT printf('m%09d', n), 'proj-' || (n % 50), st,
       CASE WHEN st IN ('done', 'failed') OR (st = 'unread' AND n % 10 = 0) THEN '2026-12-14T10:00:00Z' END,
       CASE WHEN n % 10 = 0 THEN 'agent-' || (n % 20) ELSE '' END, 'sender-agent',
       CASE WHEN st = 'unread' THEN '' ELSE 'agent-' || (n % 20) END,
       CASE WHEN st = 'unread' THEN NULL ELSE '2026-12-14T09:00:00Z' END,
       CASE WHEN st = 'in_progress' THEN '2026-12-14T09:15:00Z' END,
       CASE WHEN st IN ('done', 'failed') THEN '2026-12-14T10:00:00Z' END,
       strftime('%Y-%m-%dT%H:%M:%SZ', 1700000000 + n, 'unixepoch'), '2026-12-14T10:00:00Z',
       'sender-project', 'cli@host:' || n, 'machine-a', 'note', 'subject of message ' || n,
       substr(hex(randomblob(2048)), 1, 1024 + abs(random()) % 3072)
FROM m`, from, to)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("loaded %d rows in %v", rows, time.Since(t0).Round(time.Second))
	var size int64
	if err := e.db.QueryRow(`SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&size); err == nil {
		t.Logf("database size %.2f GiB", float64(size)/(1<<30))
	}

	rng := rand.New(rand.NewSource(1))
	proj := func() string { return fmt.Sprintf("proj-%d", rng.Intn(50)) }
	agent := func() string { return fmt.Sprintf("agent-%d", rng.Intn(20)) }
	deep := func(q listQuery) string { // a cursor halfway down the table
		inst, err := e.svcInstance()
		if err != nil {
			t.Fatal(err)
		}
		return "&cursor=" + url.QueryEscape(encodeCursor(inst, q, int64(rows/2)))
	}
	type shape struct {
		name  string
		iters int
		query func() string
	}
	shapes := []shape{
		{"kit: default inbox of a project (limit 50)", 200, func() string { return "to_project=" + proj() + "&limit=50" }},
		{"kit: project, every status, limit 200 (id-prefix resolve)", 100, func() string { return "to_project=" + proj() + "&include_read=true&limit=200" }},
		{"kit: id lookup", 200, func() string { return fmt.Sprintf("id=m%09d&include_read=true", 1+rng.Intn(rows)) }},
		{"kit: project, status=done", 200, func() string { return "to_project=" + proj() + "&status=done&limit=50" }},
		{"kit: project, status=failed", 200, func() string { return "to_project=" + proj() + "&status=failed&limit=50" }},
		{"kit: project, status=in_progress", 200, func() string { return "to_project=" + proj() + "&status=in_progress&limit=50" }},
		{"kit: project, status=open, include_read", 200, func() string { return "to_project=" + proj() + "&status=open&include_read=true&limit=50" }},
		{"kit: project, status=unread, include_read", 200, func() string { return "to_project=" + proj() + "&status=unread&include_read=true&limit=50" }},
		{"kit: project, status=all", 200, func() string { return "to_project=" + proj() + "&status=all&include_read=true&limit=50" }},
		{"kit: project and to_agent, limit 100", 200, func() string { return "to_project=" + proj() + "&to_agent=" + agent() + "&limit=100" }},
		{"kit: to_agent only (all projects)", 200, func() string { return "to_agent=" + agent() + "&limit=50" }},
		{"ui: default inbox, all projects", 200, func() string { return "limit=50" }},
		{"ui: every status, all projects", 200, func() string { return "include_read=true&limit=50" }},
		{"ui: status=failed, all projects", 200, func() string { return "status=failed&limit=50" }},
		{"ui: status=done, all projects", 200, func() string { return "status=done&limit=50" }},
		{"ui: status=in_progress, all projects", 200, func() string { return "status=in_progress&limit=50" }},
		{"ui: status=unread, all projects", 200, func() string { return "status=unread&limit=50" }},
		{"ui: status=open, include_read, all projects", 200, func() string { return "status=open&include_read=true&limit=50" }},
		{"ui: next page, mid-table, every status", 200, func() string { return "include_read=true&limit=50" + deep(listQuery{includeRead: true}) }},
		{"ui: next page, mid-table, one project", 200, func() string {
			p := proj()
			return "to_project=" + p + "&include_read=true&limit=50" + deep(listQuery{project: p, includeRead: true})
		}},
		{"ui: next page, mid-table, status=failed", 200, func() string { return "status=failed&limit=50" + deep(listQuery{status: "failed"}) }},
	}
	t.Logf("%-62s %9s %9s %9s", "shape (ms, whole request)", "p50", "p95", "max")
	for _, s := range shapes {
		for i := 0; i < 20; i++ { // warm the caches: this measures a running server
			e.get(e.creds.read, "/v1/bus/messages?"+s.query())
		}
		var ms []float64
		for i := 0; i < s.iters; i++ {
			start := time.Now()
			w := e.get(e.creds.read, "/v1/bus/messages?"+s.query())
			ms = append(ms, float64(time.Since(start).Microseconds())/1000)
			if w.Code != 200 {
				t.Fatalf("%s: %d %s", s.name, w.Code, w.Body.String())
			}
		}
		slices.Sort(ms)
		t.Logf("%-62s %9.2f %9.2f %9.2f", s.name, ms[len(ms)/2], ms[len(ms)*95/100], ms[len(ms)-1])
	}
}
