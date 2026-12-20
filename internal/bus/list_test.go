package bus

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// ids returns the ids of a reply in order.
func ids(msgs []cockpitapi.BusEnvelope) []string {
	out := make([]string, len(msgs))
	for i, m := range msgs {
		out[i] = m.ID
	}
	return out
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

// fixture stores eight messages in two projects and drives them into the
// states the filters tell apart.
func fixture(t *testing.T, e *env) {
	t.Helper()
	at := func(m cockpitapi.BusEnvelope, created string) cockpitapi.BusEnvelope {
		m.CreatedAt = created
		return m
	}
	a6, a7 := env1("a6", "p1"), env1("a7", "p1")
	a6.ToAgent, a7.ToAgent = "ag", "other-ag"
	e.sendOK(
		at(env1("a1", "p1"), "2026-12-14T10:01:00Z"), at(env1("a2", "p1"), "2026-12-14T10:02:00Z"),
		at(env1("a3", "p1"), "2026-12-14T10:03:00Z"), at(env1("a4", "p1"), "2026-12-14T10:04:00Z"),
		at(env1("a5", "p1"), "2026-12-14T10:05:00Z"), at(a6, "2026-12-14T10:06:00Z"),
		at(a7, "2026-12-14T10:07:00Z"), at(env1("b1", "p2"), "2026-12-14T10:08:00Z"),
	)
	mustStatus(t, e.claim(e.tokB, "a2", worker), 200)
	mustStatus(t, e.claim(e.tokB, "a3", worker), 200)
	mustStatus(t, e.complete(e.tokB, "a3", worker, "done"), 200)
	mustStatus(t, e.claim(e.tokB, "a4", worker), 200)
	mustStatus(t, e.complete(e.tokB, "a4", worker, "failed"), 200)
	mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"a5"}}), 200)
	e.wakes.take()
}

// TestListFilters: each filter and each default of GET /v1/bus/messages, as
// the kit's local store (and so its client) defines them.
func TestListFilters(t *testing.T) {
	e := newEnv(t)
	fixture(t, e)
	cases := []struct {
		query string
		want  []string // newest first
	}{
		// the default hides read messages and finished ones
		{"", []string{"b1", "a7", "a6", "a2", "a1"}},
		{"to_project=p1", []string{"a7", "a6", "a2", "a1"}},
		{"to_project=p2", []string{"b1"}},
		{"to_project=nowhere", nil},
		{"include_read=true", []string{"b1", "a7", "a6", "a5", "a4", "a3", "a2", "a1"}},
		{"to_project=p1&include_read=true", []string{"a7", "a6", "a5", "a4", "a3", "a2", "a1"}},
		{"include_read=false", []string{"b1", "a7", "a6", "a2", "a1"}},
		{"status=all", []string{"b1", "a7", "a6", "a5", "a4", "a3", "a2", "a1"}},
		{"status=open", []string{"b1", "a7", "a6", "a2", "a1"}},
		{"status=open&include_read=true", []string{"b1", "a7", "a6", "a5", "a2", "a1"}},
		{"status=unread", []string{"b1", "a7", "a6", "a1"}},
		{"status=unread&include_read=true", []string{"b1", "a7", "a6", "a5", "a1"}},
		{"status=in_progress", []string{"a2"}},
		{"status=in_progress&include_read=true", []string{"a2"}},
		{"status=done", []string{"a3"}},
		{"status=failed", []string{"a4"}},
		{"status=done&to_project=p2", nil},
		// to_agent: that agent's and the unaddressed ones
		{"to_project=p1&to_agent=ag", []string{"a6", "a2", "a1"}},
		{"to_project=p1&to_agent=other-ag", []string{"a7", "a2", "a1"}},
		{"to_agent=nobody", []string{"b1", "a2", "a1"}},
		// id: exact; filters compose, so a finished message needs include_read
		{"id=a1", []string{"a1"}},
		{"id=a3", nil},
		{"id=a3&include_read=true", []string{"a3"}},
		{"id=a", nil},
		{"id=a1&to_project=p2&include_read=true", nil},
		// limit
		{"limit=2", []string{"b1", "a7"}},
		{"to_project=p1&include_read=true&limit=3", []string{"a7", "a6", "a5"}},
		{"limit=1000", []string{"b1", "a7", "a6", "a2", "a1"}},
		// unknown parameters are ignored
		{"to_project=p2&future=1", []string{"b1"}},
	}
	for _, c := range cases {
		got := ids(e.list(c.query).Messages)
		if !reflect.DeepEqual(got, c.want) && !(len(got) == 0 && len(c.want) == 0) {
			t.Errorf("?%s: %v, want %v", c.query, got, c.want)
		}
	}
	// The default of limit is the kit's: 50.
	w := e.get(e.creds.read, cockpitapi.RouteBusMessages)
	if strings.Contains(w.Body.String(), "null") {
		t.Errorf("an empty or full list must encode messages as an array: %s", w.Body.String())
	}
	// An empty result is an empty array, not null.
	w = e.get(e.creds.read, cockpitapi.RouteBusMessages+"?to_project=nowhere")
	if strings.TrimSpace(w.Body.String()) != `{"messages":[]}` {
		t.Errorf("empty list: %q", w.Body.String())
	}
}

