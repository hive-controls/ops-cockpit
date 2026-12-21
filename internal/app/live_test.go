package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// live is the real server over HTTP: the app's feature list, the verifier
// chain and the shared feature.Deps built as Run builds them, and a database
// in a temporary directory. The tests that need every lane together use it.
type live struct {
	t      *testing.T
	dir    string
	origin string
	db     *store.DB
	toks   *session.Tokens
	client *http.Client
	read   string // a read-tier bearer
	shared string // the shared machine-tier bearer; empty unless liveOpts.tiers
	admin  string // the admin-tier bearer; empty unless liveOpts.tiers
	login  string // the login secret
	stop   context.CancelFunc
	served chan error // Serve's result, once it has returned
	once   sync.Once
	result error
}

// liveOpts tune a live server for a test that needs it: a ping interval and a
// session idle timeout of milliseconds.
type liveOpts struct {
	ping time.Duration
	idle time.Duration
	max  time.Duration // session maximum lifetime
	// approvals turns the approvals lane on; tiers adds the static shared
	// machine token and the admin token to the read token.
	approvals, tiers bool
	// push, when set, turns web push on with this sender in place of the
	// real one (approvals must be on too).
	push webpush.Pusher
	// dir is the data directory; empty: a new temporary one.
	dir string
}

func startLive(t *testing.T) *live { return startLiveWith(t, liveOpts{}) }

func startLiveWith(t *testing.T, o liveOpts) *live {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dir := o.dir
	if dir == "" {
		dir = t.TempDir()
	}
	w := &live{t: t, dir: dir, origin: "http://" + ln.Addr().String(),
		read: strings.Repeat("r", auth.MinTokenLength), login: strings.Repeat("l", auth.MinTokenLength), served: make(chan error, 1)}
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: w.dir, Listen: ln.Addr().String(), PublicOrigin: w.origin,
		LoginSecret: config.Secret(w.login), Sources: map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
		Approvals: o.approvals}
	if o.push != nil {
		cfg.WebPush, cfg.WebPushContact = true, "mailto:ops@example.com"
	}
	if o.tiers {
		w.shared, w.admin = strings.Repeat("s", auth.MinTokenLength), strings.Repeat("a", auth.MinTokenLength)
	}
	if o.idle > 0 {
		cfg.SessionIdleTimeout = o.idle
	}
	if o.max > 0 {
		cfg.SessionMaxLifetime = o.max
	}
	st := stream.New()
	if o.ping > 0 {
		st = stream.NewWithPingInterval(o.ping)
	}
	sess := session.New(cfg)
	wp := webpush.New(cfg, o.push)
	feats := features(cfg, st, sess, wp)
	w.db, err = openStore(context.Background(), w.dir, feats, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.db.Close() })
	t.Cleanup(wp.Close) // after the server stops, before the database closes
	if err := sess.Open(w.db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sess.Close)
	static, err := auth.NewStaticTokens(w.read, w.shared, w.admin)
	if err != nil {
		t.Fatal(err)
	}
	vs := sess.Verifiers()
	w.toks = vs[0].(*session.Tokens)
	srv, err := server.New(server.Options{Deps: newDeps(cfg, quiet, w.db, append(auth.Chain{static}, vs...), st, sess, wp.Notifier()),
		Features: feats, Version: "test", ShutdownTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	w.stop = stop
	go func() { w.served <- srv.Serve(ctx, ln) }()
	t.Cleanup(func() { _ = w.shutdown() })
	w.client = &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 32}, Timeout: 20 * time.Second}
	return w
}

// shutdown ends the server as the operator does (the context Serve was given
// is cancelled) and returns what Serve returned; a second call returns the
// same.
func (w *live) shutdown() error {
	w.once.Do(func() { w.stop(); w.result = <-w.served })
	return w.result
}

// token issues a per-machine token.
func (w *live) token(machine string) string {
	w.t.Helper()
	_, tok, err := w.toks.Issue(context.Background(), machine)
	if err != nil {
		w.t.Fatal(err)
	}
	return tok
}

// issued is a per-machine token and its record id.
type issued struct{ id, tok string }

func (w *live) issue(machine string) issued {
	w.t.Helper()
	rec, tok, err := w.toks.Issue(context.Background(), machine)
	if err != nil {
		w.t.Fatal(err)
	}
	return issued{id: rec.ID, tok: tok}
}

// answer is what a request got.
type answer struct {
	status int
	header http.Header
	body   []byte
	took   time.Duration
	err    error
}

func (w *live) do(method, path, bearer string, body []byte, hdr ...string) answer {
	req, err := http.NewRequest(method, w.origin+path, bytes.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	start := time.Now()
	resp, err := w.client.Do(req)
	a := answer{took: time.Since(start), err: err}
	if err == nil {
		a.body, _ = io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		a.status, a.header = resp.StatusCode, resp.Header
	}
	return a
}

var payloadSeq atomic.Int64

// writeRequest is one valid write of a lane ("bus", "memory", "nodes" with the
// bearer of a per-machine token for machine; "session": a sign-in).
func (w *live) writeRequest(lane, machine, bearer string) answer {
	n := payloadSeq.Add(1)
	switch lane {
	case "bus":
		id := fmt.Sprintf("c-%d", n)
		return w.do("POST", cockpitapi.RouteBusMessages, bearer, mustMarshal(w.t, []cockpitapi.BusEnvelope{{ID: id, FromProject: "sender", ToProject: "arena",
			MachineID: machine, Kind: "note", Subject: "subject " + id, Body: strings.Repeat("b", 1500), CreatedAt: "2026-12-14T10:00:00Z"}}))
	case "memory":
		id := fmt.Sprintf("e-%d", n)
		return w.do("POST", cockpitapi.RouteMemory, bearer, mustMarshal(w.t, []cockpitapi.MemoryPushEntry{{ID: id, OriginID: id, TopType: "memory",
			Subtype: "decision", Action: "decision", Summary: "entry " + id, Narrative: strings.Repeat("n", 1500), ContentHash: "h-" + id,
			CreatedAt: "2026-05-30T10:00:00Z", MachineID: machine}}))
	case "nodes":
		return w.do("POST", cockpitapi.RouteFleetNodes, bearer, mustMarshal(w.t, cockpitapi.NodePushRequest{Label: "node-" + strconv.FormatInt(n, 10),
			Inventory: cockpitapi.NodeInventory{Version: 1, MachineID: machine, OpskitVersion: "v0.1.0", Commit: "abc1234", OS: "linux", Arch: "amd64",
				CollectedAt: "2026-03-04T05:06:00Z"}}))
	case "session":
		return w.do("POST", cockpitapi.RouteSession, "", mustMarshal(w.t, cockpitapi.SessionRequest{LoginSecret: w.login}), "Origin", w.origin)
	}
	w.t.Fatalf("unknown lane %q", lane)
	return answer{}
}

// rows counts the rows a lane's write adds.
func (w *live) rows(lane string) int {
	w.t.Helper()
	table := map[string]string{"bus": "bus_messages", "memory": "memory_entries", "nodes": "nodes_inventory", "session": "session_human_sessions"}[lane]
	var n int
	if err := w.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

var lanes = []string{"bus", "memory", "nodes", "session"}
