// Package config is the one typed configuration of the server and the one
// place its sources are documented.
//
// # Precedence
//
// Each setting is taken from, in order: its command-line flag, then its
// environment variable, then the built-in default. A flag given on the
// command line always wins, even when it repeats the default.
//
// # Secret values
//
// Secret values are never accepted as flags, because argv is visible to other
// processes. Each secret comes from exactly one of:
//
//   - the environment variable OPS_COCKPIT_<NAME> holding the value, or
//   - a file whose path is given by --<name>-file or OPS_COCKPIT_<NAME>_FILE;
//     one trailing line ending is removed.
//
// Setting both for one secret is an error. A secret with neither is absent.
// The secrets, by <NAME>:
//
//   - READ_TOKEN, MACHINE_TOKEN, ADMIN_TOKEN: the static tier tokens
//     (bearer). A tier with no token is absent: nothing can use it.
//   - LOGIN_SECRET: the human sign-in secret, exchanged at POST /v1/session
//     for a session cookie (ADR-0007 Decision 7.3). Absent: the server does
//     not offer sign-in, and POST /v1/session says so.
//   - SESSION_KEY: the HMAC key that signs session cookies. Absent: the
//     sessions lane generates one in the data directory on first start.
//   - TOKEN_PEPPER: the HMAC key under which per-machine tokens are hashed.
//     Absent: the sessions lane generates one in the data directory on first
//     start. A database refuses a pepper other than the one its active
//     machine tokens were issued under.
//
// Every secret that is set must be at least MinSecretLength bytes without
// whitespace (tier tokens are checked by package auth with the same limit),
// and no two secrets may be equal: in particular the login secret is never a
// bearer token, so holding a bearer cannot yield a human session.
//
// # Settings
//
//	flag                  environment variable                 default
//	--listen              OPS_COCKPIT_LISTEN                   127.0.0.1:8740
//	--data-dir            OPS_COCKPIT_DATA_DIR                 <user config dir>/ops-cockpit
//	--mode                OPS_COCKPIT_MODE                     fleet
//	--tls-cert            OPS_COCKPIT_TLS_CERT                 (none)
//	--tls-key             OPS_COCKPIT_TLS_KEY                  (none)
//	--behind-tls-proxy    OPS_COCKPIT_BEHIND_TLS_PROXY         false
//	--read-token-file     OPS_COCKPIT_READ_TOKEN_FILE          (none)  or OPS_COCKPIT_READ_TOKEN
//	--machine-token-file  OPS_COCKPIT_MACHINE_TOKEN_FILE       (none)  or OPS_COCKPIT_MACHINE_TOKEN
//	--admin-token-file    OPS_COCKPIT_ADMIN_TOKEN_FILE         (none)  or OPS_COCKPIT_ADMIN_TOKEN
//	--login-secret-file   OPS_COCKPIT_LOGIN_SECRET_FILE        (none)  or OPS_COCKPIT_LOGIN_SECRET
//	--session-key-file    OPS_COCKPIT_SESSION_KEY_FILE         (none)  or OPS_COCKPIT_SESSION_KEY
//	--token-pepper-file   OPS_COCKPIT_TOKEN_PEPPER_FILE        (none)  or OPS_COCKPIT_TOKEN_PEPPER
//	--public-origin       OPS_COCKPIT_PUBLIC_ORIGIN            see Public origin
//	--session-idle-timeout OPS_COCKPIT_SESSION_IDLE_TIMEOUT    30m
//	--session-max-lifetime OPS_COCKPIT_SESSION_MAX_LIFETIME    12h
//	--retain-bus-days     OPS_COCKPIT_RETAIN_BUS_DAYS          0 (off)
//	--retain-memory-days  OPS_COCKPIT_RETAIN_MEMORY_DAYS       0 (off)
//	--retain-rooms-days   OPS_COCKPIT_RETAIN_ROOMS_DAYS        0 (off)
//	--approvals           OPS_COCKPIT_APPROVALS                false
//	--web-push            OPS_COCKPIT_WEB_PUSH                 false
//	--web-push-contact    OPS_COCKPIT_WEB_PUSH_CONTACT         the public origin
//
// The admin subcommands (ops-cockpit token ...) take only --data-dir and
// --token-pepper-file with the same variables; see BindStoreFlags.
//
// # Retention
//
// Each --retain-<kind>-days is a whole number of days. 0, the default, is off:
// that kind is kept for ever, and an upgrade never deletes anything. Any other
// value is at least MinRetentionDays and at most MaxRetentionDays; see
// internal/retention for what each kind removes and why the minimum is what it
// is. ops-cockpit prune takes the same three settings with the same variables
// (BindRetentionFlags), so a hand pass uses the server's ages.
//
// # Public origin
//
// The public origin is the scheme://host[:port] browsers use to reach the
// server. A cookie-authenticated state-changing request must carry an Origin
// header equal to it (CSRF defence, ADR-0007 Decision 7.3). It is required
// for a non-loopback bind and with --behind-tls-proxy (the browser's origin
// is then the proxy's, which the server cannot know). On a loopback bind
// without a proxy it defaults to the listen address's own origin
// (http://127.0.0.1:8740, or https:// with built-in TLS). It must be https,
// except for a loopback IP literal or "localhost". It is normalized: scheme
// and host lower-cased, a default port removed, no path, query or fragment.
//
// # Phone approval (--approvals)
//
// --approvals turns on the approval queue of contract 1.9 (internal/approvals:
// the routes /v1/approvals and /v1/approval-enrolments, the capability
// "approvals" and its wake event). It is off by default: nothing uses it yet,
// an upgrade must not change what a server offers, and an operator may not
// want an approval queue at all. Off, the routes answer 404 as an unknown
// route does and /v1/meta does not list the capability. On, the public origin
// must be given with --public-origin or OPS_COCKPIT_PUBLIC_ORIGIN, even on a
// loopback bind: a person's approve and deny are checked against that exact
// origin, so it is never derived from --listen, and Load refuses to start
// without it. The server does not demand https here (a test on loopback uses
// http), but a browser offers passkeys only on https or on localhost. Without
// a login secret no person can sign in, so nothing can be approved or denied;
// Load then adds a warning.
//
// # Web push (--web-push)
//
// --web-push turns on the web push lane (internal/webpush): the server tells
// the owner's subscribed browsers that a request a machine uploaded is waiting.
// It is off by default because the server then makes outbound connections to
// the browsers' push services, which it never does otherwise, and an upgrade
// must not change that. Off, its routes answer 404 as an unknown route does,
// no key is derived and nothing is sent. On, it needs --approvals (and so the
// explicit public origin): a push is sent only for an approval request, so
// without the queue there is nothing to send, and Load refuses to start.
// --web-push-contact is the contact every push names to the push service (the
// "sub" of RFC 8292): an "https:" URL with a host, or a "mailto:" address with
// an "@" (CheckWebPushContact). Its default is the public origin, so a public
// origin that is plain http (loopback) needs the contact given; Load refuses
// any other value. A contact given while --web-push is off is ignored, with a
// warning.
//
// # Client addresses, proxies and tunnels
//
// The sign-in rate limit is kept per client address, with no budget shared
// across addresses (so many addresses cannot keep the operator out). Without
// --behind-tls-proxy that address is the TCP peer, and forwarding headers
// are ignored. Two facts follow for deployers:
//
//   - A loopback bind reached through any local tunnel or reverse proxy
//     needs --behind-tls-proxy (and --public-origin): otherwise every client
//     arrives from 127.0.0.1 and all of them share one rate-limit bucket.
//   - With --behind-tls-proxy exactly one trusted proxy hop is assumed: the
//     client address is the right-most X-Forwarded-For entry, the one that
//     proxy appended. Behind several hops it is the nearest proxy's peer.
//
// # Session lifetimes
//
// A session ends after --session-idle-timeout with no request and no open
// event stream, and in any case --session-max-lifetime after sign-in. An open
// stream counts as use because its handler re-verifies the session cookie on
// every ping (internal/stream, "Credential lifetime"), and a verified session
// request records the session's last-seen time; so the rule does not depend on
// how much the fleet happens to send. The idle timeout is at least one minute,
// the lifetime at least the idle timeout and at most 30 days. Every session
// also ends when the server starts with a login secret other than the one it
// was made under (or with none), and when the session key changes. This is
// the one statement of the rule; other comments and the README point here.
//
// # Bind rule (fail closed)
//
// A loopback listen address (an IPv4 127.0.0.0/8 or IPv6 ::1 literal, or the
// name "localhost") needs nothing more. Any other address, including an
// unspecified one (0.0.0.0, :: or an empty host) and any other hostname,
// requires either built-in TLS (--tls-cert and --tls-key) or
// --behind-tls-proxy; otherwise Load refuses. Hostnames are not resolved
// here; for "localhost" the server checks at start-up that the address it
// actually bound is loopback, and refuses to serve otherwise.
// IsLoopbackHost is the one loopback predicate: the bind rule, the default
// origin and the HTTP layer's Host check all use it.
//
// # Warnings
//
// Load returns, in Config.Warnings, one line per condition the server should
// log once at start-up: a token file readable by group or others (Unix only;
// Windows file modes do not express this), and --behind-tls-proxy on a
// non-loopback address, where plain HTTP is reachable and must be restricted
// to the proxy.
//
// # Environment hygiene
//
// After Load (or a BindStoreFlags loader), call UnsetTokenEnv so processes
// the server starts later never inherit secret values.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// DefaultListen is the default listen address: loopback only.
const DefaultListen = "127.0.0.1:8740"