func TestListBadQueries(t *testing.T) {
	e := newEnv(t)
	for _, q := range []string{
		"status=bogus", "status=DONE", "limit=0", "limit=-1", "limit=abc", "limit=1.5", "limit=",
		"include_read=maybe", "to_project=a%20b", "to_project=a/b", "id=a%20b", "to_agent=x%00y",
		"to_project=" + strings.Repeat("a", 129),
	} {
		w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?"+q)
		if q == "limit=" {
			// An empty value is "not given".
			mustStatus(t, w, 200)
			continue
		}
		mustStatus(t, w, http.StatusBadRequest)
		errorBody(t, w)
	}
}

// TestListEnvelope: the reply carries every field the client reads
// (client.go, bus.Inbox) with the contract's names.
func TestListEnvelope(t *testing.T) {
	e := newEnv(t)
	m := env1("env", "proj")
	m.ToAgent, m.FromAgent, m.FromSession = "ta", "fa", "sess"
	e.sendOK(m)
	mustStatus(t, e.claim(e.tokB, "env", "ta"), 200)
	w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?id=env")
	var raw struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || len(raw.Messages) != 1 {
		t.Fatalf("%v %s", err, w.Body.String())
	}
	got := raw.Messages[0]
	for k, want := range map[string]any{
		"id": "env", "from_project": "sender", "to_project": "proj", "from_session": "sess", "machine_id": "machine-a",
		"kind": "note", "subject": "subject env", "body": "body of env", "created_at": "2026-12-14T10:00:00Z",
		"status": "in_progress", "to_agent": "ta", "from_agent": "fa", "claimed_by": "ta",
		"claimed_at": stamp(e.clock.Now()), "lease_until": stamp(e.clock.Now().Add(900 * time.Second)),
	} {
		if got[k] != want {
			t.Errorf("%s = %v, want %v", k, got[k], want)
		}
	}
	for _, k := range []string{"read_at", "completed_at", "attempts", "last_error"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s present on a fresh claim: %v", k, got[k])
		}
	}
}

// TestHumanListsAndPages: a signed-in browser reads the same list.
func TestHumanListsAndPages(t *testing.T) {
	e := newEnv(t)
	fixture(t, e)
	cookie := e.humanCookie()
	w := e.do(call{method: "GET", path: cockpitapi.RouteBusMessages + "?limit=2", cookie: cookie})
	mustStatus(t, w, 200)
	var page cockpitapi.BusListResponse
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Messages) != 2 || page.NextCursor == "" {
		t.Fatalf("%v %+v", err, page)
	}
	w = e.do(call{method: "GET", path: cockpitapi.RouteBusMessages + "?limit=2&cursor=" + url.QueryEscape(page.NextCursor), cookie: cookie})
	mustStatus(t, w, 200)
}

