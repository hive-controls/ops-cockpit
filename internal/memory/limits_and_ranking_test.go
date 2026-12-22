package memory

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/feature"
)

func sleepWork(d time.Duration) func(context.Context) {
	return func(ctx context.Context) {
		select {
		case <-time.After(d):
		case <-ctx.Done():
		}
	}
}

// TestOneCallerCannotStarveAnother: a credential looping on four connections
// holds at most its share of the slots, so a second credential's searches all
// succeed. Every pair below is two different credentials.
func TestOneCallerCannotStarveAnother(t *testing.T) {
	if testing.Short() {
		t.Skip("one credential cannot take another's search slots, three pairs held for seconds each (about 10 s): not in -short")
	}
	for _, c := range []struct{ name, hog, victim string }{
		{"two static tokens", "read", "admin"},
		{"two machines", "tokA", "tokB"},
		{"two browser sessions", "ses1", "ses2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnvWith(t, envOpts{tune: tuning{work: sleepWork(300 * time.Millisecond), slotWait: 100 * time.Millisecond}})
			e.insert(row{ID: "x", Summary: "findable"})
			tok := map[string]string{"read": e.read, "admin": e.admin, "tokA": e.tokA, "tokB": e.tokB}
			cookies := map[string]string{}
			if strings.HasPrefix(c.hog, "ses") {
				cookies["ses1"], cookies["ses2"] = e.signIn(), e.signIn()
			}
			call := func(who string) *httptest.ResponseRecorder {
				q := req{method: "GET", path: "/v1/memory/search?q=findable", bearer: tok[who]}
				if strings.HasPrefix(who, "ses") {
					q = req{method: "GET", path: q.path, cookie: cookies[who]}
				}
				return e.do(q)
			}

			stop := make(chan struct{})
			var wg sync.WaitGroup
			var mu sync.Mutex
			var hogOK, hogRefused int
			for i := 0; i < 4; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						default:
						}
						w := call(c.hog)
						mu.Lock()
						if w.Code == 200 {
							hogOK++
						} else {
							hogRefused++
						}
						mu.Unlock()
					}
				}()
			}
			time.Sleep(150 * time.Millisecond) // the hog is in full swing
			for i := 0; i < 10; i++ {
				if w := call(c.victim); w.Code != 200 {
					t.Fatalf("victim search %d: %d %s", i, w.Code, w.Body.String())
				}
			}
			close(stop)
			wg.Wait()
			if hogOK == 0 || hogRefused == 0 {
				t.Fatalf("the hog got %d answers and %d refusals: it should be held to its share, not shut out", hogOK, hogRefused)
			}
		})
	}
}

// TestManyCallersOfOneCredentialStayInBudget: 64 callers at once on one
// credential either run or are refused within the wait; none waits beyond
// the budget.
func TestManyCallersOfOneCredentialStayInBudget(t *testing.T) {
	e := newEnvWith(t, envOpts{tune: tuning{work: sleepWork(20 * time.Millisecond)}})
	e.insert(row{ID: "x", Summary: "findable"})
	var wg sync.WaitGroup
	type res struct {
		code int
		d    time.Duration
	}
	out := make(chan res, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st := time.Now()
			w := e.do(req{method: "GET", path: "/v1/memory/search?q=findable", bearer: e.read})
			out <- res{w.Code, time.Since(st)}
		}()
	}
	wg.Wait()
	close(out)
	ok, refused := 0, 0
	for r := range out {
		switch r.code {
		case 200:
			ok++
		case 503:
			refused++
		default:
			t.Fatalf("status %d", r.code)
		}
		if r.d > defaultSlotWait+time.Second {
			t.Fatalf("a caller waited %v (wait %v, search %v)", r.d, defaultSlotWait, defaultSearchTime)
		}
	}
	if ok == 0 || refused == 0 {
		t.Fatalf("%d answered, %d refused", ok, refused)
	}
}