const envPrefix = "OPS_COCKPIT_"

// Secret sources recorded in Config.Sources and StoreSettings.
const (
	SourceEnvironment = "environment"
	SourceFile        = "file"
)

// MinSecretLength is the shortest secret value accepted, in bytes; the same
// limit package auth applies to tier tokens.
const MinSecretLength = auth.MinTokenLength

// Session lifetime defaults and limits; see Session lifetimes.
const (
	DefaultSessionIdleTimeout = 30 * time.Minute
	DefaultSessionMaxLifetime = 12 * time.Hour
	MinSessionIdleTimeout     = time.Minute
	MaxSessionMaxLifetime     = 30 * 24 * time.Hour
)

// Retention limits; see Retention. The minimum is seven times the longest
// window the wire contract names (24 hours: a bus lease, an invite, a
// request, a silent seat), so a machine that is away for a week loses nothing
// it has not seen.
const (
	MinRetentionDays = 7
	MaxRetentionDays = 3650
)

// The kinds of data that age out, by the name of their setting. Each is the
// Kind of one lane's feature.Retention.
const (
	RetainBus    = "bus"
	RetainMemory = "memory"
	RetainRooms  = "rooms"
)

// RetentionKinds are the kinds, in the order they are reported.
var RetentionKinds = []string{RetainBus, RetainMemory, RetainRooms}

