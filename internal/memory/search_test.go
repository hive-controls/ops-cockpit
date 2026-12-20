package memory

import (
	"context"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// insert stores a row directly, as machineA unless set, with created_at as
// given (RFC3339).
func (e *env) insert(r row) {
	e.t.Helper()
	if r.MachineID == "" {
		r.MachineID = machineA
	}
	if r.CreatedAt == "" {
		r.CreatedAt = e.clock.Now().Format(time.RFC3339)
	}
	ts, err := time.Parse(time.RFC3339, r.CreatedAt)
	if err != nil {
		e.t.Fatal(err)
	}
	r.CreatedMS, r.CreatedRaw = ts.UnixMilli(), r.CreatedAt
	if r.ContentHash == "" {
		r.ContentHash = "h-" + r.ID + r.Summary
	}
	if _, err := upsert(context.Background(), e.db, r, e.clock.Now()); err != nil {
		e.t.Fatal(err)
	}
}

// filler adds n synthetic entries that share none of the probe words, so
// document frequencies are realistic (FTS5 floors the idf of a word found
// in more than half the documents).
func (e *env) filler(n int, seed int64) {
	e.t.Helper()
	rng := rand.New(rand.NewSource(seed))
	word := func() string { return fmt.Sprintf("lex%03d", rng.Intn(400)) }
	for i := 0; i < n; i++ {
		var b strings.Builder
		for j := 0; j < 25; j++ {
			b.WriteString(word() + " ")
		}
		e.insert(row{ID: fmt.Sprintf("filler-%04d", i), Summary: word() + " " + word() + " " + word(), Body: b.String(),
			Repo: "filler", CreatedAt: e.clock.Now().Add(-time.Duration(rng.Intn(400)) * 24 * time.Hour).Format(time.RFC3339)})
	}
}

func daysAgo(e *env, d int) string {
	return e.clock.Now().Add(-time.Duration(d) * 24 * time.Hour).Format(time.RFC3339)
}

func TestRankingExactTitleBeatsPassingMention(t *testing.T) {
	e := newEnv(t)
	e.filler(300, 1)
	e.insert(row{ID: "mention", Summary: "Weekly sync notes", CreatedAt: daysAgo(e, 1), Body: "lex001 lex002 lex003 we briefly said the quokka retention policy needs a review lex004 lex005 lex006 lex007 lex008 lex009 lex010"})
	e.insert(row{ID: "exact", Summary: "Quokka retention policy", CreatedAt: daysAgo(e, 1), Body: "see the doc"})
	hits := decodeHits(t, e.search("q=quokka+retention+policy"))
	if got := ids(hits); len(got) != 2 || got[0] != "exact" || got[1] != "mention" {
		t.Fatalf("order %v, want [exact mention]", got)
	}
	if !(hits[0].Score > hits[1].Score) || hits[1].Score <= 0 {
		t.Fatalf("scores %v %v", hits[0].Score, hits[1].Score)
	}
}

// TestRankingOldExactMatchesAreNotBuried: relevance decides, recency only
// adjusts. A title match from two years ago ranks above 60 fresh entries that
// mention the words once in a long body.
func TestRankingOldExactMatchesAreNotBuried(t *testing.T) {
	e := newEnv(t)
	e.filler(300, 9)
	for i := 0; i < 60; i++ {
		e.insert(row{ID: fmt.Sprintf("fresh-%02d", i), Summary: fmt.Sprintf("Notes %d", i), CreatedAt: daysAgo(e, i%3),
			Body: "lex001 lex002 lex003 lex004 we touched on the quokka retention policy once lex005 lex006 lex007 lex008 lex009 lex010 lex011 lex012"})
	}
	e.insert(row{ID: "old-exact", Summary: "Quokka retention policy", CreatedAt: daysAgo(e, 700), Body: "see the doc"})
	e.insert(row{ID: "older-exact", Summary: "Quokka retention policy", CreatedAt: daysAgo(e, 1400), Body: "see the doc"})
	hits := decodeHits(t, e.search("q=quokka+retention+policy&limit=100"))
	if got := ids(hits)[:2]; got[0] != "old-exact" || got[1] != "older-exact" {
		t.Fatalf("top two %v, want the two old exact matches first (of %d hits)", got, len(hits))
	}
	// Between equal matches the newer is still first.
	if hits[0].Score <= hits[1].Score {
		t.Fatalf("scores %v %v", hits[0].Score, hits[1].Score)
	}
}

// TestRankingAgeIsNotFaked: a pushed created_at in the far future counts from
// the time the entry was received, so it cannot stay "new" forever; a past
// date counts as pushed.
func TestRankingAgeIsNotFaked(t *testing.T) {
	e := newEnv(t)
	e.filler(200, 10)
	e.insert(row{ID: "honest", Summary: "Axolotl tank notes", CreatedAt: daysAgo(e, 0)})
	e.insert(row{ID: "from-9999", Summary: "Axolotl tank notes", CreatedAt: "9999-12-31T00:00:00Z"})
	// Received now, so both are brand new today: a tie, resolved by id.
	hits := decodeHits(t, e.search("q=axolotl"))
	if len(hits) != 2 || hits[0].Score != hits[1].Score {
		t.Fatalf("scores %v", hits)
	}
	// A month on, the year-9999 entry has aged like any other.
	e.clock.Advance(60 * 24 * time.Hour)
	hits = decodeHits(t, e.search("q=axolotl"))
	if hits[0].Score != hits[1].Score {
		t.Fatalf("after 60 days the scores are %v and %v; the year-9999 date was believed", hits[0].Score, hits[1].Score)
	}
	var recv, created int64
	if err := e.db.QueryRow("SELECT received_ms, created_ms FROM memory_entries WHERE id = 'from-9999'").Scan(&recv, &created); err != nil || created <= recv {
		t.Fatalf("created %d received %d (%v)", created, recv, err)
	}
}

func TestRankingNewerWinsBetweenEqualMatches(t *testing.T) {
	e := newEnv(t)
	e.filler(200, 2)
	for _, c := range []struct {
		id  string
		age int
	}{{"age-90", 90}, {"age-1", 1}, {"age-30", 30}, {"age-400", 400}, {"age-0", 0}} {
		e.insert(row{ID: c.id, Summary: "Platypus migration plan", Body: "identical text", CreatedAt: daysAgo(e, c.age)})
	}
	hits := decodeHits(t, e.search("q=platypus+migration"))
	want := []string{"age-0", "age-1", "age-30", "age-90", "age-400"}
	if got := ids(hits); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order %v, want %v", got, want)
	}
	for i := 1; i < len(hits); i++ {
		if !(hits[i-1].Score > hits[i].Score) {
			t.Fatalf("score %v at %d is not below %v", hits[i].Score, i, hits[i-1].Score)
		}
	}
}

