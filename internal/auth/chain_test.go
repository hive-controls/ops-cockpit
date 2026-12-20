package auth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakeProfile answers with a fixed outcome and records whether it was asked.
type fakeProfile struct {
	p     Principal
	err   error
	asked bool
}

func (f *fakeProfile) Verify(*http.Request) (Principal, error) {
	f.asked = true
	return f.p, f.err
}

var errStoreDown = errors.New("store down")

func TestChainRule(t *testing.T) {
	ok := func(k Kind) *fakeProfile { return &fakeProfile{p: Principal{Kind: k}} }
	none := func() *fakeProfile { return &fakeProfile{err: ErrNoCredential} }
	unrec := func() *fakeProfile { return &fakeProfile{err: ErrUnrecognizedCredential} }
	invalid := func() *fakeProfile { return &fakeProfile{err: ErrInvalidCredential} }
	fail := func() *fakeProfile { return &fakeProfile{err: errStoreDown} }

	cases := []struct {
		name     string
		profiles []*fakeProfile
		want     Kind
		wantErr  error
	}{
		{"empty chain is anonymous", nil, "", ErrNoCredential},
		{"all decline: anonymous", []*fakeProfile{none(), none()}, "", ErrNoCredential},
		{"first principal wins", []*fakeProfile{ok(KindRead), ok(KindAdmin)}, KindRead, nil},
		{"later profile accepts a bearer the first did not issue", []*fakeProfile{unrec(), ok(KindMachine)}, KindMachine, nil},
		{"no profile issued the bearer: invalid", []*fakeProfile{unrec(), unrec()}, "", ErrInvalidCredential},
		{"unrecognized by one, absent for the other: invalid", []*fakeProfile{unrec(), none()}, "", ErrInvalidCredential},
		{"claimed invalid ends the chain", []*fakeProfile{invalid(), ok(KindAdmin)}, "", ErrInvalidCredential},
		{"failure is not anonymous", []*fakeProfile{fail(), ok(KindAdmin)}, "", errStoreDown},
		{"anonymous cookie profile then valid bearer", []*fakeProfile{none(), ok(KindRead)}, KindRead, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			chain := Chain{}
			for _, p := range c.profiles {
				chain = append(chain, p)
			}
			p, err := chain.Verify(httptest.NewRequest("GET", "/", nil))
			if !errors.Is(err, c.wantErr) || p.Kind != c.want {
				t.Fatalf("got (%q, %v), want (%q, %v)", p.Kind, err, c.want, c.wantErr)
			}
		})
	}
}

func TestChainAsksEveryProfileBeforeCallingABearerInvalid(t *testing.T) {
	a, b := &fakeProfile{err: ErrUnrecognizedCredential}, &fakeProfile{err: ErrUnrecognizedCredential}
	if _, err := (Chain{a, b}).Verify(httptest.NewRequest("GET", "/", nil)); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("err = %v", err)
	}
	if !a.asked || !b.asked {
		t.Fatal("chain stopped before asking every profile")
	}
}

// TestTwoBearerProfilesCoexist uses two real StaticTokens as stand-ins for the
// static tier tokens and per-machine tokens.
func TestTwoBearerProfilesCoexist(t *testing.T) {
	first, err := NewStaticTokens(readTok, "", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewStaticTokens("", "", adminTok)
	if err != nil {
		t.Fatal(err)
	}
	chain := Chain{first, second}
	for tok, want := range map[string]Kind{readTok: KindRead, adminTok: KindAdmin} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("Authorization", "Bearer "+tok)
		if p, err := chain.Verify(r); err != nil || p.Kind != want {
			t.Fatalf("token for %s: (%q, %v)", want, p.Kind, err)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("z", MinTokenLength))
	if _, err := chain.Verify(r); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("unknown bearer: %v", err)
	}
	if _, err := chain.Verify(httptest.NewRequest("GET", "/", nil)); !errors.Is(err, ErrNoCredential) {
		t.Fatalf("no header: %v", err)
	}
}
