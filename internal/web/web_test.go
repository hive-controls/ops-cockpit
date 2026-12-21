package web

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func testHandler() *Handler {
	return newHandler(fstest.MapFS{
		"index.html":    {Data: []byte("<!doctype html><p>app</p>")},
		"assets/app.js": {Data: []byte("console.log(1)")},
	})
}

func get(h http.Handler, target string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestServesFilesAndFallback(t *testing.T) {
	h := testHandler()
	cases := []struct {
		path     string
		status   int
		ct, body string
	}{
		{"/", 200, "text/html", "app"},
		{"/index.html", 200, "text/html", "app"},
		{"/assets/app.js", 200, "javascript", "console.log"},
		{"/fleet/board", 200, "text/html", "app"}, // client-side route
		{"/missing.js", 404, "application/json", "not found"},
	}
	for _, c := range cases {
		w := get(h, c.path, nil)
		if w.Code != c.status || !strings.Contains(w.Header().Get("Content-Type"), c.ct) || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s: %d %q %q", c.path, w.Code, w.Header().Get("Content-Type"), w.Body.String())
		}
	}
}

// TestNeverShadowsAPI is the negative control for the fallback rule.
func TestNeverShadowsAPI(t *testing.T) {
	h := testHandler()
	for _, p := range []string{"/v1", "/v1/", "/v1/unknown", "/v1/fleet/board", "/v1/../v1/x"} {
		w := get(h, p, nil)
		if w.Code != 404 || strings.Contains(w.Body.String(), "app") {
			t.Errorf("%s served by the app: %d %q", p, w.Code, w.Body.String())
		}
	}
}

func TestAssetCachingPolicy(t *testing.T) {
	h := newHandler(fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><p>app</p>")},
		"theme-init.js":        {Data: []byte("x")},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
		"assets/style-abc.css": {Data: []byte("a{}")},
	})
	for p, want := range map[string]string{
		"/":                     "no-cache",
		"/index.html":           "no-cache",
		"/theme-init.js":        "no-cache",
		"/fleet/machines/x":     "no-cache", // the app for a client route
		"/assets/index-abc.js":  "public, max-age=31536000, immutable",
		"/assets/style-abc.css": "public, max-age=31536000, immutable",
	} {
		w := get(h, p, nil)
		if got := w.Header().Get("Cache-Control"); got != want || w.Header().Get("ETag") == "" {
			t.Errorf("%s: Cache-Control %q (want %q), ETag %q", p, got, want, w.Header().Get("ETag"))
		}
	}
	// A missing hashed asset is a 404, never index.html, and is not cached as immutable.
	w := get(h, "/assets/index-old.js", nil)
	if w.Code != 404 || strings.Contains(w.Body.String(), "app") || strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("missing asset: %d %q %q", w.Code, w.Header().Get("Cache-Control"), w.Body.String())
	}
}

func TestCaching(t *testing.T) {
	h := testHandler()
	w := get(h, "/", nil)
	etag := w.Header().Get("ETag")
	if etag == "" || w.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("headers: %v", w.Header())
	}
	w = get(h, "/", map[string]string{"If-None-Match": etag})
	if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Fatalf("revalidation: %d", w.Code)
	}
	if other := get(h, "/assets/app.js", nil).Header().Get("ETag"); other == etag {
		t.Fatal("different content shares an ETag")
	}
}

func TestClientRoutesMayContainDots(t *testing.T) {
	h := testHandler()
	for _, p := range []string{"/fleet/machines/build.01", "/fleet/machines/host.example.com"} {
		if w := get(h, p, nil); w.Code != 200 || !strings.Contains(w.Body.String(), "app") {
			t.Errorf("%s: client route with a dotted id was not served the app: %d", p, w.Code)
		}
	}
	// Static-file lookalikes are still 404.
	for _, p := range []string{"/missing.js", "/assets/missing.js", "/assets/deep/missing"} {
		if w := get(h, p, nil); w.Code != 404 {
			t.Errorf("%s: %d, want 404", p, w.Code)
		}
	}
}

