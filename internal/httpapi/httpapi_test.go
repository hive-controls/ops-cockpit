package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

var (
	readTok  = strings.Repeat("r", auth.MinTokenLength)
	machTok  = strings.Repeat("m", auth.MinTokenLength)
	adminTok = strings.Repeat("a", auth.MinTokenLength)
)

func verifier(t *testing.T) auth.Verifier {
	t.Helper()
	v, err := auth.NewStaticTokens(readTok, machTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func ok(w http.ResponseWriter, r *http.Request) {
	p, _ := PrincipalFrom(r.Context())
	WriteJSON(w, http.StatusOK, p)
}

func newTestHandler(t *testing.T, log io.Writer) http.Handler {
	t.Helper()
	rt := NewRouter(verifier(t), nil)
	rt.HandleFunc("GET /open", auth.Unauthenticated, ok)
	rt.HandleFunc("GET /v1/optional", auth.Optional, ok)
	rt.HandleFunc("GET /v1/broken-verifier", auth.Optional, ok)
	rt.Fallback(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("app")) }))
	rt.HandleFunc("GET /read", auth.RequireRead, ok)
	rt.HandleFunc("POST /machine", auth.RequireMachine, ok)
	rt.HandleFunc("GET /admin", auth.RequireAdmin, ok)
	rt.HandleFunc("GET /panic", auth.Unauthenticated, func(http.ResponseWriter, *http.Request) {
		panic("database password is hunter2 at /srv/internal/path")
	})
	rt.HandleFunc("POST /echo", auth.Unauthenticated, func(w http.ResponseWriter, r *http.Request) {
		_, err := io.ReadAll(r.Body)
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			WriteError(w, http.StatusRequestEntityTooLarge, "request body too large", "")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return Chain(rt, ChainOptions{Logger: slog.New(slog.NewJSONHandler(log, nil)), MaxBodyBytes: 64})
}

func do(t *testing.T, h http.Handler, method, target, token string, body io.Reader) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, body)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// errorBody asserts the response uses the one error shape and returns it.
func errorBody(t *testing.T, w *httptest.ResponseRecorder) cockpitapi.ErrorBody {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("status %d: content type %q, body %q", w.Code, ct, w.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatalf("body is not JSON: %q", w.Body.String())
	}
	for k := range raw {
		if k != "error" && k != "hint" {
			t.Fatalf("unexpected key %q in error body", k)
		}
	}
	var e cockpitapi.ErrorBody
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	if e.Error == "" {
		t.Fatal("error body has empty error")
	}
	return e
}

func TestHandleRefusesUnsetTier(t *testing.T) {
	rt := NewRouter(verifier(t), nil)
	defer func() {
		if recover() == nil {
			t.Fatal("route with zero tier registered without panic")
		}
	}()
	var unset auth.Tier
	rt.HandleFunc("GET /x", unset, ok)
}

func TestHandleRefusesPatternWithoutMethod(t *testing.T) {
	rt := NewRouter(verifier(t), nil)
	defer func() {
		if recover() == nil {
			t.Fatal("pattern without method registered without panic")
		}
	}()
	rt.HandleFunc("/x", auth.RequireRead, ok)
}

