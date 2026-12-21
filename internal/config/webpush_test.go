package config

import (
	"errors"
	"strings"
	"testing"
)

// TestWebPushIsOffByDefault: no flag, no variable: off, no contact.
func TestWebPushIsOffByDefault(t *testing.T) {
	c, err := load(t, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.WebPush || c.WebPushContact != "" {
		t.Fatalf("web push %v, contact %q", c.WebPush, c.WebPushContact)
	}
}

// TestWebPushNeedsApprovals: --web-push (or its variable) without
// --approvals refuses to start, naming both settings.
func TestWebPushNeedsApprovals(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"flag":     {[]string{"--web-push", "--public-origin", "https://cockpit.example.com"}, nil},
		"variable": {[]string{"--public-origin", "https://cockpit.example.com"}, map[string]string{"OPS_COCKPIT_WEB_PUSH": "true"}},
	} {
		_, err := load(t, c.args, c.env)
		if !errors.Is(err, ErrWebPushNeedsApprovals) || !strings.Contains(err.Error(), "--approvals") || !strings.Contains(err.Error(), "--web-push") {
			t.Errorf("%s: err = %v, want the rule named", name, err)
		}
	}
	if _, err := load(t, nil, map[string]string{"OPS_COCKPIT_WEB_PUSH": "maybe"}); err == nil || !strings.Contains(err.Error(), "OPS_COCKPIT_WEB_PUSH") {
		t.Errorf("a variable that is not a boolean: %v", err)
	}
}

// TestWebPushNeedsTheExplicitOrigin: through --approvals, the public origin
// must be given.
func TestWebPushNeedsTheExplicitOrigin(t *testing.T) {
	if _, err := load(t, []string{"--web-push", "--approvals"}, nil); !errors.Is(err, ErrPublicOriginRequired) {
		t.Fatalf("err = %v, want the public origin required", err)
	}
}

// TestWebPushContact: the default is the public origin; an https or mailto
// contact is taken; anything else, and an http origin used as the default,
// is refused with the rule named and the value not repeated.
func TestWebPushContact(t *testing.T) {
	on := []string{"--web-push", "--approvals"}
	c, err := load(t, append(on, "--public-origin", "https://cockpit.example.com"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !c.WebPush || c.WebPushContact != "https://cockpit.example.com" {
		t.Fatalf("contact %q, want the public origin", c.WebPushContact)
	}
	for _, ok := range []string{"mailto:ops@example.com", "https://contact.example.com/about"} {
		c, err := load(t, append(on, "--public-origin", "https://cockpit.example.com", "--web-push-contact", ok), nil)
		if err != nil || c.WebPushContact != ok {
			t.Errorf("%q: %v, contact %q", ok, err, c.WebPushContact)
		}
	}
	c, err = load(t, append(on, "--public-origin", "https://cockpit.example.com"), map[string]string{"OPS_COCKPIT_WEB_PUSH_CONTACT": "mailto:ops@example.com"})
	if err != nil || c.WebPushContact != "mailto:ops@example.com" {
		t.Errorf("from the variable: %v, %q", err, c.WebPushContact)
	}
	for _, bad := range []string{"http://contact.example.com", "mailto:nobody", "ops@example.com", "https://", "https://u@contact.example.com", "ftp://contact.example.com", "mailto:"} {
		_, err := load(t, append(on, "--public-origin", "https://cockpit.example.com", "--web-push-contact", bad), nil)
		if err == nil || !strings.Contains(err.Error(), WebPushContactRule) || !strings.Contains(err.Error(), "--web-push-contact") {
			t.Errorf("%q: err = %v, want the rule", bad, err)
			continue
		}
		if !strings.Contains(WebPushContactRule, bad) && strings.Contains(err.Error(), bad) {
			t.Errorf("%q: the message repeats the value: %v", bad, err)
		}
	}
	// A loopback http origin is allowed for --approvals, but it is no contact.
	_, err = load(t, append(on, "--public-origin", "http://127.0.0.1:8740"), nil)
	if err == nil || !strings.Contains(err.Error(), WebPushContactRule) || !strings.Contains(err.Error(), "default: the public origin") {
		t.Fatalf("an http origin as the default contact: %v", err)
	}
	c, err = load(t, append(on, "--public-origin", "http://127.0.0.1:8740", "--web-push-contact", "mailto:ops@example.com"), nil)
	if err != nil || c.WebPushContact != "mailto:ops@example.com" {
		t.Fatalf("an http loopback origin with a contact: %v", err)
	}
	// The origin rule still holds: https, or http on loopback only.
	if _, err := load(t, append(on, "--public-origin", "http://cockpit.example.com", "--web-push-contact", "mailto:ops@example.com"), nil); err == nil {
		t.Fatal("an http origin off loopback was taken")
	}
}

// TestWebPushContactWithoutWebPushIsIgnored: a contact with web push off is
// not used, and a warning says so.
func TestWebPushContactWithoutWebPushIsIgnored(t *testing.T) {
	c, err := load(t, []string{"--web-push-contact", "mailto:ops@example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.WebPushContact != "" || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "--web-push is off") {
		t.Fatalf("contact %q, warnings %q", c.WebPushContact, c.Warnings)
	}
}

// TestCheckWebPushContact is the rule itself.
func TestCheckWebPushContact(t *testing.T) {
	for _, ok := range []string{"https://cockpit.example.com", "https://cockpit.example.com:8443/x", "mailto:a@b"} {
		if err := CheckWebPushContact(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", " ", "https:", "https:///x", "http://cockpit.example.com", "mailto:a", "MAILTO:", "javascript:a@b", "%zz"} {
		if err := CheckWebPushContact(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
