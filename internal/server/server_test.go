package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-cockpit/internal/web"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

var (
	readTok  = strings.Repeat("r", auth.MinTokenLength)
	machTok  = strings.Repeat("m", auth.MinTokenLength)
	adminTok = strings.Repeat("a", auth.MinTokenLength)
)

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newServer(t *testing.T, cfg config.Config, feats ...feature.Feature) *Server {
	t.Helper()
	return newServerOpts(t, Options{Deps: feature.Deps{Config: cfg}, Features: feats})
}

func newServerOpts(t *testing.T, o Options) *Server {
	t.Helper()
	v, err := auth.NewStaticTokens(readTok, machTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	if o.Deps.Config.Mode == "" {
		o.Deps.Config.Mode = cockpitapi.MetaModeFleet
	}
	o.Deps.Verifier = auth.Chain{v}
	o.Deps.Logger = quiet()
	o.Version = "test-version"
	s, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func request(t *testing.T, h http.Handler, method, target, token string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func keys(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("not JSON: %q", body)
	}
	return m
}

func TestMetaAnonymousGetsContractAndModeOnly(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	w := request(t, h, "GET", cockpitapi.RouteMeta, "")
	if w.Code != 200 {
		t.Fatalf("status %d", w.Code)
	}
	m := keys(t, w.Body.Bytes())
	if len(m) != 2 || string(m["contract_version"]) != `"`+cockpitapi.ContractVersion+`"` || string(m["mode"]) != `"fleet"` {
		t.Fatalf("anonymous meta = %s", w.Body.String())
	}
	if strings.Contains(w.Body.String(), "test-version") {
		t.Fatal("anonymous meta reveals the server version")
	}
}

func TestMetaReadTierAndAboveGetFullObject(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	for _, tok := range []string{readTok, machTok, adminTok} {
		w := request(t, h, "GET", cockpitapi.RouteMeta, tok)
		if w.Code != 200 {
			t.Fatalf("status %d", w.Code)
		}
		var meta cockpitapi.Meta
		if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
			t.Fatal(err)
		}
		if meta.ContractVersion != cockpitapi.ContractVersion || meta.ServerVersion != "test-version" || meta.Mode != "fleet" {
			t.Fatalf("meta = %+v", meta)
		}
		if _, present := keys(t, w.Body.Bytes())["capabilities"]; present {
			t.Fatalf("capabilities present with no feature: %s", w.Body.String())
		}
	}
}

func TestMetaInvalidTokenIs401(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	if w := request(t, h, "GET", cockpitapi.RouteMeta, strings.Repeat("x", 40)); w.Code != 401 {
		t.Fatalf("status %d", w.Code)
	}
}

func TestLivenessRevealsNothing(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	w := request(t, h, "GET", LivenessPath, "")
	if w.Code != 200 || w.Body.String() != "ok\n" {
		t.Fatalf("%d %q", w.Code, w.Body.String())
	}
}

func TestAPIAndAppRouting(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	// What the page carries depends on what this binary embeds: the app's mount
	// point when the UI is built, else the page saying this build has no UI.
	appPage := "does not include the web UI"
	if web.New().Built() {
		appPage = `id="root"`
	}
	cases := []struct {
		method, path string
		status       int
		contains     string
	}{
		{"GET", "/", 200, appPage},
		{"GET", "/fleet", 200, appPage},
		{"GET", "/v1/unknown", 404, `"error":"not found"`},
		{"GET", "/v1/meta/extra", 404, `"error":"not found"`},
		{"POST", "/v1/meta", 405, `"error":"method not allowed"`},
		{"OPTIONS", "/v1/meta", 405, `"error":"method not allowed"`},
		{"POST", "/v1/bus/messages", 404, `"error":"not found"`},
		{"DELETE", "/v1/session", 404, `"error":"not found"`},
		{"GET", "//v1/meta", 404, `"error":"not found"`},
		{"POST", "/", 405, `"error":"method not allowed"`},
	}
	for _, c := range cases {
		w := request(t, h, c.method, c.path, "")
		if w.Code != c.status || !strings.Contains(w.Body.String(), c.contains) {
			t.Errorf("%s %s: %d %q", c.method, c.path, w.Code, w.Body.String())
		}
		if w.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("%s %s: no CSP", c.method, c.path)
		}
	}
}