func TestTierEnforcement(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	cases := []struct {
		method, path, token string
		want                int
	}{
		{"GET", "/open", "", 200},
		{"GET", "/open", readTok, 200},
		{"GET", "/open", "wrong-token", 200}, // Unauthenticated never verifies
		{"GET", "/v1/optional", "", 200},
		{"GET", "/v1/optional", readTok, 200},
		{"GET", "/v1/optional", "wrong-token", 401}, // Optional refuses an explicit bad credential
		{"GET", "/read", "", 401},
		{"GET", "/read", "wrong-token", 401},
		{"GET", "/read", readTok, 200},
		{"GET", "/read", machTok, 200},
		{"GET", "/read", adminTok, 200},
		{"POST", "/machine", readTok, 403},
		{"POST", "/machine", machTok, 200},
		{"POST", "/machine", adminTok, 200},
		{"GET", "/admin", readTok, 403},
		{"GET", "/admin", machTok, 403},
		{"GET", "/admin", adminTok, 200},
	}
	for _, c := range cases {
		w := do(t, h, c.method, c.path, c.token, nil)
		if w.Code != c.want {
			t.Errorf("%s %s token=%q: status %d, want %d", c.method, c.path, c.token, w.Code, c.want)
			continue
		}
		if c.want >= 400 {
			e := errorBody(t, w)
			if strings.Contains(w.Body.String(), c.token) && c.token != "" {
				t.Errorf("error body echoes the token")
			}
			if c.want == 401 && w.Header().Get("WWW-Authenticate") == "" {
				t.Errorf("401 without WWW-Authenticate")
			}
			_ = e
		}
	}
}

func TestPrincipalReachesHandler(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	w := do(t, h, "GET", "/read", machTok, nil)
	var p auth.Principal
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.Kind != auth.KindMachine {
		t.Fatalf("principal = %+v, err %v", p, err)
	}
}

func TestNotFoundAndMethodNotAllowedUseErrorShape(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	w := do(t, h, "GET", "/v1/nope", "", nil)
	if w.Code != 404 {
		t.Fatalf("status %d", w.Code)
	}
	errorBody(t, w)

	w = do(t, h, "DELETE", "/read", "", nil)
	if w.Code != 405 {
		t.Fatalf("status %d", w.Code)
	}
	errorBody(t, w)
	if !strings.Contains(w.Header().Get("Allow"), "GET") {
		t.Fatalf("Allow header = %q", w.Header().Get("Allow"))
	}
}

func TestPanicRecoveryDoesNotLeak(t *testing.T) {
	var log bytes.Buffer
	h := newTestHandler(t, &log)
	w := do(t, h, "GET", "/panic", "", nil)
	if w.Code != 500 {
		t.Fatalf("status %d", w.Code)
	}
	e := errorBody(t, w)
	for _, leak := range []string{"hunter2", "/srv/internal", "goroutine", ".go:"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Fatalf("500 body leaks %q: %s", leak, w.Body.String())
		}
	}
	if e.Error != "internal server error" {
		t.Fatalf("error = %q", e.Error)
	}
	if !strings.Contains(log.String(), "handler panic") || !strings.Contains(log.String(), `"status":500`) {
		t.Fatalf("panic not logged server-side: %s", log.String())
	}
}

func TestBodyCap(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	// Declared length over the cap: refused before the handler runs.
	w := do(t, h, "POST", "/echo", "", strings.NewReader(strings.Repeat("x", 65)))
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("declared oversize: status %d", w.Code)
	}
	errorBody(t, w)

	// Unknown length (chunked): the handler's read fails at the cap.
	r := httptest.NewRequest("POST", "/echo", io.MultiReader(strings.NewReader(strings.Repeat("x", 100))))
	r.ContentLength = -1
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("streamed oversize: status %d", w.Code)
	}

	w = do(t, h, "POST", "/echo", "", strings.NewReader("small"))
	if w.Code != http.StatusNoContent {
		t.Fatalf("small body: status %d", w.Code)
	}
}

func TestRequestLogOmitsCredentials(t *testing.T) {
	var log bytes.Buffer
	h := newTestHandler(t, &log)
	do(t, h, "GET", "/read?token="+adminTok+"&q=x", readTok, nil)
	do(t, h, "GET", "/read", "wrong-but-secret-looking-value", nil)
	out := log.String()
	for _, secret := range []string{adminTok, readTok, "wrong-but-secret-looking-value", "token="} {
		if strings.Contains(out, secret) {
			t.Fatalf("log contains %q: %s", secret, out)
		}
	}
	if !strings.Contains(out, `"path":"/read"`) || !strings.Contains(out, `"principal":"read"`) ||
		!strings.Contains(out, `"status":401`) {
		t.Fatalf("log lacks expected fields: %s", out)
	}
}