// TestLimiterReleasesOnCancel: a search that gives up while waiting (the
// client went away) leaves no slot and no caller entry behind, and so does one
// that is refused after its wait.
func TestLimiterReleasesOnCancel(t *testing.T) {
	e := newEnv(t)
	e.insert(row{ID: "x", Summary: "findable"})
	h := newHandler(feature.Deps{DB: e.db}, e.clock.Now, tuning{searchTimeout: 5 * time.Second, maxSearches: 1, perCaller: 1, slotWait: 2 * time.Second})
	release, err := h.lim.acquire(context.Background(), "token:occupant")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(ctx context.Context, key string) *http.Request {
		r := httptest.NewRequest("GET", "/v1/memory/search?q=findable", nil).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer "+key)
		return r
	}
	// Waiting on the global slot, canceled by the client.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		h.search(httptest.NewRecorder(), mk(ctx, "other-1"))
		close(done)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("a canceled search kept waiting")
	}
	// Waiting on the caller's own cap, canceled by the client.
	h3 := newHandler(feature.Deps{DB: e.db}, e.clock.Now, tuning{searchTimeout: 5 * time.Second, maxSearches: 4, perCaller: 1, slotWait: 2 * time.Second})
	own, err := h3.lim.acquire(context.Background(), callerKey(mk(context.Background(), "same-caller")))
	if err != nil {
		t.Fatal(err)
	}
	ctx3, cancel3 := context.WithCancel(context.Background())
	done3 := make(chan struct{})
	go func() {
		h3.search(httptest.NewRecorder(), mk(ctx3, "same-caller"))
		close(done3)
	}()
	time.Sleep(50 * time.Millisecond)
	cancel3()
	select {
	case <-done3:
	case <-time.After(time.Second):
		t.Fatal("a search canceled while waiting on its caller's cap kept waiting")
	}
	own()
	// Refused after its wait (a short wait handler).
	h2 := newHandler(feature.Deps{DB: e.db}, e.clock.Now, tuning{searchTimeout: 5 * time.Second, maxSearches: 1, perCaller: 1, slotWait: 30 * time.Millisecond})
	rel2, _ := h2.lim.acquire(context.Background(), "x")
	w := httptest.NewRecorder()
	h2.search(w, mk(context.Background(), "other-2"))
	mustStatus(t, w, 503)
	rel2()
	release()
	for _, hh := range []*handler{h, h2, h3} {
		if len(hh.lim.global) != 0 || len(hh.lim.keys) != 0 {
			t.Fatalf("%d slots and %d caller entries left", len(hh.lim.global), len(hh.lim.keys))
		}
	}
}

func TestCallerKeyComesFromVerifiedIdentity(t *testing.T) {
	r1 := httptest.NewRequest("GET", "/", nil)
	r1.Header.Set("Authorization", "Bearer secret-one")
	r2 := httptest.NewRequest("GET", "/", nil)
	r2.Header.Set("Authorization", "Bearer secret-two")
	r3 := httptest.NewRequest("GET", "/", nil)
	r3.Header.Set("Authorization", "bearer  secret-one ")
	if callerKey(r1) == "" || callerKey(r1) == callerKey(r2) || callerKey(r1) != callerKey(r3) {
		t.Fatalf("keys %q %q %q", callerKey(r1), callerKey(r2), callerKey(r3))
	}
	if strings.Contains(callerKey(r1), "secret") {
		t.Fatal("the key holds the token")
	}
	if callerKey(httptest.NewRequest("GET", "/", nil)) != "" {
		t.Fatal("an anonymous request has an identity")
	}
}

