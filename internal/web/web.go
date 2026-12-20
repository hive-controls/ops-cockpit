// Package web serves the embedded single-page app.
//
// Two directories are embedded. dist/ holds the built app: it is the output of
// the UI build (see web/ and `make build`), is never committed, and contains
// only a placeholder file in a fresh clone, so `go build ./...` works with no
// Node.js. fallback/ is a committed page that says, honestly, that this build
// has no web UI. New serves dist/ when it has an index.html and fallback/
// otherwise; Built reports which.
//
// Rules: a request for an existing file serves that file; a request that
// matches no file serves index.html, so the app can own its client-side
// routes, unless it looks like a request for a static file (a single path
// segment with a file extension, or anything under /assets/), which is 404.
// A client route may therefore contain a dot in a deeper segment, such as
// /fleet/machines/host.example. Paths under /v1/ are the API's and are never
// answered here, so the app can never shadow an API route. Every response
// carries a content-hash ETag and "Cache-Control: no-cache", so browsers
// revalidate and a new binary's assets are picked up at once.
package web

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
)

// all: includes dist/.gitkeep, the committed placeholder that keeps the
// directory (and so the embed pattern) valid before any UI is built.
//
//go:embed all:dist
var dist embed.FS

//go:embed fallback
var fallback embed.FS

type asset struct {
	body        []byte
	etag        string
	contentType string
}

// Handler serves the embedded app.
type Handler struct {
	assets map[string]asset
	built  bool
}

// New returns a Handler over the built app when this binary embeds one, and
// over the "no web UI in this build" page otherwise.
func New() *Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	fb, err := fs.Sub(fallback, "fallback")
	if err != nil {
		panic(err)
	}
	return choose(sub, fb)
}

// choose serves built when it has an index.html, else fb.
func choose(built, fb fs.FS) *Handler {
	if _, err := fs.Stat(built, "index.html"); err == nil {
		h := newHandler(built)
		h.built = true
		return h
	}
	return newHandler(fb)
}

// Built reports whether the handler serves a built web UI (true) or the page
// saying this build has none (false).
func (h *Handler) Built() bool { return h.built }

func newHandler(fsys fs.FS) *Handler {
	h := &Handler{assets: map[string]asset{}}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if strings.HasPrefix(path.Base(p), ".") {
			return nil // placeholders such as .gitkeep are not served
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		ct := mime.TypeByExtension(path.Ext(p))
		if ct == "" {
			ct = "application/octet-stream"
		}
		h.assets["/"+p] = asset{body: b, etag: `"` + hex.EncodeToString(sum[:16]) + `"`, contentType: ct}
		return nil
	})
	if err != nil {
		panic(err)
	}
	if _, ok := h.assets["/index.html"]; !ok {
		panic("web: dist has no index.html")
	}
	return h
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := path.Clean("/" + r.URL.Path)
	if httpapi.IsAPIPath(p) { // defence in depth: the Router already never sends these here
		httpapi.WriteError(w, http.StatusNotFound, "not found", "")
		return
	}
	if p == "/" {
		p = "/index.html"
	}
	a, ok := h.assets[p]
	if !ok {
		if looksLikeStaticFile(p) {
			httpapi.WriteError(w, http.StatusNotFound, "not found", "")
			return
		}
		a = h.assets["/index.html"]
	}
	hd := w.Header()
	if strings.HasPrefix(p, "/assets/") {
		// Content-hashed by the build: a changed file has a new name.
		hd.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		hd.Set("Cache-Control", "no-cache")
	}
	hd.Set("ETag", a.etag)
	hd.Set("Content-Type", a.contentType)
	if match := r.Header.Get("If-None-Match"); match != "" && match == a.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	_, _ = w.Write(a.body)
}

// looksLikeStaticFile reports whether a path that matched no asset was a
// request for a file rather than for a client route: a path under /assets/, or
// a single segment with an extension. A deeper segment may contain a dot (a
// machine id such as build.01), so it is a client route.
func looksLikeStaticFile(p string) bool {
	if strings.HasPrefix(p, "/assets/") {
		return true
	}
	return path.Ext(p) != "" && strings.Count(p, "/") == 1
}
