package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func load(t *testing.T, args []string, env map[string]string) (Config, error) {
	t.Helper()
	base := []string{"--data-dir", t.TempDir()}
	return Load(append(base, args...), envOf(env), io.Discard)
}

func TestDefaults(t *testing.T) {
	c, err := load(t, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != DefaultListen || c.Mode != cockpitapi.MetaModeFleet || c.TLS() || c.BehindTLSProxy {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestPrecedenceFlagOverEnvOverDefault(t *testing.T) {
	env := map[string]string{"OPS_COCKPIT_LISTEN": "127.0.0.2:9000"}
	c, err := load(t, nil, env)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.2:9000" {
		t.Fatalf("env did not override default: %s", c.Listen)
	}
	c, err = load(t, []string{"--listen", "127.0.0.3:9001"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.3:9001" {
		t.Fatalf("flag did not override env: %s", c.Listen)
	}
	// A flag that repeats the default still beats the environment.
	c, err = load(t, []string{"--listen", DefaultListen}, env)
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != DefaultListen {
		t.Fatalf("explicit default flag lost to env: %s", c.Listen)
	}
}

func TestBehindProxyEnvMustBeBoolean(t *testing.T) {
	_, err := load(t, nil, map[string]string{"OPS_COCKPIT_BEHIND_TLS_PROXY": "maybe"})
	if err == nil || !strings.Contains(err.Error(), "not a boolean") {
		t.Fatalf("err = %v", err)
	}
	c, err := load(t, []string{"--listen", "0.0.0.0:8740", "--public-origin", "https://cockpit.example.com"}, map[string]string{"OPS_COCKPIT_BEHIND_TLS_PROXY": "true"})
	if err != nil || !c.BehindTLSProxy {
		t.Fatalf("env true not honoured: %v %+v", err, c)
	}
}

func TestModes(t *testing.T) {
	_, err := load(t, []string{"--mode", "local"}, nil)
	if !errors.Is(err, ErrModeNotImplemented) || !strings.Contains(err.Error(), "not implemented in this version") {
		t.Fatalf("local mode: err = %v", err)
	}
	_, err = load(t, []string{"--mode", "cloud"}, nil)
	if err == nil || errors.Is(err, ErrModeNotImplemented) {
		t.Fatalf("unknown mode: err = %v", err)
	}
}

// TestBindRule is the negative-control table for ADR-0007 Decision 12.
func TestBindRule(t *testing.T) {
	cases := []struct {
		listen      string
		tls, behind bool
		ok          bool
	}{
		{"127.0.0.1:8740", false, false, true},
		{"127.1.2.3:8740", false, false, true},
		{"[::1]:8740", false, false, true},
		{"[::ffff:127.0.0.1]:8740", false, false, true},
		// The name localhost is loopback (IsLoopbackHost); the server then
		// checks that the address it bound is loopback (server.checkBound).
		{"localhost:8740", false, false, true},
		{"LOCALHOST:8740", false, false, true},

		// Non-loopback without TLS or proxy: refused.
		{"0.0.0.0:8740", false, false, false},
		{"[::]:8740", false, false, false},
		{":8740", false, false, false},
		{"192.0.2.10:8740", false, false, false},
		{"[2001:db8::1]:8740", false, false, false},
		{"cockpit.example.com:8740", false, false, false},
		{"localhost.cockpit.example.com:8740", false, false, false},
		{"[::ffff:192.0.2.1]:8740", false, false, false},
		{"[::ffff:0.0.0.0]:8740", false, false, false},
		{"[fe80::1%eth0]:8740", false, false, false},
		{"127.0.0.1.cockpit.example.com:8740", false, false, false},
		{"0x7f.0.0.1:8740", false, false, false},
		{"2130706433:8740", false, false, false},

		// Each of the two options unlocks a non-loopback bind.
		{"0.0.0.0:8740", true, false, true},
		{"0.0.0.0:8740", false, true, true},
		{"[::]:8740", true, false, true},
		{":8740", false, true, true},
		{"cockpit.example.com:8740", true, false, true},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("%s tls=%v proxy=%v", c.listen, c.tls, c.behind), func(t *testing.T) {
			err := checkBind(c.listen, c.tls, c.behind)
			if c.ok && err != nil {
				t.Fatalf("unexpected refusal: %v", err)
			}
			if !c.ok {
				if !errors.Is(err, ErrInsecureBind) {
					t.Fatalf("err = %v, want ErrInsecureBind", err)
				}
				for _, want := range []string{"--tls-cert", "--tls-key", "--behind-tls-proxy"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("refusal does not name %s: %v", want, err)
					}
				}
			}
		})
	}
}

func TestBindRuleThroughLoad(t *testing.T) {
	if _, err := load(t, []string{"--listen", "0.0.0.0:8740"}, nil); !errors.Is(err, ErrInsecureBind) {
		t.Fatalf("Load must enforce the bind rule: %v", err)
	}
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	if _, err := load(t, []string{"--listen", "0.0.0.0:8740", "--tls-cert", cert, "--tls-key", key, "--public-origin", "https://cockpit.example.com"}, nil); err != nil {
		t.Fatalf("TLS should unlock the bind: %v", err)
	}
	// Negative control: the same bind without a public origin is refused.
	if _, err := load(t, []string{"--listen", "0.0.0.0:8740", "--tls-cert", cert, "--tls-key", key}, nil); !errors.Is(err, ErrPublicOriginRequired) {
		t.Fatalf("non-loopback bind without a public origin: %v", err)
	}
}

func TestMalformedListen(t *testing.T) {
	for _, l := range []string{"127.0.0.1", "127.0.0.1:", "nonsense"} {
		if err := checkBind(l, false, false); err == nil {
			t.Errorf("%q accepted", l)
		}
	}
}

func TestTLSNeedsBoth(t *testing.T) {
	_, err := load(t, []string{"--tls-cert", "c.pem"}, nil)
	if err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("err = %v", err)
	}
	_, err = load(t, []string{"--tls-key", "k.pem"}, nil)
	if err == nil || !strings.Contains(err.Error(), "both") {
		t.Fatalf("err = %v", err)
	}
}

func TestTokensFromEnvAndFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "admin")
	value := strings.Repeat("a", 40)
	if err := os.WriteFile(f, []byte(value+"\r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(t, []string{"--admin-token-file", f}, map[string]string{"OPS_COCKPIT_READ_TOKEN": strings.Repeat("r", 40)})
	if err != nil {
		t.Fatal(err)
	}
	if c.AdminToken.Reveal() != value || c.ReadToken.Reveal() != strings.Repeat("r", 40) || c.MachineToken != "" {
		t.Fatalf("tokens not loaded as expected")
	}
}

func TestTokenSourceConflictsAndErrors(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "read")
	if err := os.WriteFile(f, []byte(strings.Repeat("r", 40)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := load(t, []string{"--read-token-file", f}, map[string]string{"OPS_COCKPIT_READ_TOKEN": strings.Repeat("r", 40)})
	if err == nil || !strings.Contains(err.Error(), "use one") {
		t.Fatalf("both sources: err = %v", err)
	}
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(t, []string{"--machine-token-file", empty}, nil); err == nil {
		t.Fatal("empty token file accepted")
	}
	if _, err := load(t, []string{"--machine-token-file", filepath.Join(dir, "missing")}, nil); err == nil {
		t.Fatal("missing token file accepted")
	}
}

func TestNoTokenFlagExists(t *testing.T) {
	// Values must never be passable on argv.
	for _, name := range []string{"--read-token", "--machine-token", "--admin-token"} {
		if _, err := load(t, []string{name, "x"}, nil); err == nil {
			t.Errorf("%s accepted as a flag", name)
		}
	}
}

func TestSecretNeverPrints(t *testing.T) {
	value := strings.Repeat("s", 40)
	c := Config{AdminToken: Secret(value)}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "%v %+v %#v %s", c, c, c, c.AdminToken)
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("cfg", "token", c.AdminToken, "cfg", c)
	j, _ := json.Marshal(c)
	buf.Write(j)
	if strings.Contains(buf.String(), value) {
		t.Fatalf("secret leaked: %s", buf.String())
	}
	if !strings.Contains(buf.String(), redacted) {
		t.Fatalf("expected redaction marker in output")
	}
}

func TestUnexpectedArgs(t *testing.T) {
	if _, err := load(t, []string{"extra"}, nil); err == nil {
		t.Fatal("positional argument accepted")
	}
}

func TestProxyBindWarning(t *testing.T) {
	c, err := load(t, []string{"--listen", "0.0.0.0:8740", "--behind-tls-proxy", "--public-origin", "https://cockpit.example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "plain HTTP is reachable") {
		t.Fatalf("warnings = %q", c.Warnings)
	}
	for _, args := range [][]string{
		{"--listen", "127.0.0.1:8740", "--behind-tls-proxy", "--public-origin", "https://cockpit.example.com"},
		{"--listen", "127.0.0.1:8740"},
	} {
		c, err := load(t, args, nil)
		if err != nil || len(c.Warnings) != 0 {
			t.Fatalf("%v: warnings %q err %v", args, c.Warnings, err)
		}
	}
}

func TestTokenFilePermissionWarning(t *testing.T) {
	dir := t.TempDir()
	value := strings.Repeat("a", 40)
	f := filepath.Join(dir, "admin")
	if err := os.WriteFile(f, []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(t, []string{"--admin-token-file", f}, nil)
	if err != nil || len(c.Warnings) != 0 {
		t.Fatalf("0600 file: warnings %q err %v", c.Warnings, err)
	}
	if runtime.GOOS == "windows" {
		t.Skip("Windows file modes do not express group or other access")
	}
	if err := os.Chmod(f, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err = load(t, []string{"--admin-token-file", f}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "readable by group or others") {
		t.Fatalf("warnings = %q", c.Warnings)
	}
	if strings.Contains(c.Warnings[0], value) {
		t.Fatal("warning contains the token")
	}
}

func TestUnsetTokenEnv(t *testing.T) {
	for _, k := range TokenEnvVars {
		t.Setenv(k, strings.Repeat("v", 40))
	}
	t.Setenv("OPS_COCKPIT_LISTEN", "127.0.0.1:8740")
	if err := UnsetTokenEnv(); err != nil {
		t.Fatal(err)
	}
	for _, k := range TokenEnvVars {
		if _, set := os.LookupEnv(k); set {
			t.Fatalf("%s still set", k)
		}
	}
	if os.Getenv("OPS_COCKPIT_LISTEN") == "" {
		t.Fatal("non-secret variable removed")
	}
}

// TestIsLoopbackHost: the one loopback predicate, shared by the bind rule
// and the HTTP Host check.
func TestIsLoopbackHost(t *testing.T) {
	for host, want := range map[string]bool{
		"127.0.0.1": true, "127.1.2.3": true, "::1": true, "::ffff:127.0.0.1": true,
		"localhost": true, "LocalHost": true,
		"": false, "0.0.0.0": false, "::": false, "192.0.2.1": false, "localhost.": false,
		"localhost.cockpit.example.com": false, "cockpit.example.com": false, "0x7f.0.0.1": false,
	} {
		if got := IsLoopbackHost(host); got != want {
			t.Errorf("IsLoopbackHost(%q) = %v, want %v", host, got, want)
		}
	}
}