// TestDigestFieldBoundaries: moving bytes between adjacent fields, splitting a
// tag, or emptying a field is a different entry, so a push that does it is a
// change and never "unchanged".
func TestDigestFieldBoundaries(t *testing.T) {
	base := row{ID: "i", OriginID: "o", ContentHash: "h", Repo: "r", Summary: "ab", Narrative: "cd", Body: "ef",
		TopType: "t", Action: "a", Kind: "k", MachineID: "m", MachineLabel: "l", CreatedRaw: "c", Tags: []string{"x"}}
	seen := map[string]string{digestOf(base): "base"}
	check := func(name string, r row) {
		t.Helper()
		d := digestOf(r)
		if prev, dup := seen[d]; dup {
			t.Fatalf("%s has the same digest as %s", name, prev)
		}
		seen[d] = name
	}
	fields := []struct {
		name string
		get  func(*row) *string
	}{
		{"id", func(r *row) *string { return &r.ID }}, {"origin_id", func(r *row) *string { return &r.OriginID }},
		{"content_hash", func(r *row) *string { return &r.ContentHash }}, {"repo", func(r *row) *string { return &r.Repo }},
		{"summary", func(r *row) *string { return &r.Summary }}, {"narrative", func(r *row) *string { return &r.Narrative }},
		{"body", func(r *row) *string { return &r.Body }}, {"top_type", func(r *row) *string { return &r.TopType }},
		{"action", func(r *row) *string { return &r.Action }}, {"kind", func(r *row) *string { return &r.Kind }},
		{"machine_id", func(r *row) *string { return &r.MachineID }}, {"machine_label", func(r *row) *string { return &r.MachineLabel }},
		{"created_raw", func(r *row) *string { return &r.CreatedRaw }},
	}
	// The same text across every adjacent pair of fields, cut at every point.
	for i := 0; i+1 < len(fields); i++ {
		a, b := fields[i], fields[i+1]
		joined := "wxyz"
		for cut := 0; cut <= len(joined); cut++ {
			r := base
			*a.get(&r), *b.get(&r) = joined[:cut], joined[cut:]
			check(fmt.Sprintf("%s|%s cut at %d", a.name, b.name, cut), r)
		}
	}
	// Tag splits, and empty versus absent.
	for i, tags := range [][]string{nil, {}, {""}, {"a", "b"}, {"ab"}, {"a b"}, {"a", "b", ""}, {"", "ab"}, {"ab", ""}} {
		r := base
		r.Tags = tags
		d := digestOf(r)
		if tags == nil || len(tags) == 0 {
			continue // nil and empty are one thing: both are "no tags"
		}
		if prev, dup := seen[d]; dup {
			t.Fatalf("tags %q (case %d) has the same digest as %s", tags, i, prev)
		}
		seen[d] = fmt.Sprintf("tags %q", tags)
	}
	r := base
	r.Tags = nil
	r2 := base
	r2.Tags = []string{}
	if digestOf(r) != digestOf(r2) {
		t.Fatal("nil and empty tags differ")
	}
	if digestOf(r) == digestOf(base) {
		t.Fatal("no tags equals one tag")
	}
}

// ---- title group ----

func (e *env) corpusKestrel(n int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		e.insert(row{ID: fmt.Sprintf("short-%04d", i), Summary: fmt.Sprintf("Note %d", i), Body: "kestrel kestrel kestrel", CreatedAt: daysAgo(e, i%30)})
	}
}

func longBody(words int) string {
	var b strings.Builder
	for i := 0; i < words; i++ {
		fmt.Fprintf(&b, "lex%03d ", i%400)
	}
	return b.String()
}

// TestTitleMatchRanksFirst: an entry whose summary holds every query word
// ranks ahead of the rest, even when it is long (BM25 measures the whole row)
// and even when it is years old.
func TestTitleMatchRanksFirst(t *testing.T) {
	e := newEnv(t)
	e.filler(100, 21)
	e.corpusKestrel(1500)
	e.insert(row{ID: "title-long", Summary: "Kestrel rollout", Body: longBody(200), CreatedAt: daysAgo(e, 1800)})
	for _, q := range []string{"kestrel", "kestrel+rollout", "KESTREL"} {
		if got := ids(decodeHits(t, e.search("q="+q+"&limit=100"))); len(got) == 0 || got[0] != "title-long" {
			t.Fatalf("q=%s: first is %v", q, firstN(got, 3))
		}
	}
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func TestTitleGroupNeedsEveryWord(t *testing.T) {
	e := newEnv(t)
	e.filler(100, 22)
	// X has both words in its title but a long body; Y has one in its title and
	// both, repeated, in a short body, which scores far higher on its own.
	e.insert(row{ID: "x-both-in-title", Summary: "Heron migration", Body: longBody(200), CreatedAt: daysAgo(e, 5)})
	e.insert(row{ID: "y-one-in-title", Summary: "Heron", Body: "heron migration heron migration heron migration", CreatedAt: daysAgo(e, 5)})
	got := ids(decodeHits(t, e.search("q=heron+migration")))
	if len(got) != 2 || got[0] != "x-both-in-title" {
		t.Fatalf("%v", got)
	}
}

// TestNoTitleMatchRanksAsBefore: when no summary holds every word, the order is
// exactly the candidate query's (BM25 best 1,000 reordered by recency).
func TestNoTitleMatchRanksAsBefore(t *testing.T) {
	e := newEnv(t)
	e.filler(300, 23)
	rngAges := []int{0, 3, 40, 200, 700}
	for i := 0; i < 80; i++ {
		e.insert(row{ID: fmt.Sprintf("b-%02d", i), Summary: fmt.Sprintf("Plain %d", i), Body: strings.Repeat("ibis ", 1+i%4) + longBody(i%20),
			Tags: []string{"wading"}, CreatedAt: daysAgo(e, rngAges[i%len(rngAges)])})
	}
	got := ids(decodeHits(t, e.search("q=ibis&limit=50")))
	want := plainOrder(t, e, `"ibis"`, 50)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("with no title match the order changed:\n got  %v\n want %v", got, want)
	}
}

