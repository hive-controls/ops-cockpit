package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/config"
)

func noenv(string) string { return "" }

// refusalDeadline bounds every test that expects serve to refuse. If the
// guard under test is broken, serve starts on an ephemeral loopback port and
// stops at this deadline with exit 0, so the test fails in seconds.
const refusalDeadline = 3 * time.Second

func refusalCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), refusalDeadline)
	t.Cleanup(cancel)
	return ctx
}

// serveArgs always listens on an ephemeral loopback port.
func serveArgs(dataDir string, extra ...string) []string {
	return append([]string{"serve", "--data-dir", dataDir, "--listen", "127.0.0.1:0"}, extra...)
}

func TestVersion(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"version"}, noenv, &out, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(out.String(), "ops-cockpit ") || !strings.Contains(out.String(), "contract 1.10") {
		t.Fatalf("output %q", out.String())
	}
}

func TestUnknownCommandAndNoArgs(t *testing.T) {
	var out bytes.Buffer
	if code := run(context.Background(), []string{"bogus"}, noenv, &out, &out); code != 2 {
		t.Fatalf("unknown command exit %d", code)
	}
	if code := run(context.Background(), nil, noenv, &out, &out); code != 2 {
		t.Fatalf("no args exit %d", code)
	}
}

func TestServeRefusesBeforeTouchingDisk(t *testing.T) {
	cases := map[string][]string{
		"insecure bind": {"--listen", "0.0.0.0:0"}, // the later --listen wins
		"local mode":    {"--mode", "local"},
	}
	for name, extra := range cases {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			dir := filepath.Join(t.TempDir(), "data")
			start := time.Now()
			if code := run(refusalCtx(t), serveArgs(dir, extra...), noenv, &out, &out); code != 2 {
				t.Fatalf("exit %d after %v, output %q", code, time.Since(start), out.String())
			}
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatal("data directory created before refusal")
			}
		})
	}
}

func TestServeRefusesWeakToken(t *testing.T) {
	var out bytes.Buffer
	env := func(k string) string {
		if k == "OPS_COCKPIT_READ_TOKEN" {
			return "short"
		}
		return ""
	}
	if code := run(refusalCtx(t), serveArgs(t.TempDir()), env, &out, &out); code != 2 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if strings.Contains(out.String(), "short\"") {
		t.Fatalf("token echoed: %q", out.String())
	}
}

func TestServeUnsetsTokenEnvironment(t *testing.T) {
	for _, k := range config.TokenEnvVars {
		t.Setenv(k, strings.Repeat(strings.ToLower(k[12:13]), 40))
	}
	var out bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // stop as soon as it would serve
	run(ctx, serveArgs(t.TempDir()), os.Getenv, &out, &out)
	for _, k := range config.TokenEnvVars {
		if _, set := os.LookupEnv(k); set {
			t.Errorf("%s still in the environment after serve", k)
		}
	}
}

// cancelOnServing cancels the context once the server logs that it serves,
// standing in for a SIGINT or SIGTERM delivered to a running server.
type cancelOnServing struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	cancel context.CancelFunc
}

func (c *cancelOnServing) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if bytes.Contains(p, []byte(`"msg":"serving"`)) {
		c.cancel()
	}
	return c.buf.Write(p)
}

func TestServeStopsCleanlyOnSignalContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out := &cancelOnServing{cancel: cancel}
	code := run(ctx, serveArgs(t.TempDir()), noenv, out, out)
	out.mu.Lock()
	defer out.mu.Unlock()
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out.buf.String())
	}
	if !strings.Contains(out.buf.String(), `"msg":"stopped"`) {
		t.Fatalf("no clean stop logged: %s", out.buf.String())
	}
}