func TestTimeoutsConfigured(t *testing.T) {
	s := newServer(t, config.Config{})
	if s.http.ReadHeaderTimeout == 0 || s.http.ReadTimeout == 0 || s.http.WriteTimeout == 0 ||
		s.http.IdleTimeout == 0 || s.http.MaxHeaderBytes == 0 {
		t.Fatalf("missing timeouts: %+v", s.http)
	}
}

func TestGracefulShutdown(t *testing.T) {
	s := newServer(t, config.Config{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()

	resp, err := http.Get("http://" + ln.Addr().String() + LivenessPath)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v on a clean stop", err)
		}
	case <-time.After(ShutdownTimeout + 5*time.Second):
		t.Fatal("Serve did not return after cancel")
	}
	if _, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		t.Fatal("listener still accepting after shutdown")
	}
}

func TestBuiltInTLS(t *testing.T) {
	cert, key := writeSelfSigned(t)
	s := newServer(t, config.Config{TLSCertFile: cert, TLSKeyFile: key})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Serve(ctx, ln) }()

	client := &http.Client{Transport: &http.Transport{ForceAttemptHTTP2: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // self-signed test cert
	resp, err := client.Get("https://" + ln.Addr().String() + cockpitapi.RouteMeta)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("negotiated %s, want HTTP/2", resp.Proto)
	}
	if resp.TLS == nil || resp.StatusCode != 200 || resp.Header.Get("Strict-Transport-Security") == "" {
		t.Fatalf("TLS=%v status=%d HSTS=%q", resp.TLS != nil, resp.StatusCode, resp.Header.Get("Strict-Transport-Security"))
	}
	// Plain HTTP to the TLS listener is not served.
	if r, err := http.Get("http://" + ln.Addr().String() + LivenessPath); err == nil {
		r.Body.Close()
		if r.StatusCode == 200 {
			t.Fatal("plain HTTP served by the TLS listener")
		}
	}
}

func TestBadTLSFilesFailAtStart(t *testing.T) {
	v, _ := auth.NewStaticTokens(readTok, "", "")
	dir := t.TempDir()
	_, err := New(Options{Deps: feature.Deps{Config: config.Config{Mode: "fleet", TLSCertFile: filepath.Join(dir, "c"), TLSKeyFile: filepath.Join(dir, "k")}, Verifier: v, Logger: quiet()}})
	if err == nil {
		t.Fatal("missing certificate accepted")
	}
}

// writeSelfSigned generates a throwaway certificate and key in a temp dir.
// Nothing is committed: the key exists only for the life of the test.
func writeSelfSigned(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "cockpit.example.com"},
		DNSNames:     []string{"cockpit.example.com"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func TestMetaGarbageCredentials(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	for _, hdr := range []string{"Bearer garbage", "Basic Zm9vOmJhcg==", "garbage"} {
		r := httptest.NewRequest("GET", cockpitapi.RouteMeta, nil)
		r.Header.Set("Authorization", hdr)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 401 {
			t.Errorf("meta with %q: status %d, want 401", hdr, w.Code)
		}
	}
}

func TestOpenRoutesIgnoreCredentials(t *testing.T) {
	h := newServer(t, config.Config{}).Handler()
	for _, target := range []string{LivenessPath, "/", "/fleet"} {
		r := httptest.NewRequest("GET", target, nil)
		r.Header.Set("Authorization", "Bearer garbage")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Errorf("%s with garbage Authorization: %d", target, w.Code)
		}
	}
}

func fakeFeature(name, capability, route string) feature.Feature {
	return feature.Feature{
		Name:         name,
		Capabilities: func() []string { return []string{capability} },
		Register: func(rt *httpapi.Router, d feature.Deps) {
			rt.HandleFunc("GET "+route, auth.RequireRead, func(w http.ResponseWriter, r *http.Request) {
				httpapi.WriteJSON(w, 200, map[string]string{"feature": name})
			})
		},
	}
}

