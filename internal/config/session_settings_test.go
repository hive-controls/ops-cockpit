package config

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func secretOf(c byte) string { return strings.Repeat(string(c), MinSecretLength) }

func TestPublicOriginDefaultsOnLoopbackOnly(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, "http://127.0.0.1:8740"},
		{[]string{"--listen", "[::1]:9000"}, "http://[::1]:9000"},
		{[]string{"--listen", "127.0.0.1:443", "--tls-cert", "c", "--tls-key", "k"}, "https://127.0.0.1"},
		{[]string{"--listen", "127.0.0.1:80"}, "http://127.0.0.1"},
	}
	for _, c := range cases {
		cfg, err := load(t, c.args, nil)
		if err != nil || cfg.PublicOrigin != c.want {
			t.Errorf("%v: origin %q err %v, want %q", c.args, cfg.PublicOrigin, err, c.want)
		}
	}
	// Behind a proxy the browser's origin is the proxy's: no default.
	if _, err := load(t, []string{"--behind-tls-proxy"}, nil); !errors.Is(err, ErrPublicOriginRequired) {
		t.Fatalf("loopback behind proxy without origin: %v", err)
	}
	cfg, err := load(t, nil, map[string]string{"OPS_COCKPIT_PUBLIC_ORIGIN": "https://cockpit.example.com"})
	if err != nil || cfg.PublicOrigin != "https://cockpit.example.com" {
		t.Fatalf("env origin: %q %v", cfg.PublicOrigin, err)
	}
}

