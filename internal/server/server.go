// Package server composes the HTTP server: it builds the one Router, mounts
// the core routes and every feature's routes with their tiers, wraps them in
// the middleware chain, and runs the listener (plain HTTP, or built-in TLS
// with HTTP/2) until its context ends.
//
// Features are not listed here: they arrive in Options.Features from the one
// wiring list (internal/app), and meta advertises exactly their capabilities.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/web"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Timeouts applied to every connection. A streaming handler that must outlive
// WriteTimeout clears its own deadline with http.ResponseController.
const (
	ReadHeaderTimeout = 10 * time.Second
	ReadTimeout       = 30 * time.Second
	WriteTimeout      = 60 * time.Second
	IdleTimeout       = 120 * time.Second
	MaxHeaderBytes    = 64 << 10
	ShutdownTimeout   = 10 * time.Second
)

// LivenessPath answers 200 while the process serves HTTP. It is outside /v1/
// because it is for process supervisors, not part of the API contract.
const LivenessPath = "/healthz"

// Options are the server's inputs.
type Options struct {
	// Deps are passed to every feature. New sets Deps.BaseContext.
	Deps feature.Deps
	// Features are registered in order after the core routes.
	Features []feature.Feature
	// Version is this binary's version, reported in the full meta object.
	Version string
	// ShutdownTimeout bounds graceful shutdown; zero means ShutdownTimeout.
	ShutdownTimeout time.Duration
}

// Server is a configured, not yet running, HTTP server.
type Server struct {
	deps       feature.Deps
	http       *http.Server
	tls        bool
	stopBase   context.CancelFunc
	inflight   sync.WaitGroup
	grace      time.Duration
	capability []string
}

var featureName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// New builds the server. With built-in TLS it loads the certificate now, so a
// bad certificate or key fails at start-up.
func New(o Options) (*Server, error) {
	d := o.Deps
	if d.Verifier == nil {
		return nil, errors.New("server: no verifier")
	}
	if d.DB != nil {
		if err := d.DB.Check(); err != nil { // a handle without its gate would let a lane write around it
			return nil, fmt.Errorf("server: %w", err)
		}
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Publisher == nil {
		d.Publisher = feature.NopPublisher{}
	}
	base, stopBase := context.WithCancel(context.Background())
	d.BaseContext = base
	s := &Server{deps: d, stopBase: stopBase, grace: o.ShutdownTimeout}
	if s.grace <= 0 {
		s.grace = ShutdownTimeout
	}

	rt := httpapi.NewRouter(d.Verifier, d.Logger)
	caps, err := s.routes(rt, o)
	if err != nil {
		stopBase()
		return nil, err
	}
	s.capability = caps

	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.inflight.Add(1)
		defer s.inflight.Done()
		rt.ServeHTTP(w, r)
	})
	s.http = &http.Server{
		Handler: httpapi.Chain(counted, httpapi.ChainOptions{
			Logger: d.Logger,
			HTTPS:  d.Config.TLS() || d.Config.BehindTLSProxy,
			// Loopback Host check (DNS-rebinding defence).
			Listen:       d.Config.Listen,
			PublicOrigin: d.Config.PublicOrigin,
		}),
		ReadHeaderTimeout: ReadHeaderTimeout,
		ReadTimeout:       ReadTimeout,
		WriteTimeout:      WriteTimeout,
		IdleTimeout:       IdleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(d.Logger.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return base },
	}
	if d.Config.TLS() {
		cert, err := tls.LoadX509KeyPair(d.Config.TLSCertFile, d.Config.TLSKeyFile)
		if err != nil {
			stopBase()
			return nil, fmt.Errorf("load TLS certificate and key: %w", err)
		}
		s.http.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
		s.tls = true
	}
	return s, nil
}

