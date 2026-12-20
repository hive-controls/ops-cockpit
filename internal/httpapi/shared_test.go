package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

type doc struct {
	N string `json:"n"`
}

// bodyHandler is a route that reads its body through ReadJSON with o.
func bodyHandler(t *testing.T, o JSONBody, chain int64) (http.Handler, *doc, *int) {
	t.Helper()
	var got doc
	calls := 0
	rt := NewRouter(verifier(t), nil)
	rt.HandleFunc("POST /v1/doc", auth.Unauthenticated, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if !ReadJSON(w, r, o, &got) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return Chain(rt, ChainOptions{Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), MaxBodyBytes: chain}), &got, &calls
}

func post(h http.Handler, body string, chunked bool) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/v1/doc", io.NopCloser(strings.NewReader(body)))
	if !chunked {
		r.ContentLength = int64(len(body))
	} else {
		r.ContentLength = -1
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestDefaultRequestCapIsTheContractsExactly: with no setting the chain caps a
// body at cockpitapi.MaxRequestBytes, the contract's one whole-request cap,
// declared or chunked: a body of exactly that size is read, one byte more is
// 413 in the error shape.
func TestDefaultRequestCapIsTheContractsExactly(t *testing.T) {
	h, got, _ := bodyHandler(t, JSONBody{}, 0)
	pad := func(total int) string {
		const head, tail = `{"n":"`, `"}`
		return head + strings.Repeat("a", total-len(head)-len(tail)) + tail
	}
	for _, chunked := range []bool{false, true} {
		if w := post(h, pad(cockpitapi.MaxRequestBytes), chunked); w.Code != 204 {
			t.Fatalf("exactly the cap (chunked %v): %d %s", chunked, w.Code, w.Body.String())
		}
		if len(got.N) != cockpitapi.MaxRequestBytes-len(`{"n":""}`) {
			t.Fatalf("decoded %d bytes", len(got.N))
		}
		w := post(h, pad(cockpitapi.MaxRequestBytes+1), chunked)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("one byte over (chunked %v): %d", chunked, w.Code)
		}
		eb := errorBody(t, w)
		if eb.Error != "request body too large" || !strings.Contains(eb.Hint, strconv.Itoa(cockpitapi.MaxRequestBytes)) {
			t.Fatalf("413 body %+v", eb)
		}
	}
}