func TestScoreNeverIncreasesDownTheList(t *testing.T) {
	e := newEnv(t)
	e.filler(400, 3)
	rng := rand.New(rand.NewSource(4))
	for i := 0; i < 60; i++ {
		e.insert(row{ID: fmt.Sprintf("m-%02d", i), Summary: "Narwhal " + strings.Repeat("lex001 ", rng.Intn(3)), Body: strings.Repeat("narwhal ", rng.Intn(4)) + "lex002 lex003",
			CreatedAt: daysAgo(e, rng.Intn(500))})
	}
	hits := decodeHits(t, e.search("q=narwhal&limit=100"))
	if len(hits) < 30 {
		t.Fatalf("%d hits", len(hits))
	}
	for i := 1; i < len(hits); i++ {
		if hits[i].Score > hits[i-1].Score {
			t.Fatalf("score rises at %d: %v then %v", i, hits[i-1].Score, hits[i].Score)
		}
	}
	// Identical text and age: a stable order by id.
	e2 := newEnv(t)
	for _, id := range []string{"z", "m", "a"} {
		e2.insert(row{ID: id, Summary: "same words here", CreatedAt: daysAgo(e2, 5)})
	}
	if got := ids(decodeHits(t, e2.search("q=same+words"))); strings.Join(got, "") != "amz" {
		t.Fatalf("tie order %v", got)
	}
}

func TestFieldWeights(t *testing.T) {
	e := newEnv(t)
	e.filler(200, 5)
	same := daysAgo(e, 2)
	e.insert(row{ID: "in-body", Summary: "Plain heading", Body: "aardvark", CreatedAt: same})
	e.insert(row{ID: "in-narrative", Summary: "Plain heading", Narrative: "aardvark", CreatedAt: same})
	e.insert(row{ID: "in-tags", Summary: "Plain heading", Body: "x", Tags: []string{"aardvark"}, CreatedAt: same})
	e.insert(row{ID: "in-title", Summary: "aardvark", Body: "x", CreatedAt: same})
	got := ids(decodeHits(t, e.search("q=aardvark")))
	if strings.Join(got, ",") != "in-title,in-narrative,in-tags,in-body" {
		t.Fatalf("order %v", got)
	}
}