func TestChooseServesFallbackUntilUIIsBuilt(t *testing.T) {
	fb := fstest.MapFS{"index.html": {Data: []byte("<h1>This build does not include the web UI</h1>")}}
	unbuilt := fstest.MapFS{".gitkeep": {Data: nil}}
	h := choose(unbuilt, fb)
	if h.Built() {
		t.Fatal("a dist with only a placeholder must not count as built")
	}
	if w := get(h, "/", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "does not include the web UI") {
		t.Fatalf("fallback not served: %d %q", w.Code, w.Body.String())
	}
	if w := get(h, "/.gitkeep", nil); w.Code != 404 {
		t.Fatalf("the placeholder must not be served: %d", w.Code)
	}
	built := fstest.MapFS{".gitkeep": {}, "index.html": {Data: []byte("<div id=root></div>")}}
	if h := choose(built, fb); !h.Built() || strings.Contains(get(h, "/", nil).Body.String(), "does not include") {
		t.Fatal("a dist with index.html must be served instead of the fallback")
	}
}

// TestEmbeddedUI checks whatever this binary actually embeds. Without a UI
// build it must say so honestly; with one it must be a real app page that
// uses no inline script or style (the CSP forbids both). Set
// COCKPIT_REQUIRE_WEB_UI=1 (CI does) to make a missing build a failure.
func TestEmbeddedUI(t *testing.T) {
	h := New()
	w := get(h, "/", nil)
	body := w.Body.String()
	if w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if strings.Contains(body, "style=") || strings.Contains(body, "<style") {
		t.Fatal("page uses inline style, which the CSP forbids")
	}
	if !h.Built() {
		if os.Getenv("COCKPIT_REQUIRE_WEB_UI") == "1" {
			t.Fatal("COCKPIT_REQUIRE_WEB_UI=1 but this binary embeds no web UI; run `make ui` first")
		}
		if !strings.Contains(body, "does not include the web UI") || !strings.Contains(body, "make build") {
			t.Fatalf("unbuilt page is not honest about it: %q", body)
		}
		if strings.Contains(body, "<script") {
			t.Fatal("the fallback page must not load script")
		}
		return
	}
	if !strings.Contains(body, `id="root"`) || !strings.Contains(body, `type="module"`) {
		t.Fatalf("built index.html is not the app shell: %q", body)
	}
	// Every <script> in the page is external and same-origin.
	for _, chunk := range strings.Split(body, "<script")[1:] {
		tag := chunk[:strings.Index(chunk, ">")]
		if !strings.Contains(tag, `src="/`) {
			t.Fatalf("inline or non-same-origin script: <script%s>", tag)
		}
	}
	if w := get(h, "/fleet/machines/build.01", nil); w.Code != 200 || !strings.Contains(w.Body.String(), `id="root"`) {
		t.Fatalf("deep link with a dotted id: %d", w.Code)
	}
	// The service worker and the web app manifest are served at the root, as JavaScript and JSON, and revalidated: a
	// browser registers a worker only from a script type, and picks up a new one at its next check.
	for path, kind := range map[string]string{"/sw.js": "javascript", "/manifest.json": "application/json"} {
		w := get(h, path, nil)
		if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), kind) || w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s: %d, Content-Type %q, Cache-Control %q", path, w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
		}
	}
	if w := get(h, "/.gitkeep", nil); w.Code != 404 {
		t.Fatalf("placeholder served: %d", w.Code)
	}
}

// TestNoGoPackagesUnderWebDir guards web/go.mod: it makes web/ a separate Go
// module so `./...` never builds or runs Go code that an npm package ships in
// web/node_modules (some do), which would bypass `npm ci --ignore-scripts`.
func TestNoGoPackagesUnderWebDir(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go tool on PATH")
	}
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}", "./...")
	cmd.Dir = filepath.Join("..", "..")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list ./...: %v", err)
	}
	for _, p := range strings.Fields(string(out)) {
		if strings.Contains(p, "/web/") {
			t.Errorf("go list ./... reports %s: web/ must be its own module (web/go.mod)", p)
		}
	}
	if _, err := os.Stat(filepath.Join("..", "..", "web", "go.mod")); err != nil {
		t.Errorf("web/go.mod is missing: %v", err)
	}
}
