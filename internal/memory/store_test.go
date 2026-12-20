package memory

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	_ "modernc.org/sqlite"
)

// TestFTS5IsCompiledIn proves the pinned SQLite driver has FTS5, the bm25
// ranking function and the tokenizer this lane's migration asks for, on
// whatever platform the test runs (it is built for Linux, macOS and Windows).
func TestFTS5IsCompiledIn(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	for _, q := range []string{
		"CREATE VIRTUAL TABLE t USING fts5(a, b, tokenize = 'unicode61 remove_diacritics 2')",
		"INSERT INTO t (a, b) VALUES ('Crème brûlée', 'x'), ('other', 'crème')",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var n int
	var rank float64
	if err := db.QueryRow("SELECT count(*) FROM t WHERE t MATCH '\"creme\"'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT bm25(t, 10.0, 1.0) FROM t WHERE t MATCH '\"creme\"' ORDER BY 1 LIMIT 1").Scan(&rank); err != nil {
		t.Fatal(err)
	}
	if n != 2 || rank >= 0 {
		t.Fatalf("matches %d, best bm25 %v", n, rank)
	}
}

func openMemoryOnly(t *testing.T) *store.DB {
	t.Helper()
	db := storetest.Open(t, t.TempDir(), store.MigrationSet{Owner: "memory", FS: migrationsFS()})
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func integrityCheck(t *testing.T, db *store.DB) {
	t.Helper()
	// rank = 1 also compares the index with the content table.
	if _, err := db.Unguarded().Exec("INSERT INTO memory_fts (memory_fts, rank) VALUES ('integrity-check', 1)"); err != nil {
		t.Fatalf("fts5 integrity-check: %v", err)
	}
}

// ftsIDs returns the ids the index finds for one word, sorted.
func ftsIDs(t *testing.T, db *store.DB, word string) []string {
	t.Helper()
	rows, err := db.Query(`SELECT e.id FROM memory_fts JOIN memory_entries e ON e.seq = memory_fts.rowid WHERE memory_fts MATCH ?`, `"`+word+`"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// oracle finds the ids whose indexed text holds the word, by reading the rows.
func oracle(t *testing.T, db *store.DB, word string) []string {
	t.Helper()
	rows, err := db.Query("SELECT id, summary, narrative, body, tags_text FROM memory_entries")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, s, n, b, tg string
		if err := rows.Scan(&id, &s, &n, &b, &tg); err != nil {
			t.Fatal(err)
		}
		for _, f := range strings.Fields(strings.Join([]string{s, n, b, tg}, " ")) {
			if f == word {
				out = append(out, id)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestIndexStaysConsistentAfterRandomUpserts: 1,000 random upserts,
// no-op re-pushes, deletes and out-of-band updates; the index must equal
// what the rows say, by SQLite's own integrity check and by an independent
// read of the rows for every word.
func TestIndexStaysConsistentAfterRandomUpserts(t *testing.T) {
	db := openMemoryOnly(t)
	rng := rand.New(rand.NewSource(20260601))
	vocab := make([]string, 60)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("tok%02d", i)
	}
	text := func(n int) string {
		w := make([]string, n)
		for i := range w {
			w[i] = vocab[rng.Intn(len(vocab))]
		}
		return strings.Join(w, " ")
	}
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	ctx := context.Background()
	outcomes := map[outcome]int{}
	deletes, conflicts := 0, 0
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("id-%03d", rng.Intn(120))
		now = now.Add(time.Second)
		switch op := rng.Intn(100); {
		case op < 10: // delete (the lane never does; an operator or an importer might)
			res, err := db.Unguarded().Exec("DELETE FROM memory_entries WHERE id = ?", id)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				deletes++
			}
		case op < 15: // an update outside the indexed columns
			if _, err := db.Unguarded().Exec("UPDATE memory_entries SET received_ms = received_ms + ? WHERE id = ?", i, id); err != nil {
				t.Fatal(err)
			}
		default:
			r := row{ID: id, MachineID: "m", CreatedAt: now.Format(time.RFC3339), CreatedRaw: now.Format(time.RFC3339), CreatedMS: now.UnixMilli(),
				Summary: text(1 + rng.Intn(4)), Narrative: text(rng.Intn(6)), Body: text(rng.Intn(30))}
			for j := rng.Intn(3); j > 0; j-- {
				r.Tags = append(r.Tags, vocab[rng.Intn(len(vocab))])
			}
			r.ContentHash = fmt.Sprintf("%s|%s|%s", r.Summary, r.Narrative, r.Body)
			if rng.Intn(4) == 0 { // re-push exactly what is stored: must be a no-op
				if old, err := getByID(ctx, db, id); err == nil {
					old.CreatedRaw = old.CreatedAt
					r = old
				}
			}
			if rng.Intn(15) == 0 {
				r.MachineID = "other" // an owner conflict must leave the index alone
			}
			res, err := upsert(ctx, db, r, now)
			if err == errOwnedElsewhere {
				conflicts++
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			outcomes[res]++
		}
		if i%250 == 249 {
			integrityCheck(t, db)
		}
	}
	if outcomes[created] < 50 || outcomes[updated] < 100 || outcomes[unchanged] < 20 || deletes < 20 || conflicts < 5 {
		t.Fatalf("the random run did not exercise every path: %v deletes=%d conflicts=%d", outcomes, deletes, conflicts)
	}
	integrityCheck(t, db)
	for _, w := range vocab {
		got, want := ftsIDs(t, db, w), oracle(t, db, w)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("word %s: index finds %v, rows say %v", w, got, want)
		}
	}
	var rows, docs int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM memory_entries), (SELECT count(*) FROM memory_fts_docsize)").Scan(&rows, &docs); err != nil {
		t.Fatal(err)
	}
	if rows != docs {
		t.Fatalf("%d rows, %d indexed documents", rows, docs)
	}
	t.Logf("1000 operations: %v, %d deletes, %d conflicts, %d entries left", outcomes, deletes, conflicts, rows)

	// VACUUM may renumber a table's implicit rowid; seq is explicit, so the
	// index stays attached.
	if _, err := db.Unguarded().Exec("VACUUM"); err != nil {
		t.Fatal(err)
	}
	integrityCheck(t, db)
	for _, w := range vocab[:10] {
		if got, want := ftsIDs(t, db, w), oracle(t, db, w); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("after VACUUM, word %s: index finds %v, rows say %v", w, got, want)
		}
	}
}

// TestNoOpTouchesNothing: pushing what is stored writes no row and no index
// entry; the same pusher hash with other text is a change.
func TestNoOpTouchesNothing(t *testing.T) {
	db := openMemoryOnly(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	r := row{ID: "x", MachineID: "m", Summary: "alpha", Body: "beta", ContentHash: "h", CreatedAt: now.Format(time.RFC3339), CreatedRaw: now.Format(time.RFC3339), CreatedMS: now.UnixMilli()}
	if _, err := upsert(ctx, db, r, now); err != nil {
		t.Fatal(err)
	}
	res, err := upsert(ctx, db, r, now.Add(time.Hour))
	if err != nil || res != unchanged {
		t.Fatalf("%v %v", res, err)
	}
	var updatedMS int64
	if err := db.QueryRow("SELECT updated_ms FROM memory_entries WHERE id = 'x'").Scan(&updatedMS); err != nil || updatedMS != now.UnixMilli() {
		t.Fatalf("a no-op changed the row: %d %v", updatedMS, err)
	}
	integrityCheck(t, db)
	// Same pusher hash, other body: a change, and the index follows.
	r.Body = "different"
	res, err = upsert(ctx, db, r, now.Add(2*time.Hour))
	if err != nil || res != updated {
		t.Fatalf("%v %v", res, err)
	}
	if got := ftsIDs(t, db, "different"); len(got) != 1 {
		t.Fatalf("the change did not reach the index: %v", got)
	}
	integrityCheck(t, db)
}

// TestBusyDatabaseAnswers503 holds the write lock from another connection:
// a push gives up after its bounded wait with 503 and Retry-After (not after
// the store's 10 s busy timeout, and not with a 500), while search, which is
// a WAL reader, answers at once. When the lock is released the push works.
func TestBusyDatabaseAnswers503(t *testing.T) {
	e := newEnv(t)
	mustStatus(t, e.push(e.tokA, entry("seed", "Seeded narwhal entry")), 201)

	ctx := context.Background()
	conn, err := e.db.Unguarded().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_, _ = conn.ExecContext(ctx, "ROLLBACK")
			_ = conn.Close()
		}
	}
	defer release()

	start := time.Now()
	w := e.push(e.tokA, entry("blocked", "Will not be written"))
	took := time.Since(start)
	mustStatus(t, w, http.StatusServiceUnavailable)
	if eb := errorBody(t, w); eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" ||
		w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) {
		t.Errorf("the busy answer is not the shared one: %+v Retry-After %q", eb, w.Header().Get("Retry-After"))
	}
	if took < store.WriteTimeout/2 || took > 6*time.Second {
		t.Fatalf("the push waited %v; want about %v", took, store.WriteTimeout)
	}
	// A no-op re-push also needs the write lock (it reads the stored row inside
	// the transaction), so it too is 503 rather than a lie.
	if w := e.push(e.tokA, entry("seed", "Seeded narwhal entry")); w.Code != 503 {
		t.Fatalf("no-op push while locked: %d", w.Code)
	}

	// Readers are not blocked by the writer.
	start = time.Now()
	hits := decodeHits(t, e.search("q=narwhal"))
	w = e.do(req{method: "GET", path: "/v1/memory/seed", bearer: e.read})
	mustStatus(t, w, 200)
	if len(hits) != 1 || time.Since(start) > time.Second {
		t.Fatalf("search under a held write lock: %d hits in %v", len(hits), time.Since(start))
	}
	if e.count("SELECT count(*) FROM memory_entries WHERE id = 'blocked'") != 0 {
		t.Fatal("a 503 push stored something")
	}

	release()
	mustStatus(t, e.push(e.tokA, entry("blocked", "Will not be written")), 201)
}

// TestSearchWhileWriting: concurrent pushes and searches all succeed.
func TestSearchWhileWriting(t *testing.T) {
	e := newEnv(t)
	e.filler(100, 8)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var wrote int
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if w := e.push(e.tokA, entry(fmt.Sprintf("live-%d", i), "Live walrus entry")); w.Code != 201 {
				t.Errorf("push: %d %s", w.Code, w.Body.String())
				return
			}
			wrote++
		}
	}()
	deadline := time.Now().Add(500 * time.Millisecond)
	for n := 0; time.Now().Before(deadline); n++ {
		if w := e.search("q=walrus"); w.Code != 200 {
			t.Fatalf("search %d: %d %s", n, w.Code, w.Body.String())
		}
	}
	close(stop)
	wg.Wait()
	if wrote == 0 {
		t.Fatal("the writer never wrote")
	}
	integrityCheck(t, e.db)
	if got := len(decodeHits(t, e.search("q=walrus&limit=100"))); got != min(wrote, 100) {
		t.Fatalf("%d hits after %d writes", got, wrote)
	}
}

func TestRestartKeepsEntriesAndIndex(t *testing.T) {
	dir := t.TempDir()
	e1 := newEnvWith(t, envOpts{dir: dir})
	pe := entry("keep-1", "Persistent okapi note")
	pe.Body, pe.Tags = "survives a restart", []string{"durable"}
	mustStatus(t, e1.push(e1.tokA, pe), 201)
	want := getEntry(t, e1, "keep-1")
	e1.close()

	e2 := newEnvWith(t, envOpts{dir: dir})
	if got := getEntry(t, e2, "keep-1"); mustJSON(t, got) != mustJSON(t, want) {
		t.Fatalf("after restart: %s", mustJSON(t, got))
	}
	if got := ids(decodeHits(t, e2.search("q=okapi+restart"))); len(got) != 1 || got[0] != "keep-1" {
		t.Fatalf("search after restart: %v", got)
	}
	// An identical push after the restart is still a no-op; the owner is remembered.
	mustStatus(t, e2.push(e2.tokA, pe), 200)
	other := pe
	other.ContentHash, other.MachineID = "different", machineB
	mustStatus(t, e2.push(e2.tokB, other), 409)
	integrityCheck(t, e2.db)
}