// Retention is the age, in days, after which each kind is removed; a kind
// that is absent or 0 is kept for ever.
type Retention map[string]int

// On reports whether any kind has an age.
func (r Retention) On() bool {
	for _, d := range r {
		if d > 0 {
			return true
		}
	}
	return false
}

// Config is the server configuration.
type Config struct {
	Listen         string
	DataDir        string
	Mode           string
	TLSCertFile    string
	TLSKeyFile     string
	BehindTLSProxy bool

	ReadToken    Secret
	MachineToken Secret
	AdminToken   Secret

	// LoginSecret is the human sign-in secret; empty means sign-in is not
	// offered. SessionKey and TokenPepper are empty when not supplied (the
	// sessions lane then uses its generated ones).
	LoginSecret Secret
	SessionKey  Secret
	TokenPepper Secret

	// PublicOrigin is the normalized origin browsers use; see Public origin.
	PublicOrigin string
	// Approvals turns on the approval queue; see Phone approval.
	Approvals bool
	// WebPush turns on the web push lane and WebPushContact is the contact
	// its pushes name; see Web push. Load sets the contact's default.
	WebPush            bool
	WebPushContact     string
	SessionIdleTimeout time.Duration
	SessionMaxLifetime time.Duration

	// Retention is the age per kind; see Retention.
	Retention Retention

	// Sources says where each secret came from, by its name (READ_TOKEN,
	// LOGIN_SECRET, ...): SourceEnvironment or SourceFile; a secret that is
	// not set has no entry. It never holds a value.
	Sources map[string]string

	// Warnings are start-up notices to log once; see the package comment.
	Warnings []string
}

// TLS reports whether the server terminates TLS itself.
func (c Config) TLS() bool { return c.TLSCertFile != "" }

// Secret is a credential value. It never prints, logs or marshals its value.
type Secret string

const redacted = "[redacted]"

func (s Secret) String() string               { return s.mask() }
func (s Secret) GoString() string             { return s.mask() }
func (s Secret) LogValue() slog.Value         { return slog.StringValue(s.mask()) }
func (s Secret) MarshalText() ([]byte, error) { return []byte(s.mask()), nil }

// Reveal returns the value. Call it only where the value is consumed.
func (s Secret) Reveal() string { return string(s) }

func (s Secret) mask() string {
	if s == "" {
		return ""
	}
	return redacted
}

