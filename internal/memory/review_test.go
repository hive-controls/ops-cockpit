package memory

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestErrorsNeverRepeatPushedText: no refusal puts pushed text, or either
// machine id of a binding failure, in its body.
func TestErrorsNeverRepeatPushedText(t *testing.T) {
	e := newEnv(t)
	huge := strings.Repeat("Z", 200_000)
	for _, c := range []struct {
		name, bearer string
		mutate       func(*cockpitapi.MemoryPushEntry)
		want         int
		secret       string
	}{
		{"huge malformed machine_id", e.admin, func(p *cockpitapi.MemoryPushEntry) { p.MachineID = "bad id " + huge }, 400, "ZZZZZZZZ"},
		{"short malformed machine_id", e.admin, func(p *cockpitapi.MemoryPushEntry) { p.MachineID = "bad id SENTINEL1" }, 400, "SENTINEL1"},
		{"mismatch, claimed", e.tokA, func(p *cockpitapi.MemoryPushEntry) { p.MachineID = "machine-sentinel2" }, 403, "sentinel2"},
		{"mismatch, bound", e.tokA, func(p *cockpitapi.MemoryPushEntry) { p.MachineID = "machine-sentinel3" }, 403, machineA},
		{"missing machine_id", e.admin, func(p *cockpitapi.MemoryPushEntry) { p.MachineID = "" }, 400, ""},
		{"bad id", e.tokA, func(p *cockpitapi.MemoryPushEntry) { p.ID = "bad id SENTINEL4" }, 400, "SENTINEL4"},
		{"huge id", e.tokA, func(p *cockpitapi.MemoryPushEntry) { p.ID = "a" + huge[:300] }, 400, "ZZZZZZZZ"},
		{"over-long summary", e.tokA, func(p *cockpitapi.MemoryPushEntry) { p.Summary = "SENTINEL5" + huge }, 413, "SENTINEL5"},
		{"NUL tag", e.tokA, func(p *cockpitapi.MemoryPushEntry) { p.Tags = []string{"SENTINEL6\x00"} }, 400, "SENTINEL6"},
	} {
		t.Run(c.name, func(t *testing.T) {
			pe := entry("echo-1", "echo")
			c.mutate(&pe)
			w := e.push(c.bearer, pe)
			mustStatus(t, w, c.want)
			eb := errorBody(t, w)
			if w.Body.Len() > 1024 {
				t.Fatalf("a %d byte error body: %q...", w.Body.Len(), w.Body.String()[:200])
			}
			if c.secret != "" && strings.Contains(w.Body.String(), c.secret) {
				t.Fatalf("the error repeats %q: %s", c.secret, eb.Error)
			}
		})
	}
}

// TestMaximumEntryOfEscapedCharactersIsAccepted: an entry inside every field
// bound is never refused for size, even when the kit's JSON encoder writes
// every byte of it as six ("<" becomes \u003c).
func TestMaximumEntryOfEscapedCharactersIsAccepted(t *testing.T) {
	e := newEnv(t)
	lt := func(n int) string { return strings.Repeat("<", n) }
	pe := cockpitapi.MemoryPushEntry{
		ID: strings.Repeat("a", maxIDBytes), OriginID: lt(maxIDBytes), ContentHash: lt(maxHashBytes),
		Summary: lt(cockpitapi.MemoryMaxSummaryBytes), Narrative: lt(cockpitapi.MemoryMaxNarrativeBytes), Body: lt(cockpitapi.MemoryMaxBodyBytes),
		Repo: lt(cockpitapi.MemoryMaxRepoBytes), MachineLabel: lt(maxLabelBytes), Subtype: lt(maxKindBytes), Action: lt(maxKindBytes),
		TopType: lt(maxKindBytes), CreatedAt: lt(maxCreatedAtBytes), Scope: lt(cockpitapi.MemoryMaxOtherBytes), Runtime: lt(cockpitapi.MemoryMaxOtherBytes),
		ThreadID: lt(cockpitapi.MemoryMaxOtherBytes), MachineID: strings.Repeat("m", maxIDBytes),
	}
	for i := 0; i < cockpitapi.MemoryMaxTags; i++ {
		pe.Tags = append(pe.Tags, lt(cockpitapi.MemoryMaxTagBytes))
	}
	b, err := json.Marshal([]cockpitapi.MemoryPushEntry{pe}) // as the kit encodes: HTML characters escaped
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > cockpitapi.MaxRequestBytes || len(b) < cockpitapi.MaxRequestBytes*8/10 {
		t.Fatalf("the worst-case request is %d bytes, the request cap %d", len(b), cockpitapi.MaxRequestBytes)
	}
	w := e.pushRaw(e.admin, string(b))
	mustStatus(t, w, 201)
	if g := getEntry(t, e, pe.ID); g.Body != pe.Body || len(g.Tags) != cockpitapi.MemoryMaxTags {
		t.Fatal("the entry was not stored whole")
	}
}

// openNoWaitDB is a second handle on the file whose one connection has no busy
// timeout: it fails at once with SQLITE_BUSY when another connection holds the
// write lock.
func openNoWaitDB(t *testing.T, e *env) *store.DB {
	t.Helper()
	db := openDB(t, e.dir, e.svc)
	t.Cleanup(func() { _ = db.Close() })
	raw := db.Unguarded()
	raw.SetMaxOpenConns(1) // the pragma belongs to the connection, so there is one
	if _, err := raw.Exec("PRAGMA busy_timeout = 0"); err != nil {
		t.Fatal(err)
	}
	return db
}

func itoa(n int) string { return strconv.Itoa(n) }

// TestSQLiteBusyCodeIsAnswered503 reaches the SQLITE_BUSY mapping: a database
// handle with no busy timeout fails at once with the busy code when another
// connection holds the write lock, and the push answers 503 with Retry-After,
// well before the write timeout could be the cause.
func TestSQLiteBusyCodeIsAnswered503(t *testing.T) {
	e := newEnv(t)
	raw := openNoWaitDB(t, e)
	admin := randSecret(t)
	static, err := auth.NewStaticTokens(randSecret(t), randSecret(t), admin)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Options{
		Deps: feature.Deps{DB: raw, Verifier: auth.Chain{static}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Config: config.Config{Listen: "127.0.0.1:8740", Mode: cockpitapi.MetaModeFleet, PublicOrigin: testOrigin}},
		Features: []feature.Feature{newFeature(e.clock.Now, defaultTuning())},
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)

	ctx := context.Background()
	conn, err := e.db.Unguarded().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.ExecContext(ctx, "ROLLBACK"); _ = conn.Close() }()

	pe := entry("busy-code", "never written")
	r := httptest.NewRequest("POST", cockpitapi.RouteMemory, strings.NewReader(mustJSON(t, []cockpitapi.MemoryPushEntry{pe})))
	r.Host = "127.0.0.1:8740"
	r.Header.Set("Authorization", "Bearer "+admin)
	w := httptest.NewRecorder()
	start := time.Now()
	srv.Handler().ServeHTTP(w, r)
	took := time.Since(start)
	mustStatus(t, w, 503)
	if eb := errorBody(t, w); eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" ||
		w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) {
		t.Errorf("the busy answer is not the shared one: %+v Retry-After %q", eb, w.Header().Get("Retry-After"))
	}
	if took > store.WriteTimeout/2 {
		t.Fatalf("the 503 took %v: it came from the timeout, not from SQLITE_BUSY", took)
	}
}
