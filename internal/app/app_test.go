package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func TestWiringOrderIsFixed(t *testing.T) {
	var names []string
	for _, f := range offFeatures() {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, ","); got != "session,bus,memory,nodes,rooms,approvals,webpush,stream,retention" {
		t.Fatalf("wiring order %s", got)
	}
}

// contractRoutes are the paths of the wire contract, outside the server's
// core routes (meta). They change with the contract, not with features.
var contractRoutes = []string{
	cockpitapi.RouteSession, cockpitapi.RouteEvents, cockpitapi.RouteFleetEventsStream, cockpitapi.RouteFleetIndex,
	cockpitapi.RouteFleetNodes, cockpitapi.RouteBusMessages, cockpitapi.RouteBusClaim, cockpitapi.RouteBusComplete,
	cockpitapi.RouteBusRelease, cockpitapi.RouteBusRead, cockpitapi.RouteRooms, cockpitapi.RouteRoomsListed,
	cockpitapi.RouteRoomsSeatsTake, cockpitapi.RouteRoomsRead, cockpitapi.RouteRoomsPost, cockpitapi.RouteRoomsBrief,
	cockpitapi.RouteRoomsJoin, cockpitapi.RouteRoomsLeave, cockpitapi.RouteRoomsPass, cockpitapi.RouteRoomsBusy,
	cockpitapi.RouteRoomsPin, cockpitapi.RouteRoomsRequest, cockpitapi.RouteRoomsRequests,
	cockpitapi.RouteRoomsRequestConfirm, cockpitapi.RouteRoomsReact, cockpitapi.RouteRoomsWait,
	cockpitapi.RouteRoomsRelayClaim, cockpitapi.RouteRoomsRelayDone, cockpitapi.RouteMemory, cockpitapi.RouteMemorySearch,
	cockpitapi.RouteApprovals, cockpitapi.RouteApprovalEnrolments,
}

var methods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}

// TestUnservedRoutesAndCapabilities holds for any set of wired features, so
// no lane edits it: the routes the features register are recorded by calling
// each feature's Register on its own router; every contract path that no
// recorded pattern matches answers 404 in the error shape (nothing is
// assumed about served paths, which their lanes test); and meta advertises
// exactly the sorted union of the features' capabilities.
func TestUnservedRoutesAndCapabilities(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	db, err := OpenStore(context.Background(), dir, quiet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: dir, PublicOrigin: "http://127.0.0.1:8740",
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime}
	st := stream.New()
	sess := session.New(cfg)
	t.Cleanup(sess.Close) // after cancel, before the store closes
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := sess.Open(db); err != nil {
		t.Fatal(err)
	}
	feats := features(cfg, st, sess, webpush.New(cfg, nil))

	recorded := http.NewServeMux()
	union := map[string]bool{}
	for _, f := range feats {
		rec := httpapi.NewRouter(auth.Chain{}, quiet)
		if f.Register != nil {
			f.Register(rec, feature.Deps{DB: db, Config: cfg, Logger: quiet, BaseContext: ctx, Publisher: st, Verifier: auth.Chain{}})
		}
		for _, p := range rec.Patterns() {
			recorded.HandleFunc(p, func(http.ResponseWriter, *http.Request) {})
		}
		if f.Capabilities != nil {
			for _, c := range f.Capabilities() {
				union[c] = true
			}
		}
	}

	read := strings.Repeat("r", auth.MinTokenLength)
	static, err := auth.NewStaticTokens(read, "", "")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := server.New(server.Options{
		Deps:     feature.Deps{DB: db, Verifier: auth.Chain{static}, Logger: quiet, Config: cfg, Publisher: st},
		Features: feats,
		Version:  "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close) // runs before sess.Close and the store's close

	want := make([]string, 0, len(union))
	for c := range union {
		want = append(want, c)
	}
	sort.Strings(want)
	if got := srv.Capabilities(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("capabilities %v, want the features' union %v", got, want)
	}

	h := srv.Handler()
	unserved := 0
	for _, path := range contractRoutes {
		served := false
		for _, m := range methods {
			if _, pattern := recorded.Handler(httptest.NewRequest(m, path, nil)); pattern != "" {
				served = true
			}
		}
		if served {
			continue
		}
		unserved++
		for _, m := range methods {
			r := httptest.NewRequest(m, path, nil)
			r.Header.Set("Authorization", "Bearer "+read)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusNotFound {
				t.Errorf("%s %s: %d, want 404 (no feature serves it)", m, path, w.Code)
				continue
			}
			if m == "HEAD" {
				continue
			}
			var e cockpitapi.ErrorBody
			if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Error == "" {
				t.Errorf("%s %s: not the error shape: %q", m, path, w.Body.String())
			}
		}
	}
	t.Logf("%d contract paths unserved by the wired features", unserved)
}

func TestStubPublisherNeverBlocks(t *testing.T) {
	var p feature.Publisher = stream.New()
	for i := 0; i < 1000; i++ {
		p.Publish(cockpitapi.StreamEventBus, "id")
	}
}