// TestFeatureRoutesAndCapabilityAppearTogether is the positive control for
// the stub test in internal/app: what a feature registers is served and
// advertised, sorted, and nothing else is.
func TestFeatureRoutesAndCapabilityAppearTogether(t *testing.T) {
	without := newServer(t, config.Config{}).Handler()
	if w := request(t, without, "GET", "/v1/fake", readTok); w.Code != 404 {
		t.Fatalf("route served without its feature: %d", w.Code)
	}
	s := newServer(t, config.Config{},
		fakeFeature("zeta", "zeta.cap", "/v1/zeta"),
		fakeFeature("fake", "fake.cap", "/v1/fake"))
	h := s.Handler()
	if w := request(t, h, "GET", "/v1/fake", readTok); w.Code != 200 {
		t.Fatalf("feature route: %d", w.Code)
	}
	if w := request(t, h, "GET", "/v1/fake", ""); w.Code != 401 {
		t.Fatalf("feature route tier not enforced: %d", w.Code)
	}
	var meta cockpitapi.Meta
	w := request(t, h, "GET", cockpitapi.RouteMeta, readTok)
	if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if strings.Join(meta.Capabilities, ",") != "fake.cap,zeta.cap" {
		t.Fatalf("capabilities = %v", meta.Capabilities)
	}
	if w := request(t, h, "GET", cockpitapi.RouteMeta, ""); strings.Contains(w.Body.String(), "cap") {
		t.Fatalf("anonymous meta lists capabilities: %s", w.Body.String())
	}
}

func TestFeatureNamesValidated(t *testing.T) {
	v, _ := auth.NewStaticTokens(readTok, "", "")
	for _, feats := range [][]feature.Feature{
		{fakeFeature("dup", "a", "/v1/a"), fakeFeature("dup", "b", "/v1/b")},
		{fakeFeature("Bad Name", "a", "/v1/a")},
	} {
		if _, err := New(Options{Deps: feature.Deps{Verifier: v, Logger: quiet()}, Features: feats}); err == nil {
			t.Errorf("features %v accepted", feats[0].Name)
		}
	}
}

// blockingFeature registers GET /v1/block, which signals when it starts and
// then waits either on its request context or on release.
func blockingFeature(started chan<- struct{}, release <-chan struct{}, honourCtx bool, ended chan<- error) feature.Feature {
	return feature.Feature{
		Name: "block",
		Register: func(rt *httpapi.Router, d feature.Deps) {
			rt.HandleFunc("GET /v1/block", auth.Unauthenticated, func(w http.ResponseWriter, r *http.Request) {
				close(started)
				if honourCtx {
					<-r.Context().Done()
					ended <- r.Context().Err()
					return
				}
				<-release
				ended <- nil
			})
		},
	}
}

func TestShutdownCancelsHandlerContext(t *testing.T) {
	started, ended := make(chan struct{}), make(chan error, 1)
	s := newServerOpts(t, Options{Features: []feature.Feature{blockingFeature(started, nil, true, ended)}})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	go func() {
		if r, err := http.Get("http://" + ln.Addr().String() + "/v1/block"); err == nil {
			r.Body.Close()
		}
	}()
	<-started
	start := time.Now()
	cancel()
	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("handler context ended without an error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handler context not cancelled when shutdown began")
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("shutdown took %v", time.Since(start))
	}
}

