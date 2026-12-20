package config

import (
	"errors"
	"strings"
	"testing"
)

// TestApprovalsAreOffByDefault: no flag and no variable leaves the approval
// queue off, so an upgrade changes nothing a server offers.
func TestApprovalsAreOffByDefault(t *testing.T) {
	c, err := load(t, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Approvals {
		t.Fatal("approvals are on by default")
	}
}

// TestApprovalsNeedAnExplicitPublicOrigin: with approvals on, a loopback bind
// whose origin would default from --listen is refused with one plain error
// naming the setting; given the origin by flag or by its variable, it starts.
func TestApprovalsNeedAnExplicitPublicOrigin(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		env  map[string]string
	}{
		"flag":     {args: []string{"--approvals"}},
		"variable": {env: map[string]string{"OPS_COCKPIT_APPROVALS": "true"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(t, c.args, c.env)
			if !errors.Is(err, ErrPublicOriginRequired) || !strings.Contains(err.Error(), "--approvals") || !strings.Contains(err.Error(), "--public-origin") {
				t.Fatalf("err = %v, want the public origin required for --approvals", err)
			}
			env := map[string]string{"OPS_COCKPIT_PUBLIC_ORIGIN": "http://127.0.0.1:8740"}
			for k, v := range c.env {
				env[k] = v
			}
			got, err := load(t, c.args, env)
			if err != nil || !got.Approvals || got.PublicOrigin != "http://127.0.0.1:8740" {
				t.Fatalf("with the origin: %v approvals=%v origin=%q", err, got.Approvals, got.PublicOrigin)
			}
		})
	}
}

// TestApprovalsVariableMustBeBoolean, and an explicit flag wins over it.
func TestApprovalsVariableMustBeBoolean(t *testing.T) {
	if _, err := load(t, nil, map[string]string{"OPS_COCKPIT_APPROVALS": "maybe"}); err == nil || !strings.Contains(err.Error(), "not a boolean") {
		t.Fatalf("err = %v", err)
	}
	c, err := load(t, []string{"--approvals=false"}, map[string]string{"OPS_COCKPIT_APPROVALS": "true"})
	if err != nil || c.Approvals {
		t.Fatalf("an explicit --approvals=false lost to the variable: %v %v", err, c.Approvals)
	}
}

// TestApprovalsWithoutALoginSecretWarn: the server starts, and says once that
// no person can decide.
func TestApprovalsWithoutALoginSecretWarn(t *testing.T) {
	c, err := load(t, []string{"--approvals", "--public-origin", "http://127.0.0.1:8740"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(c.Warnings, "\n"), "no login secret") {
		t.Fatalf("warnings %q, want one about the missing login secret", c.Warnings)
	}
	c, err = load(t, []string{"--approvals", "--public-origin", "http://127.0.0.1:8740"},
		map[string]string{"OPS_COCKPIT_LOGIN_SECRET": strings.Repeat("l", MinSecretLength)})
	if err != nil || strings.Contains(strings.Join(c.Warnings, "\n"), "no login secret") {
		t.Fatalf("with a login secret: %v %q", err, c.Warnings)
	}
}