// Load parses serve's arguments and environment into a validated Config.
// getenv is os.Getenv in production. Errors from flag parsing, including -h,
// are returned as-is (flag.ErrHelp for -h); usage is written to output.
func Load(args []string, getenv func(string) string, output io.Writer) (Config, error) {
	env := func(name string) string { return getenv(envPrefix + name) }
	or := func(name, def string) string {
		if v := env(name); v != "" {
			return v
		}
		return def
	}

	defDataDir := ""
	if dir, err := os.UserConfigDir(); err == nil {
		defDataDir = filepath.Join(dir, "ops-cockpit")
	}
	behind, err := envBool(env, "BEHIND_TLS_PROXY")
	if err != nil {
		return Config{}, err
	}
	approvals, err := envBool(env, "APPROVALS")
	if err != nil {
		return Config{}, err
	}
	webPush, err := envBool(env, "WEB_PUSH")
	if err != nil {
		return Config{}, err
	}

	idle, err := envDuration(env, "SESSION_IDLE_TIMEOUT", DefaultSessionIdleTimeout)
	if err != nil {
		return Config{}, err
	}
	lifetime, err := envDuration(env, "SESSION_MAX_LIFETIME", DefaultSessionMaxLifetime)
	if err != nil {
		return Config{}, err
	}

	var c Config
	var readFile, machineFile, adminFile, loginFile, keyFile, pepperFile string
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(output)
	fs.StringVar(&c.Listen, "listen", or("LISTEN", DefaultListen), "listen address host:port")
	fs.StringVar(&c.DataDir, "data-dir", or("DATA_DIR", defDataDir), "data directory (database lives here)")
	fs.StringVar(&c.Mode, "mode", or("MODE", cockpitapi.MetaModeFleet), "server mode: fleet (local is not implemented in this version)")
	fs.StringVar(&c.TLSCertFile, "tls-cert", or("TLS_CERT", ""), "PEM certificate file; enables built-in TLS together with --tls-key")
	fs.StringVar(&c.TLSKeyFile, "tls-key", or("TLS_KEY", ""), "PEM private key file for --tls-cert")
	fs.BoolVar(&c.BehindTLSProxy, "behind-tls-proxy", behind, "serve plain HTTP because a TLS-terminating proxy or tunnel fronts this server")
	fs.StringVar(&readFile, "read-token-file", or("READ_TOKEN_FILE", ""), "file holding the read-tier token")
	fs.StringVar(&machineFile, "machine-token-file", or("MACHINE_TOKEN_FILE", ""), "file holding the machine-tier token")
	fs.StringVar(&adminFile, "admin-token-file", or("ADMIN_TOKEN_FILE", ""), "file holding the admin-tier token")
	fs.StringVar(&loginFile, "login-secret-file", or("LOGIN_SECRET_FILE", ""), "file holding the human sign-in secret (absent: no sign-in)")
	fs.StringVar(&keyFile, "session-key-file", or("SESSION_KEY_FILE", ""), "file holding the session-cookie HMAC key (absent: generated in the data directory)")
	fs.StringVar(&pepperFile, "token-pepper-file", or("TOKEN_PEPPER_FILE", ""), "file holding the machine-token hash pepper (absent: generated in the data directory)")
	fs.StringVar(&c.PublicOrigin, "public-origin", or("PUBLIC_ORIGIN", ""), "origin browsers use, scheme://host[:port]; required off loopback or behind a proxy")
	fs.DurationVar(&c.SessionIdleTimeout, "session-idle-timeout", idle, "a session ends after this long with no request and no open event stream")
	fs.DurationVar(&c.SessionMaxLifetime, "session-max-lifetime", lifetime, "a session ends this long after sign-in")
	loadRetention := BindRetentionFlags(fs, getenv)
	fs.BoolVar(&c.Approvals, "approvals", approvals, "serve the phone approval queue (contract 1.9); needs --public-origin")
	fs.BoolVar(&c.WebPush, "web-push", webPush, "tell subscribed browsers when a machine's approval request waits; needs --approvals")
	fs.StringVar(&c.WebPushContact, "web-push-contact", or("WEB_PUSH_CONTACT", ""), "the https: URL or mailto: address each push names to the push service (default: the public origin)")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if c.Retention, err = loadRetention(); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}

	for _, s := range []struct {
		dst  *Secret
		name string
		file string
	}{
		{&c.ReadToken, "READ_TOKEN", readFile},
		{&c.MachineToken, "MACHINE_TOKEN", machineFile},
		{&c.AdminToken, "ADMIN_TOKEN", adminFile},
		{&c.LoginSecret, "LOGIN_SECRET", loginFile},
		{&c.SessionKey, "SESSION_KEY", keyFile},
		{&c.TokenPepper, "TOKEN_PEPPER", pepperFile},
	} {
		if *s.dst, err = loadSecret(s.name, env(s.name), s.file, &c.Warnings); err != nil {
			return Config{}, err
		}
		if *s.dst != "" {
			if c.Sources == nil {
				c.Sources = map[string]string{}
			}
			c.Sources[s.name] = secretSource(s.file)
		}
	}
	if c.Approvals && c.PublicOrigin == "" {
		return Config{}, fmt.Errorf("%w: --approvals needs the public origin, the exact scheme://host[:port] a browser uses to reach this server (for example https://cockpit.example.com): set --public-origin or %sPUBLIC_ORIGIN; it is not derived from --listen when approvals are on", ErrPublicOriginRequired, envPrefix)
	}
	if c.PublicOrigin == "" {
		c.PublicOrigin = defaultOrigin(c)
	}
	if c.Approvals && c.LoginSecret == "" {
		c.Warnings = append(c.Warnings, "--approvals is on but no login secret is set: no person can sign in, so no request can be approved or denied")
	}
	switch {
	case c.WebPush && c.WebPushContact == "":
		c.WebPushContact = c.PublicOrigin
	case !c.WebPush && c.WebPushContact != "":
		c.Warnings = append(c.Warnings, "--web-push-contact is set but --web-push is off: the contact is not used")
		c.WebPushContact = ""
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	if w := proxyBindWarning(c); w != "" {
		c.Warnings = append(c.Warnings, w)
	}
	return c, nil
}