// plainOrder runs the candidate-only query (the ranking before the title
// group existed).
func plainOrder(t *testing.T, e *env, expr string, limit int) []string {
	t.Helper()
	age := "MIN(e.created_ms, e.received_ms)"
	q := fmt.Sprintf(`WITH cand AS (SELECT memory_fts.rowid AS seq, -bm25(memory_fts, 10, 4, 1, 3) AS rel FROM memory_fts WHERE memory_fts MATCH ?
		ORDER BY rel DESC, memory_fts.rowid DESC LIMIT %d)
		SELECT e.id FROM cand JOIN memory_entries e ON e.seq = cand.seq
		ORDER BY cand.rel * (0.8 + 0.2 / (1.0 + MAX(0.0, ? - %s) / 2592000000.0)) DESC, %s DESC, e.id ASC LIMIT ?`, candidateLimit, age, age)
	rows, err := e.db.Query(q, expr, e.clock.Now().UnixMilli(), limit)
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
	return out
}

func TestTitleGroupIsBoundedAndHonoursRepoAndLimit(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 60; i++ {
		repo := "r1"
		if i%2 == 1 {
			repo = "r2"
		}
		e.insert(row{ID: fmt.Sprintf("t-%02d", i), Repo: repo, Summary: "Osprey nest", Body: longBody(10 + i), CreatedAt: daysAgo(e, i)})
	}
	for i := 0; i < 20; i++ {
		e.insert(row{ID: fmt.Sprintf("b-%02d", i), Repo: "r1", Summary: fmt.Sprintf("Other %d", i), Body: "osprey osprey osprey"})
	}
	if got := decodeHits(t, e.search("q=osprey&limit=5")); len(got) != 5 {
		t.Fatalf("%d hits", len(got))
	}
	for _, h := range decodeHits(t, e.search("q=osprey&limit=100&repo=r1")) {
		if h.Repo != "r1" {
			t.Fatalf("a title hit from repo %q came back for repo=r1", h.Repo)
		}
	}
	got := ids(decodeHits(t, e.search("q=osprey&limit=100&repo=r1")))
	if len(got) != 50 { // 30 titles + 20 body-only, no duplicates
		t.Fatalf("%d hits: %v", len(got), got)
	}
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("%s twice", id)
		}
		seen[id] = true
	}
	for i, id := range got {
		if strings.HasPrefix(id, "b-") && i < 30 {
			t.Fatalf("a body-only hit (%s) at %d is ahead of a title hit", id, i)
		}
	}
}

var titleExprShape = regexp.MustCompile(`^summary : "[\p{L}\p{N}\p{M}_]+"( summary : "[\p{L}\p{N}\p{M}_]+")*$`)

// TestTitleExpressionIsNeverUserSyntax: whatever the query text, the title
// expression is the constant column filter and quoted words, nothing else.
func TestTitleExpressionIsNeverUserSyntax(t *testing.T) {
	for _, q := range []string{
		`title:foo`, `summary : "x" OR body:y`, `{summary body} : z`, `"`, `a" summary : "b`, `^summary`, `NEAR(a b)`, `a*`, `-a`,
		"a\x00b", "\xff\xfe summary", `summary:"x"`, `(summary:x)`, `x\"y`, `colon:`, `日本語 summary`, `a_b-c.d/e`,
	} {
		words, err := queryWords(q)
		if err != nil {
			t.Fatal(err)
		}
		if len(words) == 0 {
			continue
		}
		if expr := titleExpr(words); !titleExprShape.MatchString(expr) {
			t.Errorf("q=%q gives a title expression outside the allowed shape: %s", q, expr)
		}
	}
}