// TestOnlyAQuietRequestAnswered2xxLogsBelowInfo: a request its handler marks
// Quiet and answers 2xx is logged at debug; the same request unmarked, and a
// marked one answered with an error, at info. What is in the answer plays no
// part.
func TestOnlyAQuietRequestAnswered2xxLogsBelowInfo(t *testing.T) {
	mark, status := false, http.StatusOK
	rt := NewRouter(verifier(t), nil)
	rt.HandleFunc("POST /v1/x", auth.Unauthenticated, func(w http.ResponseWriter, r *http.Request) {
		if mark {
			Quiet(r)
		}
		if status != http.StatusOK {
			WriteError(w, status, "refused", "")
			return
		}
		WriteJSON(w, status, map[string]any{"turns": []any{}})
	})
	var log bytes.Buffer
	h := Chain(rt, ChainOptions{Logger: slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	level := func() string {
		log.Reset()
		do(t, h, "POST", "/v1/x", "", strings.NewReader("{}"))
		var rec struct{ Level string }
		if err := json.Unmarshal(log.Bytes(), &rec); err != nil {
			t.Fatalf("log %q: %v", log.String(), err)
		}
		return rec.Level
	}
	if lv := level(); lv != "INFO" {
		t.Errorf("an unmarked 200 logged at %s, want INFO", lv)
	}
	mark = true
	if lv := level(); lv != "DEBUG" {
		t.Errorf("a quiet 200 logged at %s, want DEBUG", lv)
	}
	for _, status = range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusConflict, http.StatusServiceUnavailable} {
		if lv := level(); lv != "INFO" {
			t.Errorf("a quiet request answered %d logged at %s, want INFO", status, lv)
		}
	}
	Quiet(httptest.NewRequest("GET", "/", nil)) // outside the chain: no request info, and no panic
}

func TestSecurityHeaders(t *testing.T) {
	for _, https := range []bool{false, true} {
		h := Chain(NewRouter(verifier(t), nil), ChainOptions{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), HTTPS: https})
		w := do(t, h, "GET", "/missing", "", nil)
		want := map[string]string{
			"Content-Security-Policy": ContentSecurityPolicy,
			"X-Content-Type-Options":  "nosniff",
			"X-Frame-Options":         "DENY",
			"Referrer-Policy":         "no-referrer",
		}
		for k, v := range want {
			if got := w.Header().Get(k); got != v {
				t.Errorf("https=%v %s = %q, want %q", https, k, got, v)
			}
		}
		if got := w.Header().Get("Strict-Transport-Security") != ""; got != https {
			t.Errorf("https=%v: HSTS present = %v", https, got)
		}
	}
	if strings.Contains(ContentSecurityPolicy, "unsafe-") {
		t.Fatal("CSP allows unsafe sources")
	}
	// The service worker and the web app manifest come from this origin only:
	// each directive is present once, with exactly 'self'.
	for _, d := range []string{"worker-src", "manifest-src"} {
		var found []string
		for _, part := range strings.Split(ContentSecurityPolicy, ";") {
			if f := strings.Fields(part); len(f) > 0 && f[0] == d {
				found = append(found, strings.Join(f[1:], " "))
			}
		}
		if len(found) != 1 || found[0] != "'self'" {
			t.Errorf("CSP %s = %q, want exactly one directive with 'self'", d, found)
		}
	}
}