// secretLabel turns READ_TOKEN into "read token", LOGIN_SECRET into "login
// secret": the name used in messages, never the value.
func secretLabel(name string) string { return strings.ToLower(strings.ReplaceAll(name, "_", " ")) }

// loadSecret takes a secret from its environment value or its file; see
// Secret values.
func loadSecret(name, value, file string, warnings *[]string) (Secret, error) {
	label := secretLabel(name)
	if value != "" && file != "" {
		return "", fmt.Errorf("the %s is set both by %s%s and by a file; use one", label, envPrefix, name)
	}
	if file == "" {
		return Secret(value), nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("read %s file: %w", label, err)
	}
	if w := tokenFileWarning(label, file); w != "" {
		*warnings = append(*warnings, w)
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if s == "" {
		return "", fmt.Errorf("%s file %s is empty", label, file)
	}
	return Secret(s), nil
}

func secretSource(file string) string {
	if file != "" {
		return SourceFile
	}
	return SourceEnvironment
}

func envBool(env func(string) string, name string) (bool, error) {
	v := env(name)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s%s=%q is not a boolean", envPrefix, name, v)
	}
	return b, nil
}

func envDuration(env func(string) string, name string, def time.Duration) (time.Duration, error) {
	v := env(name)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s%s=%q is not a duration (for example 30m or 12h)", envPrefix, name, v)
	}
	return d, nil
}

// ErrModeNotImplemented is returned for a mode this version does not serve.
var ErrModeNotImplemented = errors.New("mode not implemented in this version")

// Validate checks the configuration, including the fail-closed bind rule.
func (c Config) Validate() error {
	switch c.Mode {
	case cockpitapi.MetaModeFleet:
	case cockpitapi.MetaModeLocal:
		return fmt.Errorf("--mode %s: %w; only %q is available", c.Mode, ErrModeNotImplemented, cockpitapi.MetaModeFleet)
	default:
		return fmt.Errorf("--mode %q is not a mode; use %q", c.Mode, cockpitapi.MetaModeFleet)
	}
	if strings.TrimSpace(c.DataDir) == "" {
		return errors.New("no data directory: set --data-dir or OPS_COCKPIT_DATA_DIR")
	}
	if (c.TLSCertFile == "") != (c.TLSKeyFile == "") {
		return errors.New("built-in TLS needs both --tls-cert and --tls-key")
	}
	if err := checkBind(c.Listen, c.TLS(), c.BehindTLSProxy); err != nil {
		return err
	}
	if err := c.checkSecrets(); err != nil {
		return err
	}
	if err := c.checkSessionLifetimes(); err != nil {
		return err
	}
	if err := c.checkPublicOrigin(); err != nil {
		return err
	}
	return c.checkWebPush()
}

// ErrWebPushNeedsApprovals is returned when --web-push is on without
// --approvals.
var ErrWebPushNeedsApprovals = errors.New("--web-push needs --approvals")