// TestReadJSON: the one body reader answers every failure in the one shape,
// and the 413 is the same answer whether the chain or the route caught it.
func TestReadJSON(t *testing.T) {
	h, got, _ := bodyHandler(t, JSONBody{Max: 100, Hint: "send {n}"}, 1000)
	if w := post(h, `{"n":"x","unknown":[1,2]}`, false); w.Code != 204 || got.N != "x" {
		t.Fatalf("a valid body: %d %s (n=%q)", w.Code, w.Body.String(), got.N)
	}
	if w := post(h, "{\"n\":\"x\"}\n\t ", false); w.Code != 204 { // trailing white space is fine
		t.Fatalf("trailing white space: %d", w.Code)
	}
	for name, body := range map[string]string{
		"empty": "", "not json": `{"n":`, "wrong type": `{"n":5}`, "array for object": `[]`,
		"trailing value": `{"n":"x"} {}`, "trailing junk": `{"n":"x"} x`,
	} {
		for _, chunked := range []bool{false, true} {
			w := post(h, body, chunked)
			if w.Code != http.StatusBadRequest {
				t.Errorf("%s (chunked %v): %d, want 400", name, chunked, w.Code)
				continue
			}
			eb := errorBody(t, w)
			if eb.Error != "malformed request body" || eb.Hint == "" {
				t.Errorf("%s: %+v", name, eb)
			}
			if strings.Contains(w.Body.String(), "unknown") || strings.Contains(w.Body.String(), "junk") {
				t.Errorf("%s: the answer repeats the body: %s", name, w.Body.String())
			}
		}
	}
	if w := post(h, `{"n":"x"} {}`, false); errorBody(t, w).Hint == "send {n}" {
		t.Error("trailing data gets the route's shape hint, not the one-value hint")
	}
	if w := post(h, `{"n":5}`, false); errorBody(t, w).Hint != "send {n}" {
		t.Error("a wrong shape does not carry the route's hint")
	}
	// The route's cap (100) is below the chain's (1000): the route answers 413,
	// the limit named is its own, declared or chunked.
	over := `{"n":"` + strings.Repeat("a", 100) + `"}`
	for _, chunked := range []bool{false, true} {
		w := post(h, over, chunked)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("over the route cap (chunked %v): %d", chunked, w.Code)
		}
		if eb := errorBody(t, w); eb.Error != "request body too large" || eb.Hint != "the limit is 100 bytes" {
			t.Fatalf("route 413 %+v", eb)
		}
	}
	// The chain's cap (1000) answers first for a declared length: the same shape, its own number.
	w := post(h, `{"n":"`+strings.Repeat("a", 1000)+`"}`, false)
	if eb := errorBody(t, w); w.Code != 413 || eb.Error != "request body too large" || eb.Hint != "the limit is 1000 bytes" {
		t.Fatalf("chain 413: %d %+v", w.Code, eb)
	}
	// A route cap above the chain's changes nothing: the chain's is read first.
	h2, _, _ := bodyHandler(t, JSONBody{Max: 5000}, 200)
	w = post(h2, `{"n":"`+strings.Repeat("a", 300)+`"}`, true)
	if eb := errorBody(t, w); w.Code != 413 || eb.Hint != "the limit is 200 bytes" {
		t.Fatalf("chunked over the chain: %d %+v", w.Code, eb)
	}
}

// TestReadJSONUTF8: bytes that are not UTF-8 are refused only by a route that
// asks for it; otherwise the decoder replaces them as before.
func TestReadJSONUTF8(t *testing.T) {
	bad := "{\"n\":\"a\xffb\"}"
	strict, _, _ := bodyHandler(t, JSONBody{ValidUTF8: true}, 0)
	w := post(strict, bad, false)
	if w.Code != 400 || errorBody(t, w).Error != "the body is not valid UTF-8" {
		t.Fatalf("strict route: %d %s", w.Code, w.Body.String())
	}
	if w := post(strict, `{"n":"é"}`, false); w.Code != 204 {
		t.Fatalf("strict route, valid UTF-8: %d", w.Code)
	}
	loose, got, _ := bodyHandler(t, JSONBody{}, 0)
	if w := post(loose, bad, false); w.Code != 204 || got.N != "a\ufffdb" {
		t.Fatalf("lenient route: %d %q", w.Code, got.N)
	}
}

// TestUnavailableIsOneAnswer: every 503 of the server is status 503, a
// Retry-After in whole seconds and the ErrorBody shape; the busy-database
// answer is one fixed text and delay.
func TestUnavailableIsOneAnswer(t *testing.T) {
	w := httptest.NewRecorder()
	WriteBusy(w)
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "2" || BusyRetryAfterSeconds != 2 {
		t.Fatalf("busy: %d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	if eb := errorBody(t, w); eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" {
		t.Fatalf("busy body %+v", eb)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("a 503 may be cached")
	}
	w = httptest.NewRecorder()
	WriteUnavailable(w, 7, "too many streams", "close one")
	if w.Code != 503 || w.Header().Get("Retry-After") != "7" {
		t.Fatalf("%d Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	if eb := errorBody(t, w); eb.Error != "too many streams" || eb.Hint != "close one" {
		t.Fatalf("body %+v", eb)
	}
	// A delay under one second is still a header a client can read.
	w = httptest.NewRecorder()
	WriteUnavailable(w, 0, "x", "")
	if w.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After %q for 0", w.Header().Get("Retry-After"))
	}
}
