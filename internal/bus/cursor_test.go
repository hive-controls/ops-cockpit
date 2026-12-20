package bus

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// pageAll follows next_cursor from the first page of query with the given
// page size, calling between(pageNo) after each page, and returns every
// message in the order read.
func pageAll(t *testing.T, e *env, query string, size int, between func(page int)) []cockpitapi.BusEnvelope {
	t.Helper()
	var all []cockpitapi.BusEnvelope
	cursor := ""
	for page := 1; ; page++ {
		q := fmt.Sprintf("%s&limit=%d", query, size)
		if cursor != "" {
			q += "&cursor=" + url.QueryEscape(cursor)
		}
		resp := e.list(q)
		all = append(all, resp.Messages...)
		if between != nil {
			between(page)
		}
		if resp.NextCursor == "" {
			return all
		}
		if page > 1000 {
			t.Fatal("paging does not end")
		}
		cursor = resp.NextCursor
	}
}

func (e *env) svcInstance() (string, error) {
	var v string
	err := e.db.QueryRow(`SELECT value FROM bus_meta WHERE key = 'instance'`).Scan(&v)
	return v, err
}

// reversed returns ids newest arrival first, given them in arrival order.
func reversed(arrival []string) []string {
	out := slices.Clone(arrival)
	slices.Reverse(out)
	return out
}

// TestCursorPagesAcrossInserts: a cursor continues where its page ended
// whatever arrives meanwhile. The messages present when paging began appear
// once each, newest arrival first, whatever created_at their senders gave
// them (spread over years, out of order, equal); a message arriving during the
// walk, with a created_at newer or older than any, is not in the middle of
// it: it is at the top of the next read from the start.
func TestCursorPagesAcrossInserts(t *testing.T) {
	e := newEnv(t)
	base := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	var arrival []string
	var batch []cockpitapi.BusEnvelope
	for i := 0; i < 40; i++ {
		m := env1(fmt.Sprintf("pg-%03d", i), "paged")
		// Reported times: out of order, repeated, and years apart.
		m.CreatedAt = stamp(base.Add(time.Duration((i*7)%11-5) * 24 * time.Hour))
		batch = append(batch, m)
		arrival = append(arrival, m.ID)
		if len(batch) == cockpitapi.BusMaxBatch {
			e.sendOK(batch...)
			batch = nil
		}
	}
	e.sendOK(batch...)

	var late []string
	got := pageAll(t, e, "to_project=paged&include_read=true", 7, func(page int) {
		switch page {
		case 1:
			m := env1("late-future", "paged")
			m.CreatedAt = "2099-01-01T00:00:00Z"
			e.sendOK(m)
			late = append(late, m.ID)
		case 2:
			// An outbox redelivery of a message made long ago, and one
			// that ties an existing created_at.
			old, tie := env1("late-old", "paged"), env1("late-tie", "paged")
			old.CreatedAt = "2026-01-01T00:00:00Z"
			tie.CreatedAt = stamp(base)
			e.sendOK(old, tie)
			late = append(late, old.ID, tie.ID)
		case 3:
			// A status change of a message not yet reached moves nothing.
			mustStatus(t, e.claim(e.tokB, "pg-001", worker), 200)
		}
	})
	if want := reversed(arrival); !slices.Equal(ids(got), want) {
		t.Fatalf("the walk read\n %v\nwant\n %v", ids(got), want)
	}
	// A fresh walk sees the late arrivals first, newest arrival first.
	fresh := ids(pageAll(t, e, "to_project=paged&include_read=true", 11, nil))
	if want := reversed(append(slices.Clone(arrival), late...)); !slices.Equal(fresh, want) {
		t.Fatalf("a fresh walk read\n %v\nwant\n %v", fresh, want)
	}
}

