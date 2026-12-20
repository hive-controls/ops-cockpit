package auth

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

// Test tokens are built at run time from a repeated letter so that nothing in
// the repository resembles a real credential.
var (
	readTok    = strings.Repeat("r", MinTokenLength)
	machineTok = strings.Repeat("m", MinTokenLength)
	adminTok   = strings.Repeat("a", MinTokenLength)
)

func TestSatisfiesOrdering(t *testing.T) {
	cases := []struct {
		kind Kind
		want map[Tier]bool
	}{
		{"", map[Tier]bool{Unauthenticated: true, Optional: true, RequireRead: false, RequireMachine: false, RequireAdmin: false, RequireOwner: false, RequirePerson: false}},
		{KindRead, map[Tier]bool{Unauthenticated: true, Optional: true, RequireRead: true, RequireMachine: false, RequireAdmin: false, RequireOwner: false, RequirePerson: false}},
		{KindMachine, map[Tier]bool{Unauthenticated: true, RequireRead: true, RequireMachine: true, RequireAdmin: false, RequireOwner: false, RequirePerson: false}},
		{KindAdmin, map[Tier]bool{Unauthenticated: true, RequireRead: true, RequireMachine: true, RequireAdmin: true, RequireOwner: true, RequirePerson: false}},
		{KindHuman, map[Tier]bool{Unauthenticated: true, RequireRead: true, RequireMachine: false, RequireAdmin: false, RequireOwner: true, RequirePerson: true}},
		{Kind("bogus"), map[Tier]bool{Unauthenticated: true, RequireRead: false, RequireMachine: false, RequireAdmin: false, RequireOwner: false, RequirePerson: false}},
	}
	for _, c := range cases {
		for tier, want := range c.want {
			if got := (Principal{Kind: c.kind}).Satisfies(tier); got != want {
				t.Errorf("%q satisfies %s = %v, want %v", c.kind, tier, got, want)
			}
		}
	}
}

func TestZeroTierSatisfiesNothing(t *testing.T) {
	var zero Tier
	if zero.Valid() {
		t.Fatal("zero Tier must be invalid")
	}
	if (Principal{Kind: KindAdmin}).Satisfies(zero) {
		t.Fatal("admin must not satisfy an unset tier")
	}
}

func TestStaticTokensVerify(t *testing.T) {
	v, err := NewStaticTokens(readTok, machineTok, adminTok)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		headers []string
		want    Kind
		wantErr error
	}{
		{"read", []string{"Bearer " + readTok}, KindRead, nil},
		{"machine", []string{"Bearer " + machineTok}, KindMachine, nil},
		{"admin", []string{"Bearer " + adminTok}, KindAdmin, nil},
		{"lowercase scheme", []string{"bearer " + readTok}, KindRead, nil},
		{"anonymous", nil, "", ErrNoCredential},
		{"wrong token", []string{"Bearer " + strings.Repeat("x", MinTokenLength)}, "", ErrUnrecognizedCredential},
		{"prefix of token", []string{"Bearer " + readTok[:MinTokenLength-1]}, "", ErrUnrecognizedCredential},
		{"basic scheme", []string{"Basic " + readTok}, "", ErrInvalidCredential},
		{"empty bearer", []string{"Bearer "}, "", ErrInvalidCredential},
		{"no scheme", []string{readTok}, "", ErrInvalidCredential},
		{"two headers", []string{"Bearer " + readTok, "Bearer " + adminTok}, "", ErrInvalidCredential},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			for _, h := range c.headers {
				r.Header.Add("Authorization", h)
			}
			p, err := v.Verify(r)
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if p.Kind != c.want {
				t.Fatalf("kind = %q, want %q", p.Kind, c.want)
			}
		})
	}
}

func TestStaticTokensAbsentTierMatchesNothing(t *testing.T) {
	v, err := NewStaticTokens(readTok, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if v.Configured(KindAdmin) || !v.Configured(KindRead) {
		t.Fatal("Configured reports the wrong tiers")
	}
	// An empty bearer can never match an absent tier.
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+adminTok)
	if _, err := v.Verify(r); !errors.Is(err, ErrUnrecognizedCredential) {
		t.Fatalf("admin token with admin tier absent: err = %v", err)
	}
}

func TestNewStaticTokensRefusals(t *testing.T) {
	cases := []struct {
		name                 string
		read, machine, admin string
		wantSub              string
	}{
		{name: "short", read: "short", wantSub: "at least"},
		{name: "shared token", read: readTok, admin: readTok, wantSub: "identical"},
		{name: "whitespace", machine: machineTok + " x", wantSub: "whitespace"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := NewStaticTokens(c.read, c.machine, c.admin)
			if err == nil || !strings.Contains(err.Error(), c.wantSub) {
				t.Fatalf("err = %v, want containing %q", err, c.wantSub)
			}
		})
	}
}

// TestOwnerTierAdmitsAdminAndHumanOnEveryMethod: the owner tier is the one tier a
// human session satisfies on a write; the read and machine tiers never do.
func TestOwnerTierAdmitsAdminAndHumanOnEveryMethod(t *testing.T) {
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		for _, c := range []struct {
			kind Kind
			want bool
		}{{KindAdmin, true}, {KindHuman, true}, {KindMachine, false}, {KindRead, false}, {"", false}} {
			if got := (Principal{Kind: c.kind}).SatisfiesRequest(RequireOwner, m); got != c.want {
				t.Errorf("%q %s on the owner tier = %v, want %v", c.kind, m, got, c.want)
			}
		}
	}
	if RequireOwner.String() != "owner" || !RequireOwner.Valid() {
		t.Errorf("tier %v valid=%v", RequireOwner, RequireOwner.Valid())
	}
}

// TestPersonTierAdmitsAHumanSessionOnAWriteOnly: the person tier (contract
// 1.9) is satisfied by a human session on a state-changing method and by
// nothing else: no bearer kind (read, machine, admin), no anonymous caller,
// and no safe method, on which the session profile does not check the Origin.
func TestPersonTierAdmitsAHumanSessionOnAWriteOnly(t *testing.T) {
	for _, m := range []string{"GET", "HEAD", "OPTIONS", "POST", "PUT", "PATCH", "DELETE"} {
		write := m != "GET" && m != "HEAD" && m != "OPTIONS"
		for _, c := range []struct {
			kind Kind
			want bool
		}{{KindHuman, write}, {KindAdmin, false}, {KindMachine, false}, {KindRead, false}, {"", false}, {Kind("bogus"), false}} {
			if got := (Principal{Kind: c.kind, MachineID: "m1"}).SatisfiesRequest(RequirePerson, m); got != c.want {
				t.Errorf("%q %s on the person tier = %v, want %v", c.kind, m, got, c.want)
			}
		}
	}
	if (Principal{Kind: KindAdmin}).Satisfies(RequirePerson) {
		t.Error("the admin kind satisfies the person tier")
	}
	if RequirePerson.String() != "person" || !RequirePerson.Valid() || Tier(RequirePerson+1).Valid() {
		t.Errorf("tier %v valid=%v next valid=%v", RequirePerson, RequirePerson.Valid(), Tier(RequirePerson+1).Valid())
	}
}