// TestListLimitAndBytes: the default and maximum limit, and the byte cut
// that keeps a reply under the kit client's 4 MiB read cap.
func TestListLimitAndBytes(t *testing.T) {
	e := newEnv(t)
	n := maxLimit + 20
	var batch []cockpitapi.BusEnvelope
	flush := func() {
		if len(batch) > 0 {
			e.sendOK(batch...)
			batch = nil
		}
	}
	for i := 0; i < n; i++ {
		m := env1(fmt.Sprintf("lim-%04d", i), "bulk")
		m.CreatedAt = stamp(e.clock.Now().Add(-time.Hour)) // one time for all: the id breaks ties
		batch = append(batch, m)
		if len(batch) == cockpitapi.BusMaxBatch {
			flush()
		}
	}
	flush()
	if got := len(e.list("to_project=bulk").Messages); got != defaultLimit {
		t.Errorf("default limit: %d, want %d", got, defaultLimit)
	}
	page := e.list("to_project=bulk&limit=100000")
	if len(page.Messages) != maxLimit || page.NextCursor == "" {
		t.Errorf("clamped limit: %d messages, cursor %q", len(page.Messages), page.NextCursor)
	}
	page = e.list("to_project=bulk&limit=" + fmt.Sprint(n))
	if len(page.Messages) != maxLimit {
		t.Errorf("limit above max: %d", len(page.Messages))
	}
	// Exactly the remaining count: no cursor.
	page = e.list("to_project=bulk&limit=" + fmt.Sprint(maxLimit))
	rest := e.list("to_project=bulk&limit=" + fmt.Sprint(maxLimit) + "&cursor=" + url.QueryEscape(page.NextCursor))
	if len(rest.Messages) != 20 || rest.NextCursor != "" {
		t.Errorf("last page: %d messages, cursor %q", len(rest.Messages), rest.NextCursor)
	}
	// Exactly limit messages left and no more: still no cursor.
	one := e.list("to_project=bulk&limit=20&cursor=" + url.QueryEscape(page.NextCursor))
	if len(one.Messages) != 20 || one.NextCursor != "" {
		t.Errorf("exact fit: %d messages, cursor %q", len(one.Messages), one.NextCursor)
	}
}

func TestListByteCut(t *testing.T) {
	e := newEnv(t)
	body := strings.Repeat("x", cockpitapi.BusMaxBodyBytes)
	const n = 60 // 60 x 64 KiB is about 3.75 MiB, over the 3 MiB cut
	for i := 0; i < n; i += 8 {
		var batch []cockpitapi.BusEnvelope
		for j := i; j < min(i+8, n); j++ {
			m := env1(fmt.Sprintf("big-%02d", j), "bytes")
			m.Body = body
			batch = append(batch, m)
		}
		e.sendOK(batch...)
	}
	var seen []string
	cursor, pages := "", 0
	for {
		q := "to_project=bytes&limit=500"
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?"+q)
		mustStatus(t, w, 200)
		if w.Body.Len() > maxListBytes+(8<<10) {
			t.Fatalf("a reply of %d bytes is over the cut %d", w.Body.Len(), maxListBytes)
		}
		var page cockpitapi.BusListResponse
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, ids(page.Messages)...)
		pages++
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if pages < 2 || len(seen) != n || len(sorted(seen)) != n {
		t.Fatalf("%d pages, %d messages", pages, len(seen))
	}
	dup := map[string]bool{}
	for _, id := range seen {
		if dup[id] {
			t.Fatalf("%s on two pages", id)
		}
		dup[id] = true
	}
}