// TestFutureDatedMessageDoesNotJumpTheList: created_at is the sender's report
// and orders nothing. A message dated an hour ahead, or in 2099, does not
// stay first in the list after a newer arrival, and an honest machine with a
// wrong clock is not refused.
func TestFutureDatedMessageDoesNotJumpTheList(t *testing.T) {
	e := newEnv(t)
	ahead, far, normal := env1("ahead", "p"), env1("far", "p"), env1("normal", "p")
	ahead.CreatedAt = stamp(e.clock.Now().Add(59 * time.Minute))
	far.CreatedAt = "2099-12-31T23:59:59Z"
	e.sendOK(ahead)
	e.sendOK(far)
	e.sendOK(normal)
	if got, want := ids(e.list("to_project=p").Messages), []string{"normal", "far", "ahead"}; !slices.Equal(got, want) {
		t.Fatalf("list %v, want %v", got, want)
	}
	// The report is kept as sent, normalised to UTC whole seconds.
	if got := e.one("far").CreatedAt; got != "2099-12-31T23:59:59Z" {
		t.Errorf("created_at %q", got)
	}
	// A message with a clock a day ahead is delivered too.
	skewed := env1("skewed", "p")
	skewed.CreatedAt = stamp(e.clock.Now().Add(24 * time.Hour))
	e.sendOK(skewed)
}

// TestLateDeliveryWithOldCreatedAtIsSeen: a message redelivered from an outbox
// hours after it was written arrives as the newest message. A reader who has
// paged past where its created_at would sort sees it on the next read from
// the top, which the wake event asks for, and its walk neither repeats nor
// misses a message.
func TestLateDeliveryWithOldCreatedAtIsSeen(t *testing.T) {
	e := newEnv(t)
	var arrival []string
	var batch []cockpitapi.BusEnvelope
	for i := 0; i < 20; i++ {
		m := env1(fmt.Sprintf("ld-%02d", i), "inbox")
		batch = append(batch, m)
		arrival = append(arrival, m.ID)
	}
	e.sendOK(batch...)
	first := e.list("to_project=inbox&limit=5")
	if len(first.Messages) != 5 || first.NextCursor == "" {
		t.Fatalf("%+v", first)
	}
	e.wakes.take()

	late := env1("ld-late", "inbox")
	late.CreatedAt = "2026-12-14T00:00:01Z" // older than everything the reader has
	e.sendOK(late)
	if ev := e.wakes.take(); len(ev) != 1 || ev[0] != cockpitapi.StreamEventBus+":ld-late" {
		t.Fatalf("events %v", ev)
	}
	// The woken reader reads from the top and sees it first.
	if got := ids(e.list("to_project=inbox&limit=5").Messages); got[0] != "ld-late" {
		t.Fatalf("a refetch from the top starts with %v", got)
	}
	// The reader still mid-walk continues its walk exactly.
	rest := ids(first.Messages)
	cursor := first.NextCursor
	for cursor != "" {
		page := e.list("to_project=inbox&limit=5&cursor=" + url.QueryEscape(cursor))
		rest = append(rest, ids(page.Messages)...)
		cursor = page.NextCursor
	}
	if want := reversed(arrival); !slices.Equal(rest, want) {
		t.Fatalf("the walk read %v, want %v", rest, want)
	}
}

// TestCursorTiesAcrossPages: many messages with one reported created_at, one
// per page, in arrival order, none repeated or lost.
func TestCursorTiesAcrossPages(t *testing.T) {
	e := newEnv(t)
	var batch []cockpitapi.BusEnvelope
	for i := 0; i < 25; i++ {
		batch = append(batch, env1(fmt.Sprintf("tie-%02d", i), "ties")) // one created_at for all
	}
	e.sendOK(batch[:20]...)
	e.sendOK(batch[20:]...)
	got := pageAll(t, e, "to_project=ties&include_read=true", 1, nil)
	if len(got) != 25 {
		t.Fatalf("%d messages", len(got))
	}
	for i, m := range got {
		if want := fmt.Sprintf("tie-%02d", 24-i); m.ID != want {
			t.Fatalf("position %d is %s, want %s", i, m.ID, want)
		}
	}
}