func TestNormalizeOrigin(t *testing.T) {
	ok := map[string]string{
		"https://cockpit.example.com":      "https://cockpit.example.com",
		"HTTPS://Cockpit.Example.COM/":     "https://cockpit.example.com",
		"https://cockpit.example.com:443":  "https://cockpit.example.com",
		"https://cockpit.example.com:8443": "https://cockpit.example.com:8443",
		"http://127.0.0.1:8740":            "http://127.0.0.1:8740",
		"http://[::1]:8740":                "http://[::1]:8740",
		"http://localhost:8740":            "http://localhost:8740",
		"https://[2001:db8::1]":            "https://[2001:db8::1]",
	}
	for in, want := range ok {
		got, err := NormalizeOrigin(in)
		if err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"http://cockpit.example.com", // plain http off loopback
		"http://192.0.2.10:8740",
		"ftp://cockpit.example.com",
		"https://cockpit.example.com/app",
		"https://cockpit.example.com?x=1",
		"https://cockpit.example.com#f",
		"https://user@cockpit.example.com",
		"cockpit.example.com",
		"https://",
		"",
	} {
		if got, err := NormalizeOrigin(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
	// A configured origin must already be normalized, so it compares
	// byte-for-byte with the Origin header.
	if _, err := load(t, []string{"--public-origin", "https://Cockpit.example.com/"}, nil); err == nil || !strings.Contains(err.Error(), "not normalized") {
		t.Fatalf("unnormalized origin: %v", err)
	}
}

func TestServerSecretsFromEnvAndFile(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "login")
	if err := os.WriteFile(f, []byte(secretOf('l')+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(t, []string{"--login-secret-file", f}, map[string]string{
		"OPS_COCKPIT_SESSION_KEY": secretOf('s'), "OPS_COCKPIT_TOKEN_PEPPER_FILE": "",
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.LoginSecret.Reveal() != secretOf('l') || c.SessionKey.Reveal() != secretOf('s') || c.TokenPepper != "" {
		t.Fatal("secrets not loaded as expected")
	}
	if _, err := load(t, []string{"--login-secret-file", f}, map[string]string{"OPS_COCKPIT_LOGIN_SECRET": secretOf('l')}); err == nil || !strings.Contains(err.Error(), "use one") {
		t.Fatalf("both sources: %v", err)
	}
	// Absent login secret: the server still loads (sign-in is simply off).
	if c, err := load(t, nil, nil); err != nil || c.LoginSecret != "" {
		t.Fatalf("no login secret: %v", err)
	}
}

func TestServerSecretRefusalsNeverEchoValues(t *testing.T) {
	short := "short-secret-value"
	cases := map[string]map[string]string{
		"short login":  {"OPS_COCKPIT_LOGIN_SECRET": short},
		"short key":    {"OPS_COCKPIT_SESSION_KEY": short},
		"short pepper": {"OPS_COCKPIT_TOKEN_PEPPER": short},
		"whitespace":   {"OPS_COCKPIT_LOGIN_SECRET": secretOf('l') + " x"},
		// The login secret is never a bearer token: holding the admin
		// bearer must not yield a human session.
		"login equals admin":   {"OPS_COCKPIT_LOGIN_SECRET": secretOf('a'), "OPS_COCKPIT_ADMIN_TOKEN": secretOf('a')},
		"login equals machine": {"OPS_COCKPIT_LOGIN_SECRET": secretOf('m'), "OPS_COCKPIT_MACHINE_TOKEN": secretOf('m')},
		"login equals read":    {"OPS_COCKPIT_LOGIN_SECRET": secretOf('r'), "OPS_COCKPIT_READ_TOKEN": secretOf('r')},
		"key equals pepper":    {"OPS_COCKPIT_SESSION_KEY": secretOf('k'), "OPS_COCKPIT_TOKEN_PEPPER": secretOf('k')},
	}
	for name, env := range cases {
		_, err := load(t, nil, env)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		for _, v := range env {
			if strings.Contains(err.Error(), v) {
				t.Errorf("%s: error echoes the value: %v", name, err)
			}
		}
	}
}

func TestNoServerSecretFlagExists(t *testing.T) {
	for _, name := range []string{"--login-secret", "--session-key", "--token-pepper"} {
		if _, err := load(t, []string{name, secretOf('x')}, nil); err == nil {
			t.Errorf("%s accepted as a flag", name)
		}
	}
}

func TestSessionLifetimes(t *testing.T) {
	c, err := load(t, nil, nil)
	if err != nil || c.SessionIdleTimeout != DefaultSessionIdleTimeout || c.SessionMaxLifetime != DefaultSessionMaxLifetime {
		t.Fatalf("defaults: %v %v %v", c.SessionIdleTimeout, c.SessionMaxLifetime, err)
	}
	c, err = load(t, []string{"--session-idle-timeout", "5m"}, map[string]string{"OPS_COCKPIT_SESSION_MAX_LIFETIME": "1h"})
	if err != nil || c.SessionIdleTimeout != 5*time.Minute || c.SessionMaxLifetime != time.Hour {
		t.Fatalf("set: %v %v %v", c.SessionIdleTimeout, c.SessionMaxLifetime, err)
	}
	for _, args := range [][]string{
		{"--session-idle-timeout", "30s"},
		{"--session-idle-timeout", "2h", "--session-max-lifetime", "1h"},
		{"--session-max-lifetime", "800h"},
	} {
		if _, err := load(t, args, nil); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
	if _, err := load(t, nil, map[string]string{"OPS_COCKPIT_SESSION_IDLE_TIMEOUT": "soon"}); err == nil {
		t.Error("non-duration env accepted")
	}
}

func TestBindStoreFlags(t *testing.T) {
	dir := t.TempDir()
	env := envOf(map[string]string{"OPS_COCKPIT_DATA_DIR": dir, "OPS_COCKPIT_TOKEN_PEPPER": secretOf('p')})
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	loadStore := BindStoreFlags(fs, env)
	if err := fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	s, err := loadStore()
	if err != nil || s.DataDir != dir || s.TokenPepper.Reveal() != secretOf('p') {
		t.Fatalf("store settings: %+v %v", s, err)
	}
	fs = flag.NewFlagSet("t", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	loadStore = BindStoreFlags(fs, envOf(map[string]string{"OPS_COCKPIT_TOKEN_PEPPER": "short"}))
	_ = fs.Parse([]string{"--data-dir", dir})
	if _, err := loadStore(); err == nil || strings.Contains(err.Error(), "short") {
		t.Fatalf("short pepper: %v", err)
	}
	if err := fs.Parse([]string{"--token-pepper", "x"}); err == nil {
		t.Fatal("pepper value accepted as a flag")
	}
}

func TestNewSecretsNeverPrint(t *testing.T) {
	c := Config{LoginSecret: Secret(secretOf('l')), SessionKey: Secret(secretOf('s')), TokenPepper: Secret(secretOf('t'))}
	var buf bytes.Buffer
	buf.WriteString(strings.Join([]string{c.LoginSecret.String(), c.SessionKey.GoString(), c.TokenPepper.String()}, " "))
	for _, v := range []string{secretOf('l'), secretOf('s'), secretOf('t')} {
		if strings.Contains(buf.String(), v) {
			t.Fatal("secret printed")
		}
	}
}

// TestServerSecretVariablesAreUnset: every secret variable is in the list
// UnsetTokenEnv removes.
func TestServerSecretVariablesAreUnset(t *testing.T) {
	want := []string{"OPS_COCKPIT_LOGIN_SECRET", "OPS_COCKPIT_SESSION_KEY", "OPS_COCKPIT_TOKEN_PEPPER"}
	for _, k := range want {
		t.Setenv(k, secretOf('z'))
	}
	if err := UnsetTokenEnv(); err != nil {
		t.Fatal(err)
	}
	for _, k := range want {
		if _, set := os.LookupEnv(k); set {
			t.Errorf("%s still set", k)
		}
	}
}

func TestSecretSourcesRecorded(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "key")
	if err := os.WriteFile(f, []byte(secretOf('k')), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := load(t, []string{"--session-key-file", f}, map[string]string{"OPS_COCKPIT_LOGIN_SECRET": secretOf('l')})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"LOGIN_SECRET": SourceEnvironment, "SESSION_KEY": SourceFile}
	if len(c.Sources) != len(want) || c.Sources["LOGIN_SECRET"] != want["LOGIN_SECRET"] || c.Sources["SESSION_KEY"] != want["SESSION_KEY"] {
		t.Fatalf("sources %v", c.Sources)
	}
}
