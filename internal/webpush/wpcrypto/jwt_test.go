package wpcrypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"
)

// verifyJWT checks an ES256 token against a public key the way a push
// service does (RFC 8292 section 4.2, RFC 7515), and returns its header and
// claims.
func verifyJWT(t *testing.T, token string, pub *ecdsa.PublicKey) (header, claims map[string]any) {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("the token has %d parts", len(parts))
	}
	sig := b64(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("the signature is %d octets, want 64 (r and s)", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		t.Fatal("the signature does not verify with the public key")
	}
	for i, out := range []*map[string]any{&header, &claims} {
		if err := json.Unmarshal(b64(t, parts[i]), out); err != nil {
			t.Fatal(err)
		}
	}
	return header, claims
}

// The example of RFC 8292 (VAPID for Web Push, November 2017), section 2.4
// ("Example", pages 5 and 6, Figures 1 and 2), copied from the RFC text at
// rfc-editor.org.
const (
	rfc8292Token = `eyJ0eXAiOiJKV1QiLCJhbGciOiJFUzI1NiJ9.eyJhdWQiOiJodHRwczovL3
	B1c2guZXhhbXBsZS5uZXQiLCJleHAiOjE0NTM1MjM3NjgsInN1YiI6Im1ha
	Wx0bzpwdXNoQGV4YW1wbGUuY29tIn0.i3CYb7t4xfxCDquptFOepC9GAu_H
	LGkMlMuCGSK2rpiUfnK9ojFwDXb1JrErtmysazNjjvW2L9OkSSHzvoD1oA`
	rfc8292Key = `BA1Hxzyi1RUM1b5wjxsn7nGxAszw2u61m164i3MrAIxHF6YK5h4SDYic-dR
	uU_RCPCfA5aq9ojSwk5Y2EmClBPs`
)

func TestRFC8292ExampleToken(t *testing.T) {
	token := strings.Join(strings.Fields(rfc8292Token), "")
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), b64(t, rfc8292Key))
	if err != nil {
		t.Fatal(err)
	}
	// The RFC's own token verifies with its own k=, so verifyJWT is the
	// check a push service makes.
	_, claims := verifyJWT(t, token, pub)
	if claims["aud"] != "https://push.example.net" || claims["exp"] != float64(1453523768) || claims["sub"] != "mailto:push@example.com" {
		t.Fatalf("claims %v", claims)
	}

	// SignJWT writes the same signing input byte for byte (the signature
	// differs on every run).
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ours, err := SignJWT(key, "https://push.example.net", time.Unix(1453523768, 0), "mailto:push@example.com")
	if err != nil {
		t.Fatal(err)
	}
	wantInput := token[:strings.LastIndex(token, ".")]
	if got := ours[:strings.LastIndex(ours, ".")]; got != wantInput {
		t.Fatalf("signing input:\n got %s\nwant %s", got, wantInput)
	}
	verifyJWT(t, ours, &key.PublicKey)
}

func TestSignJWT(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(12 * time.Hour).Truncate(time.Second)
	token, err := SignJWT(key, "https://push.example.net", exp, "https://cockpit.example.com")
	if err != nil {
		t.Fatal(err)
	}
	header, claims := verifyJWT(t, token, &key.PublicKey)
	if header["typ"] != "JWT" || header["alg"] != "ES256" || len(header) != 2 {
		t.Errorf("header %v", header)
	}
	if claims["aud"] != "https://push.example.net" || claims["exp"] != float64(exp.Unix()) || claims["sub"] != "https://cockpit.example.com" || len(claims) != 3 {
		t.Errorf("claims %v", claims)
	}

	// Another key does not verify it.
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	parts := strings.Split(token, ".")
	sig := b64(t, parts[2])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if ecdsa.Verify(&other.PublicKey, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Error("the token verifies with another key")
	}

	// No contact leaves the claim out.
	token, err = SignJWT(key, "https://push.example.net", exp, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, claims := verifyJWT(t, token, &key.PublicKey); len(claims) != 2 {
		t.Errorf("claims without a contact: %v", claims)
	}

	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if _, err := SignJWT(p384, "https://push.example.net", exp, ""); err == nil {
		t.Error("a P-384 key signed")
	}
	if _, err := SignJWT(key, "", exp, ""); err == nil {
		t.Error("a token without an audience was signed")
	}
}