func TestOptionalRouteSeesPrincipalOnlyWhenPresented(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	w := do(t, h, "GET", "/v1/optional", "", nil)
	var p auth.Principal
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if p.Kind != "" {
		t.Fatalf("anonymous request got principal %q", p.Kind)
	}
	w = do(t, h, "GET", "/v1/optional", adminTok, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if p.Kind != auth.KindAdmin {
		t.Fatalf("principal %q", p.Kind)
	}
}

func TestUnauthenticatedRouteIgnoresMalformedHeader(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	r := httptest.NewRequest("GET", "/open", nil)
	r.Header.Set("Authorization", "Basic garbage")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
}

type failingVerifier struct{}

func (failingVerifier) Verify(*http.Request) (auth.Principal, error) {
	return auth.Principal{}, errors.New("store unavailable at /srv/secret/path")
}

func TestVerifierFailureIs500NotAnonymous(t *testing.T) {
	rt := NewRouter(failingVerifier{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rt.HandleFunc("GET /v1/optional", auth.Optional, ok)
	w := do(t, rt, "GET", "/v1/optional", "", nil)
	if w.Code != 500 || strings.Contains(w.Body.String(), "/srv/secret") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	errorBody(t, w)
}

// TestAPIDispatch is the negative control for the fallback: the web app
// must never answer, or turn into 405, anything under /v1/.
func TestAPIDispatch(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	cases := []struct {
		method, path string
		status       int
		allow        string
	}{
		{"POST", "/v1/bus/messages", 404, ""},
		{"DELETE", "/v1/session", 404, ""},
		{"GET", "/v1/unknown", 404, ""},
		{"GET", "/v1", 404, ""},
		{"OPTIONS", "/v1/unknown", 404, ""},
		{"OPTIONS", "/v1/optional", 405, "GET"},
		{"DELETE", "/v1/optional", 405, "GET"},
		{"POST", "/fleet", 405, "GET, HEAD"},
		{"GET", "/fleet", 200, ""},
		{"HEAD", "/fleet", 200, ""},
	}
	for _, c := range cases {
		w := do(t, h, c.method, c.path, "", nil)
		if w.Code != c.status {
			t.Errorf("%s %s: status %d, want %d (%s)", c.method, c.path, w.Code, c.status, w.Body.String())
			continue
		}
		if c.status >= 400 {
			errorBody(t, w)
			if !strings.Contains(w.Header().Get("Allow"), c.allow) {
				t.Errorf("%s %s: Allow %q, want %q", c.method, c.path, w.Header().Get("Allow"), c.allow)
			}
		}
		if c.status == 200 && c.method == "GET" && w.Body.String() != "app" {
			t.Errorf("%s %s: not served by the fallback", c.method, c.path)
		}
	}
}

func TestNonCanonicalPathsUseErrorShape(t *testing.T) {
	h := newTestHandler(t, io.Discard)
	for _, p := range []string{"//v1/optional", "/v1//optional", "/v1/./optional", "/x/../v1/optional", "//fleet"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.URL.Path = p
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 404 || w.Header().Get("Location") != "" {
			t.Errorf("%s: %d Location=%q", p, w.Code, w.Header().Get("Location"))
			continue
		}
		errorBody(t, w)
	}
}

func TestHandleRefusesSubtreePattern(t *testing.T) {
	rt := NewRouter(verifier(t), nil)
	defer func() {
		if recover() == nil {
			t.Fatal("subtree pattern registered without panic")
		}
	}()
	rt.HandleFunc("GET /v1/things/", auth.RequireRead, ok)
}

type forbidVerifier struct{}

func (forbidVerifier) Verify(*http.Request) (auth.Principal, error) {
	return auth.Principal{}, &auth.ForbiddenError{Hint: "send the Origin header https://cockpit.example.com"}
}

// TestForbiddenOutcomeIs403: a verifier's ErrForbidden is a 403 with its hint,
// not a 500 and not a 401.
func TestForbiddenOutcomeIs403(t *testing.T) {
	rt := NewRouter(forbidVerifier{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rt.HandleFunc("POST /v1/x", auth.RequireRead, ok)
	w := do(t, rt, "POST", "/v1/x", "", nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d", w.Code)
	}
	if e := errorBody(t, w); e.Hint != "send the Origin header https://cockpit.example.com" {
		t.Fatalf("hint %q", e.Hint)
	}
}

type humanVerifier struct{}

func (humanVerifier) Verify(*http.Request) (auth.Principal, error) {
	return auth.Principal{Kind: auth.KindHuman}, nil
}

// TestHumanReadsOnlyOnSafeMethods: a human session satisfies a read-tier
// route on GET and HEAD and nothing else, by the router's mechanism.
func TestHumanReadsOnlyOnSafeMethods(t *testing.T) {
	rt := NewRouter(humanVerifier{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, m := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		rt.HandleFunc(m+" /v1/r", auth.RequireRead, ok)
	}
	rt.HandleFunc("POST /v1/o", auth.Optional, ok)
	for m, want := range map[string]int{"GET": 200, "HEAD": 200, "POST": 403, "PUT": 403, "PATCH": 403, "DELETE": 403} {
		if w := do(t, rt, m, "/v1/r", "", nil); w.Code != want {
			t.Errorf("human %s on a read-tier route: %d, want %d", m, w.Code, want)
		}
	}
	if w := do(t, rt, "POST", "/v1/o", "", nil); w.Code != 200 {
		t.Errorf("human POST on an optional route: %d", w.Code)
	}
	// A read bearer is not a human: its POST on the read route passes.
	rt2 := NewRouter(verifier(t), nil)
	rt2.HandleFunc("POST /v1/r", auth.RequireRead, ok)
	if w := do(t, rt2, "POST", "/v1/r", readTok, nil); w.Code != 200 {
		t.Errorf("read bearer POST: %d", w.Code)
	}
}

// TestLoopbackHostGuard: on a loopback bind, only loopback hosts with the
// listen port and the public origin's host are answered (DNS rebinding);
// a non-loopback bind is not checked.
func TestLoopbackHostGuard(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	quietLog := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := Chain(inner, ChainOptions{Logger: quietLog, Listen: "127.0.0.1:8740", PublicOrigin: "https://cockpit.example.com"})
	for host, want := range map[string]int{
		"127.0.0.1:8740":              200,
		"127.9.9.9:8740":              200,
		"[::1]:8740":                  200,
		"localhost:8740":              200,
		"LOCALHOST:8740":              200,
		"cockpit.example.com":         200,
		"evil.example":                403,
		"evil.example:8740":           403,
		"127.0.0.1:9999":              403,
		"127.0.0.1":                   403,
		"localhost.evil.example:8740": 403,
		"cockpit.example.com:8740":    403,
		"":                            403,
	} {
		r := httptest.NewRequest("GET", "/v1/meta", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %q: %d, want %d", host, w.Code, want)
		}
		if want == 403 {
			errorBody(t, w)
		}
	}
	// A bind on the name localhost is loopback too (config.IsLoopbackHost):
	// the check is on, foreign hosts are refused.
	for _, listen := range []string{"localhost:8741", "LocalHost:8741"} {
		h := Chain(inner, ChainOptions{Logger: quietLog, Listen: listen, PublicOrigin: "http://localhost:8741"})
		for host, want := range map[string]int{
			"localhost:8741": 200, "127.0.0.1:8741": 200, "[::1]:8741": 200,
			"evil.example": 403, "evil.example:8741": 403, "localhost:9999": 403,
		} {
			r := httptest.NewRequest("GET", "/v1/meta", nil)
			r.Host = host
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("listen %s, Host %q: %d, want %d", listen, host, w.Code, want)
			}
		}
	}
	// Non-loopback binds are not checked.
	for _, listen := range []string{"0.0.0.0:8740", "192.0.2.1:8740", ":8740", ""} {
		h := Chain(inner, ChainOptions{Logger: quietLog, Listen: listen, PublicOrigin: "https://cockpit.example.com"})
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.Host = "198.51.100.7:8740"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("listen %q: %d, want 200", listen, w.Code)
		}
	}
}
