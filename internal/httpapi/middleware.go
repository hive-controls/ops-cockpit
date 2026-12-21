package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// ContentSecurityPolicy is the policy for the same-origin embedded app: no
// inline script or style, no third-party origins, no framing. worker-src and
// manifest-src equal what they would fall back to (script-src, default-src),
// so they allow nothing more: they pin the service worker (/sw.js) and the web
// app manifest to this origin even if a fallback is ever loosened.
const ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; " +
	"font-src 'self'; connect-src 'self'; worker-src 'self'; manifest-src 'self'; object-src 'none'; base-uri 'none'; " +
	"form-action 'self'; frame-ancestors 'none'"

// ChainOptions configures Chain.
type ChainOptions struct {
	Logger *slog.Logger
	// MaxBodyBytes caps every request body; zero means
	// cockpitapi.MaxRequestBytes, the contract's one whole-request cap. A
	// route may apply a smaller cap of its own (ReadJSON, JSONBody.Max) and
	// never a larger one. Only tests set it.
	MaxBodyBytes int64
	// HTTPS is true when browsers reach the server over HTTPS (built-in TLS
	// or a TLS-terminating proxy); it turns on Strict-Transport-Security.
	HTTPS bool
	// Listen and PublicOrigin feed the loopback Host check (see hostGuard).
	// It applies only when Listen is loopback (config.IsLoopbackHost).
	Listen       string
	PublicOrigin string
}

// Chain wraps h in the one middleware chain, outermost first: request
// logging, panic recovery, security headers, loopback Host check,
// request-size cap.
func Chain(h http.Handler, o ChainOptions) http.Handler {
	if o.MaxBodyBytes <= 0 {
		o.MaxBodyBytes = cockpitapi.MaxRequestBytes
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	h = limitBody(h, o.MaxBodyBytes)
	h = hostGuard(h, o.Listen, o.PublicOrigin)
	h = securityHeaders(h, o.HTTPS)
	h = recoverPanics(h, o.Logger)
	return logRequests(h, o.Logger)
}

type requestInfo struct {
	principal auth.Kind
	quiet     bool
}

type infoKey struct{}

func infoFrom(ctx context.Context) *requestInfo {
	i, _ := ctx.Value(infoKey{}).(*requestInfo)
	return i
}

// Quiet marks r as a request the request log writes at debug level, below the
// server's default, when it is answered 2xx. A handler calls it only for a
// request that changed nothing an operator needs to see, such as a daemon's
// claim that finds nothing to do (it claims every few seconds). Any other
// answer, and any request a handler does not mark, is logged at info.
func Quiet(r *http.Request) {
	if info := infoFrom(r.Context()); info != nil {
		info.quiet = true
	}
}

// logRequests writes one structured line per request, at info level except a
// 2xx answer to a request its handler marked Quiet (debug). It logs the path
// without its query string and never logs headers, so credentials in either
// cannot reach the log.
func logRequests(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		info := &requestInfo{}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), infoKey{}, info)))
		principal := string(info.principal)
		if principal == "" {
			principal = "anonymous"
		}
		status, level := sw.statusOrOK(), slog.LevelInfo
		if info.quiet && status >= 200 && status <= 299 {
			level = slog.LevelDebug
		}
		// A 5xx to a client that had already gone away (its request context was cancelled) is not the server's
		// failure: the line says so and is written at debug, so a restart that drops open browser requests
		// leaves no server-error lines at the default level.
		gone := status >= 500 && errors.Is(r.Context().Err(), context.Canceled)
		if gone {
			level = slog.LevelDebug
		}
		attrs := []slog.Attr{
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.Int("status", status),
			slog.Int64("bytes", sw.bytes),
			slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			slog.String("principal", principal),
			slog.String("remote", r.RemoteAddr),
		}
		if gone {
			attrs = append(attrs, slog.Bool("client_gone", true))
		}
		log.LogAttrs(r.Context(), level, "request", attrs...)
	})
}

// recoverPanics turns a handler panic into a bare 500. The panic value and
// stack go to the server log only; the response says nothing about them.
func recoverPanics(next http.Handler, log *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			v := recover()
			if v == nil {
				return
			}
			if v == http.ErrAbortHandler {
				panic(v)
			}
			log.Error("handler panic", "method", r.Method, "path", r.URL.Path,
				"panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			if sw, ok := w.(*statusWriter); ok && sw.status != 0 {
				return // the response has started; the connection just ends short
			}
			WriteError(w, http.StatusInternalServerError, "internal server error", "")
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler, https bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
		if https {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// limitBody refuses a declared oversize body with 413 and caps every other
// body, so a handler's read fails with *http.MaxBytesError past the limit.
func limitBody(next http.Handler, max int64) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > max {
			WriteTooLarge(w, max)
			return
		}
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = http.MaxBytesReader(w, r.Body, max)
		}
		next.ServeHTTP(w, r)
	})
}

// statusWriter records the status and size of a response. It exposes the
// underlying writer through Unwrap so http.ResponseController (flushing,
// per-request deadlines for streams) keeps working.
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (s *statusWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusWriter) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += int64(n)
	return n, err
}

func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) statusOrOK() int {
	if s.status == 0 {
		return http.StatusOK
	}
	return s.status
}

// hostGuard is the DNS-rebinding defence of a loopback bind: a web page on
// another site can make a browser send requests to 127.0.0.1 under its own
// host name, so a loopback-bound server answers only requests whose Host is
// a loopback IP literal or "localhost" with the listen port (any port when
// the listen port is 0), or the public origin's host (a local proxy may
// forward the public Host). Anything else is 403 in the error shape. A
// non-loopback bind is not checked: health checkers and load balancers
// address it by IP.
func hostGuard(next http.Handler, listen, publicOrigin string) http.Handler {
	lhost, lport, err := net.SplitHostPort(listen)
	if err != nil || !config.IsLoopbackHost(lhost) {
		return next
	}
	public := ""
	if u, err := url.Parse(publicOrigin); err == nil {
		public = strings.ToLower(u.Host)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := strings.ToLower(r.Host)
		if (public != "" && host == public) || loopbackHostPort(host, lport) {
			next.ServeHTTP(w, r)
			return
		}
		WriteError(w, http.StatusForbidden, "unexpected Host header",
			"this server is bound to loopback and answers only to loopback addresses, localhost and its public origin")
	})
}

func loopbackHostPort(hostport, port string) bool {
	h, p, err := net.SplitHostPort(hostport)
	if err != nil {
		return false // a loopback bind always has a port; Host must carry it
	}
	if port != "0" && p != port {
		return false
	}
	return config.IsLoopbackHost(h)
}