// checkWebPush is the rule of Web push.
func (c Config) checkWebPush() error {
	if !c.WebPush {
		return nil
	}
	if !c.Approvals {
		return fmt.Errorf("%w: a push is sent only when a machine's approval request waits, so turn on the approval queue (--approvals or %sAPPROVALS, with --public-origin) or leave web push off", ErrWebPushNeedsApprovals, envPrefix)
	}
	if err := CheckWebPushContact(c.WebPushContact); err != nil {
		return fmt.Errorf("--web-push-contact (default: the public origin): %w; set --web-push-contact or %sWEB_PUSH_CONTACT", err, envPrefix)
	}
	return nil
}

// WebPushContactRule describes CheckWebPushContact for messages.
const WebPushContactRule = `want an "https:" URL with a host and no user info, or a "mailto:" address with an "@"`

// CheckWebPushContact is the one rule of the contact a web push names to the
// push service (RFC 8292 "sub"; a push service may refuse any other form):
// an https URL with a host and no user info, or a mailto: address that
// contains "@". The config applies it at start-up and the sender again when
// it is made. Its error states the rule, never the value.
func CheckWebPushContact(contact string) error {
	u, err := url.Parse(contact)
	if err == nil {
		switch u.Scheme {
		case "https":
			if u.Host != "" && u.User == nil {
				return nil
			}
		case "mailto":
			if strings.Contains(u.Opaque, "@") {
				return nil
			}
		}
	}
	return errors.New(WebPushContactRule)
}

// checkSecrets applies the length, whitespace and distinctness rules to the
// server secrets. Tier tokens get their length check from package auth;
// distinctness covers all six. Messages name settings, never values.
func (c Config) checkSecrets() error {
	all := []struct {
		name  string
		value Secret
		check bool
	}{
		{"READ_TOKEN", c.ReadToken, false}, {"MACHINE_TOKEN", c.MachineToken, false}, {"ADMIN_TOKEN", c.AdminToken, false},
		{"LOGIN_SECRET", c.LoginSecret, true}, {"SESSION_KEY", c.SessionKey, true}, {"TOKEN_PEPPER", c.TokenPepper, true},
	}
	for i, a := range all {
		if a.value == "" {
			continue
		}
		if a.check {
			if err := CheckSecretValue(secretLabel(a.name), a.value); err != nil {
				return err
			}
		}
		for _, b := range all[i+1:] {
			if b.value != "" && a.value == b.value {
				return fmt.Errorf("the %s and the %s are identical; each secret needs its own value", secretLabel(a.name), secretLabel(b.name))
			}
		}
	}
	return nil
}

// CheckSecretValue applies the length and whitespace rule to one secret.
func CheckSecretValue(label string, s Secret) error {
	if len(s) < MinSecretLength {
		return fmt.Errorf("the %s is %d bytes; at least %d are required", label, len(s), MinSecretLength)
	}
	if strings.ContainsAny(string(s), " \t\r\n") {
		return fmt.Errorf("the %s contains whitespace", label)
	}
	return nil
}

func (c Config) checkSessionLifetimes() error {
	switch {
	case c.SessionIdleTimeout < MinSessionIdleTimeout:
		return fmt.Errorf("--session-idle-timeout %v is shorter than %v", c.SessionIdleTimeout, MinSessionIdleTimeout)
	case c.SessionMaxLifetime < c.SessionIdleTimeout:
		return fmt.Errorf("--session-max-lifetime %v is shorter than --session-idle-timeout %v", c.SessionMaxLifetime, c.SessionIdleTimeout)
	case c.SessionMaxLifetime > MaxSessionMaxLifetime:
		return fmt.Errorf("--session-max-lifetime %v is longer than %v", c.SessionMaxLifetime, MaxSessionMaxLifetime)
	}
	return nil
}

// ErrPublicOriginRequired is returned when the public origin cannot default.
var ErrPublicOriginRequired = errors.New("a public origin is required")

func (c Config) checkPublicOrigin() error {
	if c.PublicOrigin == "" {
		return fmt.Errorf("%w for a non-loopback bind or --behind-tls-proxy: set --public-origin or %sPUBLIC_ORIGIN to the origin browsers use, for example https://cockpit.example.com", ErrPublicOriginRequired, envPrefix)
	}
	norm, err := NormalizeOrigin(c.PublicOrigin)
	if err != nil {
		return err
	}
	if norm != c.PublicOrigin {
		return fmt.Errorf("--public-origin %q is not normalized; use %q", c.PublicOrigin, norm)
	}
	return nil
}