func TestSearchHitFieldsAndRepoFilter(t *testing.T) {
	e := newEnv(t)
	for i, repo := range []string{"alpha", "beta", "Alpha", "alpha-two", ""} {
		pe := entry(fmt.Sprintf("r-%d", i), "Capybara habitat notes")
		pe.Repo = repo
		pe.Tags = []string{"wild", "notes"}
		pe.Body = "body " + repo
		mustStatus(t, e.push(e.tokA, pe), 201)
	}
	all := decodeHits(t, e.search("q=capybara"))
	if len(all) != 5 {
		t.Fatalf("%d hits", len(all))
	}
	h := all[0]
	if h.CreatedAt != "2026-05-30T10:00:00Z" || h.Kind != "decision" || len(h.Tags) != 2 || h.MachineID != machineA ||
		h.MachineLabel != "Machine A" || h.TopType != "memory" || h.Action != "decision" || h.Score <= 0 || h.Title == "" {
		t.Fatalf("hit %+v", h)
	}
	for _, c := range []struct {
		raw  string
		want []string
	}{
		{"repo=alpha", []string{"r-0"}},
		{"repo=Alpha", []string{"r-2"}},
		{"repo=alph", nil},
		{"repo=alpha-two", []string{"r-3"}},
		{"repo=%20alpha%20", []string{"r-0"}},
		{"repo=alpha%25", nil},
		{"repo=beta", []string{"r-1"}},
		{"repo=", []string{"r-0", "r-1", "r-2", "r-3", "r-4"}},
		{"repo=%20", []string{"r-0", "r-1", "r-2", "r-3", "r-4"}},
		{"repo=nope", nil},
	} {
		got := ids(decodeHits(t, e.search("q=capybara&"+c.raw)))
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(c.want, ",") {
			t.Errorf("%s: %v, want %v", c.raw, got, c.want)
		}
	}
}

func TestSearchLimits(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 130; i++ {
		e.insert(row{ID: fmt.Sprintf("l-%03d", i), Summary: "Armadillo", CreatedAt: daysAgo(e, i)})
	}
	for _, c := range []struct {
		raw  string
		want int
		code int
	}{
		{"", defaultLimit, 200}, {"&limit=3", 3, 200}, {"&limit=1", 1, 200}, {"&limit=100", 100, 200}, {"&limit=101", 100, 200},
		{"&limit=100000", 100, 200}, {"&limit=99999999999999999999999", 100, 200}, {"&limit=0", defaultLimit, 200},
		{"&limit=-4", defaultLimit, 200}, {"&limit=", defaultLimit, 200}, {"&limit=abc", 0, 400}, {"&limit=1.5", 0, 400},
		{"&limit=1e2", 0, 400}, {"&limit=%20", defaultLimit, 200},
	} {
		w := e.search("q=armadillo" + c.raw)
		mustStatus(t, w, c.code)
		if c.code == 200 {
			if n := len(decodeHits(t, w)); n != c.want {
				t.Errorf("%q: %d hits, want %d", c.raw, n, c.want)
			}
		} else {
			errorBody(t, w)
		}
	}
}

func TestGetEntry(t *testing.T) {
	e := newEnv(t)
	mustStatus(t, e.push(e.tokA, entry("abcdef-123", "An entry")), 201)
	for _, c := range []struct {
		path string
		want int
	}{
		{"/v1/memory/abcdef-123", 200},
		{"/v1/memory/abcdef", 404},     // no prefix matching
		{"/v1/memory/ABCDEF-123", 404}, // ids are case-sensitive
		{"/v1/memory/abcdef-1234", 404},
		{"/v1/memory/nope", 404},
		{"/v1/memory/a%2Fb", 404},
		{"/v1/memory/%00", 404},
		{"/v1/memory/..", 404},
		{"/v1/memory/%2e%2e", 404},
		{"/v1/memory/-x", 404},
		{"/v1/memory/" + strings.Repeat("a", 129), 404},
		{"/v1/memory/%F0%9F%98%80", 404},
	} {
		w := e.do(req{method: "GET", path: c.path, bearer: e.read})
		if w.Code != c.want {
			t.Errorf("%s: %d, want %d: %s", c.path, w.Code, c.want, w.Body.String())
			continue
		}
		if c.want == 404 {
			errorBody(t, w)
		}
	}
}

