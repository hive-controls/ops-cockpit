package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"strings"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// APIPrefix is the path space of the HTTP API. Nothing under it is ever
// answered by the fallback (the web app).
const APIPrefix = "/v1/"

// Router is the server's one router. Every route is registered through Handle
// with the auth.Tier it requires; there is no way to register a route without
// one. Dispatch, in order:
//
//  1. A path that is not canonical (for example "//v1/meta" or "/a/../b")
//     answers 404; nothing is redirected.
//  2. A registered route answers.
//  3. A registered path with another method answers 405 with Allow.
//  4. A path under /v1/ (or /v1 itself) answers 404.
//  5. A GET or HEAD goes to the fallback (the web app), if one is set;
//     any other method answers 405. Without a fallback, 404.
//
// Every non-2xx answer is the cockpitapi.ErrorBody shape.
type Router struct {
	mux      *http.ServeMux
	verifier auth.Verifier
	log      *slog.Logger
	fallback http.Handler
	patterns []string
	tiers    []auth.Tier // tiers[i] is the tier of patterns[i]
}

// NewRouter returns a Router that authenticates through v.
func NewRouter(v auth.Verifier, log *slog.Logger) *Router {
	if v == nil {
		panic("httpapi: NewRouter needs a Verifier")
	}
	if log == nil {
		log = slog.Default()
	}
	return &Router{mux: http.NewServeMux(), verifier: v, log: log}
}

var methods = map[string]bool{
	http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true,
}

// Handle registers h for pattern, a net/http ServeMux pattern that must begin
// with a method ("GET /v1/meta"). tier is the access the route requires; see
// package auth for the three route kinds. Handle panics on a missing method
// or an unset tier, so a mistake fails at start-up, never as an open route.
func (rt *Router) Handle(pattern string, tier auth.Tier, h http.Handler) {
	method, _, ok := strings.Cut(pattern, " ")
	if !ok || !methods[method] {
		panic(fmt.Sprintf("httpapi: route %q must start with an HTTP method", pattern))
	}
	if _, p, _ := strings.Cut(pattern, " "); strings.HasSuffix(p, "/") && p != "/" {
		panic(fmt.Sprintf("httpapi: route %q ends in /; subtree patterns are not used, so the mux never redirects", pattern))
	}
	if !tier.Valid() {
		panic(fmt.Sprintf("httpapi: route %q has no tier; pass auth.Unauthenticated, auth.Optional or a Require* tier", pattern))
	}
	if tier == auth.RequirePerson && (method == http.MethodGet || method == http.MethodHead) {
		// The session profile checks the Origin only on a state-changing
		// method, so a person route must be one.
		panic(fmt.Sprintf("httpapi: route %q: the person tier is for state-changing methods only", pattern))
	}
	rt.mux.Handle(pattern, rt.authorize(tier, h))
	rt.patterns = append(rt.patterns, pattern)
	rt.tiers = append(rt.tiers, tier)
}

// Patterns returns the registered route patterns, in registration order.
func (rt *Router) Patterns() []string { return append([]string(nil), rt.patterns...) }

// Tiers returns the tier of each registered route, by its pattern.
func (rt *Router) Tiers() map[string]auth.Tier {
	m := make(map[string]auth.Tier, len(rt.patterns))
	for i, p := range rt.patterns {
		m[p] = rt.tiers[i]
	}
	return m
}

// HandleFunc is Handle for a function.
func (rt *Router) HandleFunc(pattern string, tier auth.Tier, f http.HandlerFunc) {
	rt.Handle(pattern, tier, f)
}

// Fallback sets the handler for GET and HEAD requests outside the API that
// match no route: the web app. It never verifies a credential.
func (rt *Router) Fallback(h http.Handler) { rt.fallback = h }

type principalKey struct{}

// PrincipalFrom returns the request's verified principal. ok is false for an
// anonymous request (possible only on Unauthenticated and Optional routes).
func PrincipalFrom(ctx context.Context) (p auth.Principal, ok bool) {
	p, ok = ctx.Value(principalKey{}).(auth.Principal)
	return p, ok
}