// startBlocked serves the blocking feature and starts one client request,
// returning when its handler runs. clientErr receives the client's result.
func startBlocked(t *testing.T, grace time.Duration, release chan struct{}) (cancel context.CancelFunc, done chan error, ended chan error, clientErr chan error) {
	t.Helper()
	started := make(chan struct{})
	ended = make(chan error, 1)
	s := newServerOpts(t, Options{
		Features:        []feature.Feature{blockingFeature(started, release, false, ended)},
		ShutdownTimeout: grace,
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	clientErr = make(chan error, 1)
	go func() {
		r, err := http.Get("http://" + ln.Addr().String() + "/v1/block")
		if err == nil {
			_, err = io.ReadAll(r.Body)
			r.Body.Close()
		}
		clientErr <- err
	}()
	<-started
	return cancel, done, ended, clientErr
}

// TestShutdownForcesCloseAfterTimeout: a handler that ignores its context
// cannot hold shutdown open; after the timeout its connection is closed.
func TestShutdownForcesCloseAfterTimeout(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	cancel, done, _, clientErr := startBlocked(t, 200*time.Millisecond, release)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrForcedClose) {
			t.Fatalf("Serve = %v, want ErrForcedClose", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the shutdown timeout")
	}
	select {
	case err := <-clientErr:
		if err == nil {
			t.Fatal("client got a complete response from a blocked handler")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("connection still open after forced close")
	}
}

// TestServeReturnsOnlyAfterHandlersFinish: after a forced close, Serve still
// waits (bounded) for a running handler, so the store is not closed under it.
func TestServeReturnsOnlyAfterHandlersFinish(t *testing.T) {
	const grace = time.Second
	release := make(chan struct{})
	cancel, done, ended, _ := startBlocked(t, grace, release)
	cancel()
	time.AfterFunc(grace+grace/2, func() { close(release) }) // after the forced close, within the wait
	select {
	case err := <-done:
		t.Fatalf("Serve returned (%v) while a handler was still running", err)
	case <-ended:
	}
	select {
	case err := <-done:
		if !errors.Is(err, ErrForcedClose) {
			t.Fatalf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not return after the handler finished")
	}
}

func TestBuiltInTLSAlsoServesHTTP1(t *testing.T) {
	cert, key := writeSelfSigned(t)
	s := newServer(t, config.Config{TLSCertFile: cert, TLSKeyFile: key})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = s.Serve(ctx, ln) }()
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"http/1.1"}}, // self-signed test cert
		TLSNextProto:    map[string]func(string, *tls.Conn) http.RoundTripper{},
	}}
	resp, err := client.Get("https://" + ln.Addr().String() + LivenessPath)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 1 || resp.StatusCode != 200 {
		t.Fatalf("%s %d", resp.Proto, resp.StatusCode)
	}
}

// TestCheckBound: a bind on the name localhost must have bound a loopback
// address, or the server refuses (fail closed); a literal or a non-loopback
// listen address is not affected.
func TestCheckBound(t *testing.T) {
	loop := &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 8740}
	other := &net.TCPAddr{IP: net.ParseIP("192.0.2.1"), Port: 8740}
	if err := checkBound("localhost:8740", loop); err != nil {
		t.Fatalf("localhost bound to loopback: %v", err)
	}
	if err := checkBound("localhost:8740", other); !errors.Is(err, config.ErrInsecureBind) {
		t.Fatalf("localhost bound to %s: %v, want ErrInsecureBind", other, err)
	}
	if err := checkBound("0.0.0.0:8740", other); err != nil {
		t.Fatalf("non-loopback listen address: %v", err)
	}
	// End to end: listening on localhost binds loopback and serves.
	ln, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Skip("no localhost on this machine:", err)
	}
	defer ln.Close()
	if err := checkBound("localhost:0", ln.Addr()); err != nil {
		t.Fatalf("real localhost listener: %v", err)
	}
}

// TestADatabaseWithoutItsGateIsRefused: the handle in the deps must be one the
// store made, which owns the database's write gate; a zero handle would give
// the lanes nothing to write through, so the server refuses to start with it
// (and starts with the handle Open returns, or with none, as the unit tests of
// the core routes do).
func TestADatabaseWithoutItsGateIsRefused(t *testing.T) {
	v, _ := auth.NewStaticTokens(readTok, "", "")
	if _, err := New(Options{Deps: feature.Deps{DB: &store.DB{}, Verifier: v, Logger: quiet()}}); err == nil {
		t.Fatal("a database handle without a write gate was accepted")
	}
	db := storetest.Open(t, t.TempDir())
	t.Cleanup(func() { _ = db.Close() })
	s, err := New(Options{Deps: feature.Deps{DB: db, Verifier: v, Logger: quiet()}})
	if err != nil {
		t.Fatalf("a handle from store.Open was refused: %v", err)
	}
	s.Close()
}
