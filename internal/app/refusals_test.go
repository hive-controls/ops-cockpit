package app

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestEveryRefusalIsAJSONErrorBody: contract 1.4 (ErrorBody): a refusal from
// this server has Content-Type application/json and a body that is a JSON
// object with a non-empty "error". The rows are the refusal paths of every
// layer, on the real wiring over HTTP: the mux (unknown path, wrong method, a
// path not in canonical form), the credential checks (none, bad, too low), the
// body-size middleware (declared and chunked), the host guard, each lane's own
// refusals, and the sessions' cross-origin rule. The handler-panic path is in
// internal/httpapi (TestPanicRecoveryDoesNotLeak).
func TestEveryRefusalIsAJSONErrorBody(t *testing.T) {
	w := startLive(t)
	machine := "refuse-1"
	mtok := w.token(machine)
	over := strings.Repeat("x", cockpitapi.MaxRequestBytes+1)
	chunked := func(s string) io.Reader { return io.MultiReader(strings.NewReader(s)) } // no length: sent chunked

	type row struct {
		name      string
		method    string
		path      string
		bearer    string
		body      io.Reader
		host      string
		origin    string
		want      int
		wantAllow bool
	}
	rows := []row{
		{name: "unknown API path", method: "GET", path: "/v1/nothing-here", bearer: w.read, want: 404},
		{name: "path not in canonical form", method: "GET", path: "/v1/./bus/messages", bearer: w.read, want: 404},
		{name: "wrong method", method: "POST", path: cockpitapi.RouteMeta, bearer: w.read, want: 405, wantAllow: true},
		{name: "no credential", method: "GET", path: cockpitapi.RouteBusMessages, want: 401},
		{name: "bad bearer", method: "GET", path: cockpitapi.RouteBusMessages, bearer: strings.Repeat("z", auth.MinTokenLength), want: 401},
		{name: "tier too low", method: "POST", path: cockpitapi.RouteBusMessages, bearer: w.read, body: strings.NewReader(`[]`), want: 403},
		{name: "host guard", method: "GET", path: cockpitapi.RouteBusMessages, bearer: w.read, host: "evil.example.com", want: 403},
		{name: "body over the cap, declared", method: "POST", path: cockpitapi.RouteMemory, bearer: mtok, body: strings.NewReader(over), want: 413},
		{name: "body over the cap, chunked", method: "POST", path: cockpitapi.RouteMemory, bearer: mtok, body: chunked(over), want: 413},
		{name: "bus: malformed body", method: "POST", path: cockpitapi.RouteBusMessages, bearer: mtok, body: strings.NewReader(`{`), want: 400},
		{name: "memory: malformed body", method: "POST", path: cockpitapi.RouteMemory, bearer: mtok, body: strings.NewReader(`{`), want: 400},
		{name: "nodes: malformed body", method: "POST", path: cockpitapi.RouteFleetNodes, bearer: mtok, body: strings.NewReader(`{`), want: 400},
		{name: "bus: unknown claim target", method: "POST", path: cockpitapi.RouteBusClaim, bearer: mtok, body: strings.NewReader(`{"id":"","agent":""}`), want: 400},
		{name: "memory: no such entry", method: "GET", path: cockpitapi.RouteMemory + "/no-such-entry", bearer: w.read, want: 404},
		{name: "memory: search without q", method: "GET", path: cockpitapi.RouteMemorySearch, bearer: w.read, want: 400},
		{name: "nodes: no such machine", method: "GET", path: cockpitapi.RouteFleetNodes + "/no-such-machine", bearer: w.read, want: 404},
		{name: "session: malformed body", method: "POST", path: cockpitapi.RouteSession, body: strings.NewReader(`{`), origin: w.origin, want: 400},
		{name: "session: wrong secret", method: "POST", path: cockpitapi.RouteSession, body: strings.NewReader(`{"login_secret":"nope"}`), origin: w.origin, want: 401},
		{name: "session: foreign origin on sign-in", method: "POST", path: cockpitapi.RouteSession, body: strings.NewReader(`{"login_secret":"nope"}`), origin: "https://evil.example.com", want: 403},
		{name: "session: foreign origin on sign-out", method: "DELETE", path: cockpitapi.RouteSession, origin: "https://evil.example.com", want: 403},
		{name: "stream: no credential", method: "GET", path: cockpitapi.RouteFleetEventsStream, want: 401},
		{name: "web: a method the app does not take", method: "POST", path: "/", want: 405, wantAllow: true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			req, err := http.NewRequest(r.method, w.origin+r.path, r.body)
			if err != nil {
				t.Fatal(err)
			}
			if r.bearer != "" {
				req.Header.Set("Authorization", "Bearer "+r.bearer)
			}
			if r.host != "" {
				req.Host = r.host
			}
			if r.origin != "" {
				req.Header.Set("Origin", r.origin)
			}
			resp, err := w.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != r.want {
				t.Fatalf("status %d, want %d (%s)", resp.StatusCode, r.want, b)
			}
			if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
				t.Errorf("Content-Type %q", ct)
			}
			var eb struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(b, &eb); err != nil || eb.Error == "" {
				t.Errorf("body %q is not an object with a non-empty error (%v)", b, err)
			}
			if r.wantAllow && resp.Header.Get("Allow") == "" {
				t.Errorf("a 405 without Allow")
			}
		})
	}
}