// defaultOrigin is the listen address's own origin for a loopback bind
// without a proxy, and empty otherwise (the origin is then required).
func defaultOrigin(c Config) string {
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil || !IsLoopbackHost(host) || c.BehindTLSProxy {
		return ""
	}
	scheme := "http"
	if c.TLS() {
		scheme = "https"
	}
	o, err := NormalizeOrigin(scheme + "://" + net.JoinHostPort(host, port))
	if err != nil {
		return ""
	}
	return o
}

// NormalizeOrigin checks an origin (scheme://host[:port]) and returns it in
// the form browsers send in the Origin header: scheme and host lower-cased,
// the default port removed, no trailing slash. Only https is accepted,
// except http for a loopback IP literal or "localhost".
func NormalizeOrigin(s string) (string, error) {
	bad := func(why string) (string, error) {
		return "", fmt.Errorf("public origin %q: %s; use scheme://host[:port], for example https://cockpit.example.com", s, why)
	}
	u, err := url.Parse(s)
	if err != nil {
		return bad("not a URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return bad("the scheme must be https (or http on loopback)")
	}
	if u.Opaque != "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return bad("an origin has no user, path, query or fragment")
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return bad("no host")
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if scheme == "http" && !IsLoopbackHost(host) {
		return bad("plain http is allowed only for a loopback address; session cookies are Secure")
	}
	hostport := host
	if strings.Contains(host, ":") {
		hostport = "[" + host + "]"
	}
	if port != "" {
		hostport = net.JoinHostPort(host, port)
	}
	return scheme + "://" + hostport, nil
}

// ErrInsecureBind is returned when a non-loopback listen address has neither
// built-in TLS nor the behind-proxy setting.
var ErrInsecureBind = errors.New("refusing to serve plain HTTP on a non-loopback address")

func checkBind(listen string, tls, behindProxy bool) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("--listen %q: %w", listen, err)
	}
	if port == "" {
		return fmt.Errorf("--listen %q: missing port", listen)
	}
	if IsLoopbackHost(host) || tls || behindProxy {
		return nil
	}
	return fmt.Errorf("--listen %q: %w. Choose one: (1) built-in TLS with --tls-cert and --tls-key, "+
		"or (2) --behind-tls-proxy when a TLS-terminating proxy or tunnel fronts this server. "+
		"To serve only this machine, listen on 127.0.0.1 or [::1]", listen, ErrInsecureBind)
}

// IsLoopbackHost reports whether host (no port) is a loopback IP literal or
// the name "localhost" (any case). Other hostnames are never resolved and are
// not loopback. It is the one loopback predicate of the server: the bind rule,
// the default origin, the public-origin check and the HTTP Host check use it.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.Unmap().IsLoopback()
}

// tokenFileWarning warns when a secret file is readable by group or others.
// It never reads or reports the content. Windows file modes do not express
// group or other access, so there it does nothing.
func tokenFileWarning(label, file string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	st, err := os.Stat(file)
	if err != nil || st.Mode().Perm()&0o044 == 0 {
		return ""
	}
	return fmt.Sprintf("%s file %s is readable by group or others (mode %v); restrict it to 0600", label, file, st.Mode().Perm())
}

func proxyBindWarning(c Config) string {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil || !c.BehindTLSProxy || c.TLS() || IsLoopbackHost(host) {
		return ""
	}
	return fmt.Sprintf("--behind-tls-proxy on %s: plain HTTP is reachable on that address; restrict it to the TLS-terminating proxy (firewall or private network)", c.Listen)
}

// TokenEnvVars are the environment variables that carry secret values.
var TokenEnvVars = []string{
	envPrefix + "READ_TOKEN", envPrefix + "MACHINE_TOKEN", envPrefix + "ADMIN_TOKEN",
	envPrefix + "LOGIN_SECRET", envPrefix + "SESSION_KEY", envPrefix + "TOKEN_PEPPER",
}

// StoreSettings are what the admin subcommands need: the data directory and
// the token pepper (empty when not supplied).
type StoreSettings struct {
	DataDir     string
	TokenPepper Secret
	// PepperSource is SourceEnvironment or SourceFile when TokenPepper is set.
	PepperSource string
	Warnings     []string
}

