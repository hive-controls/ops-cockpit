package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// wired is the real wiring (the feature list and newDeps, as Run builds them)
// behind one handler, over a fresh database.
func wired(t *testing.T) (call func(method, path, bearer, body string) *httptest.ResponseRecorder, read, admin string) {
	t.Helper()
	return wiredWith(t, false)
}

// wiredWith is wired with the approvals setting given.
func wiredWith(t *testing.T, approvals bool) (call func(method, path, bearer, body string) *httptest.ResponseRecorder, read, admin string) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: dir, Listen: "127.0.0.1:8740", PublicOrigin: "http://127.0.0.1:8740",
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
		Approvals: approvals}
	st := stream.New()
	sess := session.New(cfg)
	feats := features(cfg, st, sess, webpush.New(cfg, nil))
	db, err := openStore(context.Background(), dir, feats, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := sess.Open(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	read, admin = strings.Repeat("r", auth.MinTokenLength), strings.Repeat("a", auth.MinTokenLength)
	static, err := auth.NewStaticTokens(read, "", admin)
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Options{
		Deps:     newDeps(cfg, quiet, db, append(auth.Chain{static}, sess.Verifiers()...), st, sess, nil),
		Features: feats,
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	h := srv.Handler()
	return func(method, path, bearer, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Host = cfg.Listen
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}, read, admin
}

// TestMetaReportsContract110AndWhatIsServed: the server speaks contract 1.10 and
// advertises exactly what it serves. By default that is what a 1.8 server
// offered (approvals are off, so an upgrade changes nothing a server offers);
// with the approvals setting on, "approvals" is added and nothing else.
func TestMetaReportsContract110AndWhatIsServed(t *testing.T) {
	base := "bus,fleet.nodes,memory,memory.search.fts,rooms,rooms.alias,rooms.all,rooms.discussion,rooms.invites,rooms.owner,stream.typed"
	for _, c := range []struct {
		approvals bool
		want      string
	}{
		{false, base},
		{true, "approvals," + base},
	} {
		call, read, _ := wiredWith(t, c.approvals)
		w := call("GET", cockpitapi.RouteMeta, read, "")
		var m cockpitapi.Meta
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &m) != nil {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
		if m.ContractVersion != "1.10" || cockpitapi.ContractVersion != "1.10" {
			t.Fatalf("contract %q (module %q), want 1.10", m.ContractVersion, cockpitapi.ContractVersion)
		}
		if got := strings.Join(m.Capabilities, ","); got != c.want {
			t.Fatalf("approvals %v: capabilities %q, want %q", c.approvals, got, c.want)
		}
	}
}

// TestApprovalRoutesAnswerAsUnknownRoutesWhenOff: with the setting off, every
// approvals path answers exactly as a path no feature serves (404 in the error
// shape, whatever the method); with it on, they are served.
func TestApprovalRoutesAnswerAsUnknownRoutesWhenOff(t *testing.T) {
	paths := []string{
		cockpitapi.RouteApprovals,
		cockpitapi.RouteApprovals + "/0123456789abcdef0123456789abcdef",
		cockpitapi.RouteApprovals + "/0123456789abcdef0123456789abcdef" + cockpitapi.ApprovalsApproveSuffix,
		cockpitapi.RouteApprovals + "/0123456789abcdef0123456789abcdef" + cockpitapi.ApprovalsDenySuffix,
		cockpitapi.RouteApprovals + "/0123456789abcdef0123456789abcdef" + cockpitapi.ApprovalsStatusSuffix,
		cockpitapi.RouteApprovalEnrolments,
		cockpitapi.RouteApprovalEnrolments + "/0123456789abcdef0123456789abcdef",
		cockpitapi.RouteApprovalEnrolments + "/0123456789abcdef0123456789abcdef" + cockpitapi.EnrolmentsCompleteSuffix,
	}
	off, read, admin := wiredWith(t, false)
	unknown := off("GET", "/v1/no-such-route", read, "")
	for _, p := range paths {
		for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
			for _, tok := range []string{read, admin} {
				w := off(m, p, tok, "{}")
				if w.Code != http.StatusNotFound || w.Body.String() != unknown.Body.String() {
					t.Errorf("off: %s %s: %d %q, want the unknown route's %d %q", m, p, w.Code, w.Body.String(), unknown.Code, unknown.Body.String())
				}
			}
		}
	}
	on, read, _ := wiredWith(t, true)
	if w := on("GET", cockpitapi.RouteApprovals, read, ""); w.Code != http.StatusOK {
		t.Errorf("on: GET %s: %d %s, want 200", cockpitapi.RouteApprovals, w.Code, w.Body.String())
	}
}

// TestMemoryLabelsComeFromTheNodeRegistryThroughTheWiring: a memory hit shows
// the label of its machine's latest node push (the registry), not the label
// the memory push carried. It fails when newDeps does not hand the registry to
// the lanes.
func TestMemoryLabelsComeFromTheNodeRegistryThroughTheWiring(t *testing.T) {
	call, read, admin := wired(t)
	node := cockpitapi.NodePushRequest{Label: "registry-label", Inventory: cockpitapi.NodeInventory{
		Version: 1, MachineID: "m-1", OpskitVersion: "v0.1.0", OS: "linux", Arch: "amd64", CollectedAt: "2026-03-04T05:06:00Z"}}
	b, _ := json.Marshal(node)
	if w := call("POST", cockpitapi.RouteFleetNodes, admin, string(b)); w.Code != 204 {
		t.Fatalf("node push: %d %s", w.Code, w.Body.String())
	}
	mem := []cockpitapi.MemoryPushEntry{{ID: "e-1", Summary: "wiring check", MachineID: "m-1", MachineLabel: "pusher-label", CreatedAt: "2026-03-04T05:06:00Z"}}
	b, _ = json.Marshal(mem)
	if w := call("POST", cockpitapi.RouteMemory, admin, string(b)); w.Code != 201 {
		t.Fatalf("memory push: %d %s", w.Code, w.Body.String())
	}
	w := call("GET", cockpitapi.RouteMemorySearch+"?q=wiring", read, "")
	var res cockpitapi.FleetMemorySearchResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &res) != nil || len(res.Results) != 1 {
		t.Fatalf("search: %d %s", w.Code, w.Body.String())
	}
	if got := res.Results[0].MachineLabel; got != "registry-label" {
		t.Fatalf("hit label %q, want the node registry's", got)
	}
	var e cockpitapi.MemoryEntry
	w = call("GET", cockpitapi.RouteMemory+"/e-1", read, "")
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.MachineLabel != "registry-label" {
		t.Fatalf("entry: %d %s", w.Code, w.Body.String())
	}
}