// routes mounts the core routes, then each feature in order, and returns the
// sorted capabilities the features advertise.
func (s *Server) routes(rt *httpapi.Router, o Options) ([]string, error) {
	seen := map[string]bool{}
	set := map[string]bool{}
	for _, f := range o.Features {
		if !featureName.MatchString(f.Name) || seen[f.Name] {
			return nil, fmt.Errorf("server: feature name %q is invalid or repeated", f.Name)
		}
		seen[f.Name] = true
		if f.Capabilities != nil {
			for _, c := range f.Capabilities() {
				set[c] = true
			}
		}
	}
	caps := make([]string, 0, len(set))
	for c := range set {
		caps = append(caps, c)
	}
	sort.Strings(caps)

	rt.Handle("GET "+cockpitapi.RouteMeta, auth.Optional, metaHandler(s.deps.Config.Mode, o.Version, caps))
	rt.HandleFunc("GET "+LivenessPath, auth.Unauthenticated, liveness)
	for _, f := range o.Features {
		if f.Register != nil {
			f.Register(rt, s.deps)
		}
	}
	rt.Fallback(web.New())
	return caps, nil
}

// Capabilities returns what meta advertises.
func (s *Server) Capabilities() []string { return append([]string(nil), s.capability...) }

// Close ends the server's base context, so long-lived handlers and the
// goroutines features started in Register stop. It is the owner's stop for
// a server that is built but not served, or no longer served (tests, a
// failed start); Serve does the same when it returns. Calling it more than
// once is harmless.
func (s *Server) Close() { s.stopBase() }

// Handler returns the complete HTTP handler, middleware included.
func (s *Server) Handler() http.Handler { return s.http.Handler }

// ListenAndServe listens on the configured address and serves until ctx ends.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.deps.Config.Listen)
	if err != nil {
		s.stopBase()
		return err
	}
	if err := checkBound(s.deps.Config.Listen, ln.Addr()); err != nil {
		_ = ln.Close()
		s.stopBase()
		return err
	}
	return s.Serve(ctx, ln)
}

// checkBound keeps the bind rule honest for a loopback name: config treats
// "localhost" as loopback without resolving it, so the address actually
// bound must be loopback, or the server refuses to serve (fail closed).
func checkBound(listen string, bound net.Addr) error {
	host, _, err := net.SplitHostPort(listen)
	if err != nil || !config.IsLoopbackHost(host) {
		return nil
	}
	if a, ok := bound.(*net.TCPAddr); ok && a.IP.IsLoopback() {
		return nil
	}
	return fmt.Errorf("--listen %q: %w: it bound %s, which is not loopback", listen, config.ErrInsecureBind, bound)
}

// ErrForcedClose is returned when graceful shutdown timed out and open
// connections were closed.
var ErrForcedClose = errors.New("graceful shutdown timed out; connections were closed")

// Serve serves on ln until ctx ends, then shuts down: it cancels the base
// context (so long-lived handlers end), stops accepting, waits up to the
// shutdown timeout for in-flight requests, closes what remains, and returns
// only once no handler is running (or a second timeout has passed), so the
// caller may close the store afterwards.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	defer s.stopBase()
	scheme := "http"
	if s.tls {
		scheme = "https"
	}
	s.deps.Logger.Info("serving", "addr", ln.Addr().String(), "scheme", scheme, "mode", s.deps.Config.Mode)

	errc := make(chan error, 1)
	go func() {
		if s.tls {
			errc <- s.http.ServeTLS(ln, "", "") // ServeTLS enables HTTP/2 via ALPN
		} else {
			errc <- s.http.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}

	s.deps.Logger.Info("shutting down")
	s.stopBase()
	sctx, cancel := context.WithTimeout(context.Background(), s.grace)
	defer cancel()
	var result error
	if err := s.http.Shutdown(sctx); err != nil {
		s.deps.Logger.Error("graceful shutdown timed out; closing connections", "timeout", s.grace.String())
		_ = s.http.Close()
		result = ErrForcedClose
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	done := make(chan struct{})
	go func() { s.inflight.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(s.grace):
		s.deps.Logger.Error("handlers still running after shutdown", "timeout", s.grace.String())
		result = ErrForcedClose
	}
	return result
}

func liveness(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte("ok\n"))
}