func (rt *Router) authorize(tier auth.Tier, h http.Handler) http.Handler {
	if tier == auth.Unauthenticated {
		return h // never verifies: any credential is ignored
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := rt.verifier.Verify(r)
		switch {
		case err == nil:
		case errors.Is(err, auth.ErrNoCredential):
			if tier == auth.Optional {
				h.ServeHTTP(w, r)
				return
			}
			unauthorized(w, "authentication required", "this route requires the "+tier.String()+" tier")
			return
		case errors.Is(err, auth.ErrInvalidCredential), errors.Is(err, auth.ErrUnrecognizedCredential):
			unauthorized(w, "invalid credential", "send a valid bearer token for this server")
			return
		case errors.Is(err, auth.ErrForbidden):
			hint := ""
			var fe *auth.ForbiddenError
			if errors.As(err, &fe) {
				hint = fe.Hint
			}
			WriteError(w, http.StatusForbidden, "forbidden", hint)
			return
		case ClientGone(r, err):
			// The client left while its credential was being looked up: nothing failed. The answer goes nowhere; it
			// is the one 503 a busy or ended request gets (WriteDatabaseError), and the log says why at debug.
			rt.log.Debug("credential verification: the request ended before the lookup answered; answered 503", "path", r.URL.Path, "err", err)
			WriteBusy(w)
			return
		default:
			rt.log.Error("credential verification failed", "path", r.URL.Path, "err", err)
			WriteError(w, http.StatusInternalServerError, "internal server error", "")
			return
		}
		if !p.SatisfiesRequest(tier, r.Method) {
			WriteError(w, http.StatusForbidden, "forbidden", "this route requires the "+tier.String()+" tier")
			return
		}
		if info := infoFrom(r.Context()); info != nil {
			info.principal = p.Kind
		}
		h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	})
}

// unauthorized answers 401, which the kit client reads as "token invalid":
// it re-resolves its token once and retries. Authorization failures use 403.
func unauthorized(w http.ResponseWriter, msg, hint string) {
	w.Header().Set("WWW-Authenticate", `Bearer realm="ops-cockpit"`)
	WriteError(w, http.StatusUnauthorized, msg, hint)
}

// IsAPIPath reports whether p is in the API's path space.
func IsAPIPath(p string) bool {
	return p == strings.TrimSuffix(APIPrefix, "/") || strings.HasPrefix(p, APIPrefix)
}

func canonical(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	c := path.Clean(p)
	return c == p || (strings.HasSuffix(p, "/") && c+"/" == p)
}

// ServeHTTP implements the dispatch order in the Router comment.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !canonical(r.URL.Path) {
		WriteError(w, http.StatusNotFound, "not found", "the path is not in canonical form")
		return
	}
	if _, pattern := rt.mux.Handler(r); pattern != "" {
		rt.mux.ServeHTTP(w, r)
		return
	}
	// Ask the mux why nothing matched, discarding its plain-text answer.
	rec := &headerRecorder{header: http.Header{}}
	rt.mux.ServeHTTP(rec, r)
	if rec.status == http.StatusMethodNotAllowed {
		allow := rec.header.Get("Allow")
		w.Header().Set("Allow", allow)
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "allowed: "+allow)
		return
	}
	switch {
	case IsAPIPath(r.URL.Path) || rt.fallback == nil:
		WriteError(w, http.StatusNotFound, "not found", "")
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		rt.fallback.ServeHTTP(w, r)
	default:
		w.Header().Set("Allow", "GET, HEAD")
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "allowed: GET, HEAD")
	}
}

// headerRecorder captures the status and headers of the mux's fallback
// response and discards its plain-text body.
type headerRecorder struct {
	header http.Header
	status int
}

func (h *headerRecorder) Header() http.Header { return h.header }
func (h *headerRecorder) WriteHeader(code int) {
	if h.status == 0 {
		h.status = code
	}
}
func (h *headerRecorder) Write(b []byte) (int, error) {
	if h.status == 0 {
		h.status = http.StatusOK
	}
	return len(b), nil
}