// TestSearchIDIsNeverAnEntry: the id "search" is the search route's.
func TestSearchIDIsNeverAnEntry(t *testing.T) {
	e := newEnv(t)
	w := e.push(e.tokA, entry("search", "An entry that claims the search route"))
	mustStatus(t, w, 400)
	errorBody(t, w)
	// Even a row that got there by another path cannot be read as an entry.
	e.insert(row{ID: "search", Summary: "Smuggled row about wombats"})
	w = e.do(req{method: "GET", path: "/v1/memory/search", bearer: e.read})
	mustStatus(t, w, 400) // the search route, with no q
	if !strings.Contains(w.Body.String(), "q is required") {
		t.Fatalf("not the search route: %s", w.Body.String())
	}
	hits := decodeHits(t, e.search("q=wombats"))
	if len(hits) != 1 {
		t.Fatalf("%d hits", len(hits))
	}
	// The kit escapes ids when it builds the path; an escaped "search" is still the route.
	w = e.do(req{method: "GET", path: "/v1/memory/%73earch?q=wombats", bearer: e.read})
	if w.Code != 200 || len(decodeHits(t, w)) != 1 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestEmptyAndBlankQueries(t *testing.T) {
	e := newEnv(t)
	e.filler(20, 6)
	for _, raw := range []string{"", "q=", "q=%20", "q=%20%20%09", "limit=5", "repo=filler", "q=%0A"} {
		w := e.search(raw)
		mustStatus(t, w, 400)
		errorBody(t, w)
	}
	// A query of only symbols is a real query with nothing to match: an empty
	// list, never everything.
	for _, q := range []string{"!!!", "***", "%22", "%F0%9F%98%80", "___", "-", "()"} {
		if n := len(decodeHits(t, e.search("q="+q))); n != 0 {
			t.Errorf("q=%s returned %d hits", q, n)
		}
	}
}

// TestHostileQueries: every string is text. None is a 500, a syntax error or
// a different search than the words typed.
func TestHostileQueries(t *testing.T) {
	e := newEnv(t)
	e.filler(150, 7)
	e.insert(row{ID: "words", Summary: "cats and dogs", Body: "the title is foo, not bar. foobar is different. hello world", Tags: []string{"pets"}})
	e.insert(row{ID: "titled-foo", Summary: "foo", Body: "nothing else"})
	e.insert(row{ID: "accent", Summary: "Crème brûlée recipe", Body: "naïve café"})
	e.insert(row{ID: "jp", Summary: "日本語のメモ", Body: "東京"})
	e.insert(row{ID: "ident", Summary: "snake_case_name in internal/memory/memory.go", Body: "x"})

	long := strings.Repeat("a", 2048)
	type probe struct {
		name, q string // q is the raw (already escaped) query value
		code    int
		want    []string // ids that must be among the hits (200 only)
		not     []string // ids that must not
	}
	esc := url.QueryEscape
	probes := []probe{
		{"uppercase AND is dropped", esc("cats AND dogs"), 200, []string{"words"}, nil},
		{"uppercase OR is dropped, zebras is required", esc("cats OR zebras"), 200, nil, []string{"words"}},
		{"lone NOT is nothing", esc("NOT"), 200, nil, []string{"words"}},
		{"NEAR(...) is two words", esc("NEAR(cats dogs)"), 200, []string{"words"}, nil},
		{"lone AND is nothing", esc("AND"), 200, nil, []string{"words"}},
		{"lowercase and is a word", esc("and"), 200, []string{"words"}, nil},
		{"lowercase near is a word", esc("near cats"), 200, nil, []string{"words"}},
		{"column filter is two words", esc("title:foo"), 200, []string{"words"}, []string{"titled-foo"}},
		{"column filter braces", esc("{summary body}: foo"), 200, nil, nil},
		{"star is not a prefix", esc("foo*"), 200, []string{"titled-foo", "words"}, nil},
		{"lone star", esc("*"), 200, nil, nil},
		{"quote", `%22`, 200, nil, nil},
		{"quoted phrase", esc(`"cats and dogs"`), 200, []string{"words"}, nil},
		{"unbalanced quote", esc(`"cats dogs`), 200, []string{"words"}, nil},
		{"embedded quotes", esc(`ca"ts d"ogs`), 200, nil, nil},
		{"doubled quotes", esc(`""cats""`), 200, []string{"words"}, nil},
		{"parens", esc("((cats) dogs"), 200, []string{"words"}, nil},
		{"only parens", esc("((((("), 200, nil, nil},
		{"hyphen splits", esc("hello-world"), 200, []string{"words"}, nil},
		{"leading hyphen is not NOT", esc("-bar"), 200, []string{"words"}, nil},
		{"caret", esc("^cats"), 200, []string{"words"}, nil},
		{"plus", esc("cats + dogs"), 200, []string{"words"}, nil},
		{"sql", esc("' OR 1=1 --"), 200, nil, []string{"words", "titled-foo"}},
		{"sql injection tail", esc("cats'; DROP TABLE memory_entries; --"), 200, nil, nil},
		{"percent and underscore", esc("%_"), 200, nil, nil},
		{"backslash", esc(`\`), 200, nil, nil},
		{"fts5 special: tokenizer", esc("tokenize=porter"), 200, nil, nil},
		{"fts5 rank", esc("rank"), 200, nil, nil},
		{"identifier is one phrase", esc("snake_case_name"), 200, []string{"ident"}, nil},
		{"path words", esc("internal/memory/memory.go"), 200, []string{"ident"}, nil},
		{"diacritics fold", esc("creme brulee"), 200, []string{"accent"}, nil},
		{"diacritics typed", esc("Crème"), 200, []string{"accent"}, nil},
		{"decomposed accent", esc("Crème"), 200, []string{"accent"}, nil},
		{"naive cafe", esc("naive cafe"), 200, []string{"accent"}, nil},
		{"japanese run", esc("日本語のメモ"), 200, []string{"jp"}, nil},
		{"emoji only", esc("😀"), 200, nil, nil},
		{"emoji with a word", esc("😀 cats"), 200, []string{"words"}, nil},
		{"NUL byte", `ca%00ts`, 200, nil, nil},
		{"control characters", `%01%02cats%1f`, 200, []string{"words"}, nil},
		{"invalid UTF-8", `%ff%fe%c3`, 200, nil, nil},
		{"invalid UTF-8 beside a word", `cats%ff%fe`, 200, []string{"words"}, nil},
		{"lone surrogate escape", esc("\xed\xa0\x80cats"), 200, []string{"words"}, nil},
		{"newlines and tabs", esc("cats\n\tdogs\r\n"), 200, []string{"words"}, nil},
		{"unicode spaces", esc("cats  dogs"), 200, []string{"words"}, nil},
		{"right-to-left mark", esc("‏cats"), 200, []string{"words"}, nil},
		{"very long single word", esc(long), 200, nil, nil},
		{"query one byte over", esc(long + "a"), 400, nil, nil},
		{"10000 characters", esc(strings.Repeat("cats ", 2000)), 400, nil, nil},
		{"10000 distinct-ish words", esc(strings.Repeat("a ", 5000)), 400, nil, nil},
		{"33 distinct words", esc(strings.Join(distinctWords(33), " ")), 400, nil, nil},
		{"32 distinct words", esc(strings.Join(distinctWords(32), " ")), 200, nil, nil},
		{"repeated words count once", esc(strings.Repeat("cats ", 300)[:1000]), 200, []string{"words"}, nil},
		{"repeated q parameter uses the first", "cats&q=zebra", 200, []string{"words"}, nil},
		{"all-mark word is dropped", esc("́́ cats"), 200, []string{"words"}, nil},
	}
	for _, p := range probes {
		t.Run(p.name, func(t *testing.T) {
			w := e.search("q=" + p.q)
			if w.Code == 500 {
				t.Fatalf("500: %s", w.Body.String())
			}
			mustStatus(t, w, p.code)
			if p.code != 200 {
				errorBody(t, w)
				return
			}
			got := ids(decodeHits(t, w))
			for _, id := range p.want {
				if !contains(got, id) {
					t.Errorf("hits %v lack %s", got, id)
				}
			}
			for _, id := range p.not {
				if contains(got, id) {
					t.Errorf("hits %v include %s", got, id)
				}
			}
		})
	}
	// Nothing was dropped or changed by any of it.
	if n := e.count("SELECT count(*) FROM memory_entries"); n != 155 {
		t.Fatalf("%d rows", n)
	}
}

func distinctWords(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("w%d", i)
	}
	return out
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

func TestMatchExpr(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"cats dogs", `"cats" "dogs"`, true},
		{`a"b`, `"a" "b"`, true},
		{"AND OR NOT NEAR", "", false},
		{"cats AND dogs", `"cats" "dogs"`, true},
		{"and or not near", `"and" "or" "not" "near"`, true},
		{"ANDROID NOT_NEAR", `"ANDROID" "NOT_NEAR"`, true},
		{"snake_case-name", `"snake_case" "name"`, true},
		{"cats cats", `"cats"`, true},
		{"_ __", "", false},
		{"", "", false},
		{"  !?  ", "", false},
	} {
		got, ok, err := matchExpr(c.in)
		if err != nil || ok != c.ok || got != c.want {
			t.Errorf("matchExpr(%q) = %q, %v, %v; want %q, %v", c.in, got, ok, err, c.want, c.ok)
		}
	}
}

func TestSearchOverHTTPUsesGETOnlyAndHeaders(t *testing.T) {
	e := newEnv(t)
	w := e.search("q=x")
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache-control %q", w.Header().Get("Cache-Control"))
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"results":[]}` {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
	_ = cockpitapi.RouteMemorySearch
}

// TestHitTextIsShortenedAndWholeEntryIsNot: a search hit carries a shortened
// narrative and body (cut at a character boundary); the entry read has all of it.
func TestHitTextIsShortenedAndWholeEntryIsNot(t *testing.T) {
	e := newEnv(t)
	pe := entry("long-1", "Pangolin long entry")
	// "é" is two bytes: a byte cut at an odd offset would split it.
	pe.Narrative = strings.Repeat("é", maxHitNarrativeBytes)
	pe.Body = "a" + strings.Repeat("é", maxHitBodyBytes)
	mustStatus(t, e.push(e.tokA, pe), 201)
	h := decodeHits(t, e.search("q=pangolin"))[0]
	if len(h.Narrative) > maxHitNarrativeBytes || len(h.Body) > maxHitBodyBytes || len(h.Body) < maxHitBodyBytes-3 {
		t.Fatalf("hit narrative %d bytes, body %d bytes", len(h.Narrative), len(h.Body))
	}
	if !utf8.ValidString(h.Narrative) || !utf8.ValidString(h.Body) {
		t.Fatal("a hit was cut in the middle of a character")
	}
	if g := getEntry(t, e, "long-1"); g.Body != pe.Body || g.Narrative != pe.Narrative {
		t.Fatal("the entry read is shortened")
	}
}

// TestOperatorWordsAreDropped: the kit's local search drops the uppercase
// words AND, OR, NOT and NEAR; so does the server, so a query means the same
// in both places.
func TestOperatorWordsAreDropped(t *testing.T) {
	e := newEnv(t)
	e.insert(row{ID: "near-doc", Summary: "near cats dogs"})
	e.insert(row{ID: "plain", Summary: "cats dogs"})
	for q, want := range map[string]string{
		"NEAR(cats dogs)": "near-doc,plain", "cats NOT dogs": "near-doc,plain", "cats OR dogs": "near-doc,plain",
		"NOT": "", "AND OR": "", "near cats dogs": "near-doc",
	} {
		got := ids(decodeHits(t, e.search("q="+url.QueryEscape(q))))
		sort.Strings(got)
		if strings.Join(got, ",") != want {
			t.Errorf("q=%q: %q, want %q", q, got, want)
		}
	}
}

func TestRepoFilterIsBounded(t *testing.T) {
	e := newEnv(t)
	e.insert(row{ID: "x", Summary: "findable", Repo: strings.Repeat("r", cockpitapi.MemoryMaxRepoBytes)})
	w := e.search("q=findable&repo=" + strings.Repeat("r", cockpitapi.MemoryMaxRepoBytes))
	if n := len(decodeHits(t, w)); n != 1 {
		t.Fatalf("a repo at the bound: %d hits", n)
	}
	w = e.search("q=findable&repo=" + strings.Repeat("r", 100_000))
	mustStatus(t, w, 400)
	if errorBody(t, w); w.Body.Len() > 1024 {
		t.Fatalf("a %d byte error", w.Body.Len())
	}
}

// TestSearchConcurrencyCap: with every search slot taken a search waits its
// short turn and then answers 503 with Retry-After, and a finished search
// frees its slot.
func TestSearchConcurrencyCap(t *testing.T) {
	e := newEnv(t)
	e.insert(row{ID: "x", Summary: "findable"})
	h := newHandler(feature.Deps{DB: e.db}, e.clock.Now, tuning{searchTimeout: time.Second, maxSearches: 2, perCaller: 2, slotWait: 50 * time.Millisecond})
	run := func() *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.search(w, httptest.NewRequest("GET", "/v1/memory/search?q=findable", nil))
		return w
	}
	mustStatus(t, run(), 200)
	h.lim.global <- struct{}{}
	mustStatus(t, run(), 200) // one slot left
	h.lim.global <- struct{}{}
	start := time.Now()
	w := run()
	mustStatus(t, w, 503)
	if w.Header().Get("Retry-After") != "1" || time.Since(start) < 40*time.Millisecond || time.Since(start) > time.Second {
		t.Fatalf("retry-after %q after %v: it should have waited its turn (50 ms) first", w.Header().Get("Retry-After"), time.Since(start))
	}
	errorBody(t, w)
	<-h.lim.global
	mustStatus(t, run(), 200)
	<-h.lim.global
	if len(h.lim.global) != 0 || len(h.lim.keys) != 0 {
		t.Fatalf("%d slots, %d caller entries leaked", len(h.lim.global), len(h.lim.keys))
	}
}

// TestSearchTimeout: a search that runs out of time answers 503 with
// Retry-After, not 500, and does not leak its slot.
func TestSearchTimeout(t *testing.T) {
	e := newEnv(t)
	e.filler(50, 11)
	h := newHandler(feature.Deps{DB: e.db}, e.clock.Now, tuning{searchTimeout: -time.Second, maxSearches: 1, perCaller: 1, slotWait: time.Second})
	for i := 0; i < 3; i++ {
		w := httptest.NewRecorder()
		h.search(w, httptest.NewRequest("GET", "/v1/memory/search?q=lex001", nil))
		mustStatus(t, w, 503)
		if w.Header().Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) || errorBody(t, w).Error == "" {
			t.Fatalf("Retry-After %q", w.Header().Get("Retry-After"))
		}
	}
	if len(h.lim.global) != 0 || len(h.lim.keys) != 0 {
		t.Fatal("a timed-out search kept its slot")
	}
}

// TestRelevanceCandidatesAreBounded: only the best candidateLimit matches by
// BM25 are reordered by recency. Among equal BM25 (entries from one template)
// the candidates are the most recently received.
func TestRelevanceCandidatesAreBounded(t *testing.T) {
	if !strings.Contains(searchSQLAll, fmt.Sprintf("LIMIT %d)", candidateLimit)) || !strings.Contains(searchSQLRepo, fmt.Sprintf("LIMIT %d)", candidateLimit)) {
		t.Fatalf("the candidate set is not bounded: %s", searchSQLAll)
	}
	e := newEnv(t)
	e.filler(50, 12)
	n := candidateLimit + 100
	for i := 0; i < n; i++ { // received in order; the later, the newer
		e.insert(row{ID: fmt.Sprintf("same-%04d", i), Summary: "Tapir template entry", Body: "identical body text", CreatedAt: daysAgo(e, n-1-i)})
	}
	got := ids(decodeHits(t, e.search("q=tapir&limit=3")))
	if strings.Join(got, ",") != fmt.Sprintf("same-%04d,same-%04d,same-%04d", n-1, n-2, n-3) {
		t.Fatalf("top three %v, want the three newest", got)
	}
	// The same with the repo filter's join.
	for i := 0; i < n; i++ {
		e.insert(row{ID: fmt.Sprintf("rep-%04d", i), Repo: "r1", Summary: "Okapi template entry", Body: "identical body text", CreatedAt: daysAgo(e, n-1-i)})
	}
	got = ids(decodeHits(t, e.search("q=okapi&repo=r1&limit=2")))
	if strings.Join(got, ",") != fmt.Sprintf("rep-%04d,rep-%04d", n-1, n-2) {
		t.Fatalf("with repo: top two %v", got)
	}
}