// BindStoreFlags registers --data-dir and --token-pepper-file on fs, with the
// same variables and defaults as serve, and returns the loader to call after
// fs.Parse. Call UnsetTokenEnv after loading.
func BindStoreFlags(fs *flag.FlagSet, getenv func(string) string) func() (StoreSettings, error) {
	env := func(name string) string { return getenv(envPrefix + name) }
	dataDir, pepperFile := new(string), new(string)
	def := env("DATA_DIR")
	if def == "" {
		if dir, err := os.UserConfigDir(); err == nil {
			def = filepath.Join(dir, "ops-cockpit")
		}
	}
	fs.StringVar(dataDir, "data-dir", def, "data directory (database lives here)")
	fs.StringVar(pepperFile, "token-pepper-file", env("TOKEN_PEPPER_FILE"), "file holding the machine-token hash pepper (absent: the one generated in the data directory)")
	return func() (StoreSettings, error) {
		s := StoreSettings{DataDir: *dataDir}
		if strings.TrimSpace(s.DataDir) == "" {
			return StoreSettings{}, errors.New("no data directory: set --data-dir or OPS_COCKPIT_DATA_DIR")
		}
		var err error
		if s.TokenPepper, err = loadSecret("TOKEN_PEPPER", env("TOKEN_PEPPER"), *pepperFile, &s.Warnings); err != nil {
			return StoreSettings{}, err
		}
		if s.TokenPepper != "" {
			if err := CheckSecretValue("token pepper", s.TokenPepper); err != nil {
				return StoreSettings{}, err
			}
			s.PepperSource = secretSource(*pepperFile)
		}
		return s, nil
	}
}

// BindRetentionFlags registers --retain-<kind>-days for every kind on fs, each
// defaulting to its OPS_COCKPIT_RETAIN_<KIND>_DAYS variable and then to 0
// (off), and returns the loader to call after fs.Parse. serve and ops-cockpit
// prune both use it, so both read the same settings.
func BindRetentionFlags(fs *flag.FlagSet, getenv func(string) string) func() (Retention, error) {
	type setting struct {
		kind, env string
		days      *int
		envErr    error
	}
	all := make([]*setting, 0, len(RetentionKinds))
	for _, k := range RetentionKinds {
		s := &setting{kind: k, env: envPrefix + "RETAIN_" + strings.ToUpper(k) + "_DAYS", days: new(int)}
		def := 0
		if v := getenv(s.env); v != "" {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				s.envErr = fmt.Errorf("%s=%q is not a whole number of days", s.env, v)
			}
			def = n
		}
		fs.IntVar(s.days, "retain-"+k+"-days", def, retentionHelp[k]+" (0: keep for ever; else at least "+strconv.Itoa(MinRetentionDays)+")")
		all = append(all, s)
	}
	return func() (Retention, error) {
		r := Retention{}
		for _, s := range all {
			if s.envErr != nil && !flagSet(fs, "retain-"+s.kind+"-days") {
				return nil, s.envErr
			}
			if err := checkRetentionDays(s.kind, *s.days); err != nil {
				return nil, err
			}
			r[s.kind] = *s.days
		}
		return r, nil
	}
}

// retentionHelp says what each kind's setting removes, for its flag's help.
var retentionHelp = map[string]string{
	RetainBus:    "remove a finished (done or failed) bus message this many days after it finished",
	RetainMemory: "remove a memory entry this many days after the server last stored a change to it",
	RetainRooms:  "remove a closed room, with everything in it, this many days after it closed",
}

func checkRetentionDays(kind string, days int) error {
	switch {
	case days == 0:
		return nil
	case days < 0:
		return fmt.Errorf("--retain-%s-days %d is negative; use 0 to keep %s for ever", kind, days, kind)
	case days < MinRetentionDays:
		return fmt.Errorf("--retain-%s-days %d is shorter than the minimum of %d days, which protects a machine that was away for a week; use 0 to keep %s for ever", kind, days, MinRetentionDays, kind)
	case days > MaxRetentionDays:
		return fmt.Errorf("--retain-%s-days %d is longer than %d days; use 0 to keep %s for ever", kind, days, MaxRetentionDays, kind)
	}
	return nil
}

// flagSet reports whether name was given on the command line.
func flagSet(fs *flag.FlagSet, name string) bool {
	found := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			found = true
		}
	})
	return found
}

// UnsetTokenEnv removes the secret-value variables from this process's
// environment, so no process the server starts inherits them.
func UnsetTokenEnv() error {
	for _, k := range TokenEnvVars {
		if err := os.Unsetenv(k); err != nil {
			return fmt.Errorf("unset %s: %w", k, err)
		}
	}
	return nil
}
