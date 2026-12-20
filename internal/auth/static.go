package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"net/http"
	"strings"
)

// MinTokenLength is the shortest bearer token StaticTokens accepts, in bytes.
const MinTokenLength = 32

// StaticTokens verifies one bearer token per tier, supplied at run time. A
// tier whose token is empty is absent: no credential matches it. The machine
// token is fleet-wide (not bound to a machine id); per-machine tokens are a
// separate Verifier profile.
type StaticTokens struct {
	entries []staticEntry
}

type staticEntry struct {
	kind   Kind
	digest [sha256.Size]byte
}

// NewStaticTokens builds the verifier. Each non-empty token must be at least
// MinTokenLength bytes, and no two tiers may share a token, because a shared
// token would make the caller's tier ambiguous.
func NewStaticTokens(read, machine, admin string) (*StaticTokens, error) {
	v := &StaticTokens{}
	seen := map[[sha256.Size]byte]Kind{}
	for _, t := range []struct {
		kind  Kind
		value string
	}{{KindRead, read}, {KindMachine, machine}, {KindAdmin, admin}} {
		if t.value == "" {
			continue
		}
		if len(t.value) < MinTokenLength {
			return nil, fmt.Errorf("%s token is %d bytes; at least %d are required", t.kind, len(t.value), MinTokenLength)
		}
		if strings.ContainsAny(t.value, " \t\r\n") {
			return nil, fmt.Errorf("%s token contains whitespace", t.kind)
		}
		d := sha256.Sum256([]byte(t.value))
		if other, dup := seen[d]; dup {
			return nil, fmt.Errorf("%s and %s tokens are identical; each tier needs its own token", other, t.kind)
		}
		seen[d] = t.kind
		v.entries = append(v.entries, staticEntry{kind: t.kind, digest: d})
	}
	return v, nil
}

// Configured reports whether a token is set for the given kind.
func (v *StaticTokens) Configured(k Kind) bool {
	for _, e := range v.entries {
		if e.kind == k {
			return true
		}
	}
	return false
}

// Verify implements Verifier. It reads an "Authorization: Bearer <token>"
// header and compares the token's digest with every configured tier in
// constant time, without stopping at the first match. A well-formed bearer
// that matches no tier is ErrUnrecognizedCredential, so another bearer
// profile in a Chain may still accept it; a malformed Authorization header
// is ErrInvalidCredential.
func (v *StaticTokens) Verify(r *http.Request) (Principal, error) {
	token, err := Bearer(r)
	if err != nil {
		return Principal{}, err
	}
	d := sha256.Sum256([]byte(token))
	var match Kind
	for _, e := range v.entries {
		if subtle.ConstantTimeCompare(d[:], e.digest[:]) == 1 {
			match = e.kind
		}
	}
	if match == "" {
		return Principal{}, ErrUnrecognizedCredential
	}
	return Principal{Kind: match}, nil
}

// Bearer extracts the bearer token, for every bearer profile. A missing
// Authorization header is ErrNoCredential; more than one, any other scheme,
// or an empty token is ErrInvalidCredential.
func Bearer(r *http.Request) (string, error) {
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		return "", ErrNoCredential
	}
	if len(values) > 1 {
		return "", ErrInvalidCredential
	}
	scheme, token, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", ErrInvalidCredential
	}
	token = strings.TrimSpace(token)
	if token == "" {
		return "", ErrInvalidCredential
	}
	return token, nil
}

var _ Verifier = (*StaticTokens)(nil)