// TestCursorFilteredWalksAreStable: the walk of a filtered view is not
// disturbed by status changes that move messages in or out of the view.
func TestCursorFilteredWalksAreStable(t *testing.T) {
	e := newEnv(t)
	var batch []cockpitapi.BusEnvelope
	for i := 0; i < 20; i++ {
		batch = append(batch, env1(fmt.Sprintf("fw-%02d", i), "fw"))
	}
	e.sendOK(batch...)
	// The default view hides what is read; reading a message already paged
	// past, and one not yet reached, must not repeat or skip any other.
	got := pageAll(t, e, "to_project=fw", 4, func(page int) {
		if page == 1 {
			mustStatus(t, e.post(e.tokB, cockpitapi.RouteBusRead, cockpitapi.BusReadRequest{IDs: []string{"fw-19", "fw-10"}}), 200)
		}
	})
	seen := map[string]int{}
	for _, m := range got {
		seen[m.ID]++
	}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("fw-%02d", i)
		want := 1
		if id == "fw-10" {
			want = 0 // hidden before the walk reached it
		}
		if seen[id] != want {
			t.Errorf("%s seen %d times, want %d", id, seen[id], want)
		}
	}
}

// TestCursorRefusals: a malformed or foreign cursor is a 400 in the error
// shape, never a 500 or a wrong page.
func TestCursorRefusals(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		e.sendOK(env1(fmt.Sprintf("cr-%d", i), "p1"))
	}
	e.sendOK(env1("cr-other", "p2"))
	good := e.list("to_project=p1&limit=2").NextCursor
	if good == "" {
		t.Fatal("no cursor")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(good, cursorPrefix))
	if err != nil || len(raw) != cursorLen {
		t.Fatalf("cursor layout: %d bytes, %v", len(raw), err)
	}
	flip := func(i int) string {
		b := append([]byte(nil), raw...)
		b[i] ^= 1
		return cursorPrefix + base64.RawURLEncoding.EncodeToString(b)
	}
	instance, err := e.svcInstance()
	if err != nil {
		t.Fatal(err)
	}
	q1 := listQuery{project: "p1", limit: 2}

	bad := map[string]string{
		"not a cursor":             "garbage",
		"prefix only":              cursorPrefix,
		"wrong prefix":             "c2." + strings.TrimPrefix(good, cursorPrefix),
		"no prefix":                strings.TrimPrefix(good, cursorPrefix),
		"not base64":               cursorPrefix + "!!!!",
		"padded base64":            good + "=",
		"truncated":                good[:len(good)-3],
		"extended":                 good + "A",
		"checksum byte flipped":    flip(cursorLen - 1),
		"fingerprint byte flipped": flip(0),
		"position byte flipped":    flip(fpLen + 3),
		"over the length cap":      cursorPrefix + strings.Repeat("A", maxCursorBytes),
		"position zero":            encodeCursor(instance, q1, 0),
		"position negative":        encodeCursor(instance, q1, -5),
		"position beyond any seq":  encodeCursor(instance, q1, 1<<62+1),
	}
	for name, c := range bad {
		w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?to_project=p1&limit=2&cursor="+url.QueryEscape(c))
		if w.Code != 400 {
			t.Errorf("%s: %d, want 400 (%s)", name, w.Code, w.Body.String())
			continue
		}
		errorBody(t, w)
	}
	// A cursor belongs to its query: another filter is a 400, not a page of
	// the wrong view. The page size may change.
	for name, query := range map[string]string{
		"other project":      "to_project=p2",
		"no project":         "",
		"include_read":       "to_project=p1&include_read=true",
		"status":             "to_project=p1&status=all",
		"agent":              "to_project=p1&to_agent=x",
		"id":                 "to_project=p1&id=cr-0",
		"another status too": "to_project=p1&status=done",
	} {
		w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?"+query+"&cursor="+url.QueryEscape(good))
		if w.Code != 400 {
			t.Errorf("%s: %d, want 400", name, w.Code)
		}
	}
	mustStatus(t, e.get(e.creds.read, cockpitapi.RouteBusMessages+"?to_project=p1&limit=3&cursor="+url.QueryEscape(good)), 200)
	// A cursor from another database is foreign even for the same query.
	other := newEnv(t)
	other.sendOK(env1("x", "p1"))
	mustStatus(t, other.get(other.creds.read, cockpitapi.RouteBusMessages+"?to_project=p1&limit=2&cursor="+url.QueryEscape(good)), 400)
	// A well-formed hand-made cursor is just a position, within what the
	// caller may read anyway.
	hand := encodeCursor(instance, q1, 3)
	w := e.get(e.creds.read, cockpitapi.RouteBusMessages+"?to_project=p1&limit=2&cursor="+url.QueryEscape(hand))
	mustStatus(t, w, 200)
}
