package wpcrypto

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"
)

// jwtHeader is the header of RFC 8292 section 2.4, in its order.
const jwtHeader = `{"typ":"JWT","alg":"ES256"}`

// claims are the claims of RFC 8292 section 2: the push service's origin,
// the expiry, and the optional contact.
type claims struct {
	Aud string `json:"aud"`
	Exp int64  `json:"exp"`
	Sub string `json:"sub,omitempty"`
}

// SignJWT signs the token of RFC 8292 with the server's P-256 key: ES256
// (ECDSA over P-256 with SHA-256, the signature as r and s of 32 octets each,
// RFC 7518 section 3.4). aud is the origin of the push resource, exp the time
// after which the token is invalid and sub the server's contact (an "https:"
// or "mailto:" URI; empty leaves the claim out). The caller keeps exp within
// 24 hours of now (RFC 8292 section 2).
func SignJWT(key *ecdsa.PrivateKey, aud string, exp time.Time, sub string) (string, error) {
	if key == nil || key.Curve != elliptic.P256() {
		return "", errors.New("wpcrypto: the signing key must be a P-256 key")
	}
	if aud == "" {
		return "", errors.New("wpcrypto: the token needs an audience")
	}
	body, err := json.Marshal(claims{Aud: aud, Exp: exp.Unix(), Sub: sub})
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding
	input := enc.EncodeToString([]byte(jwtHeader)) + "." + enc.EncodeToString(body)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + enc.EncodeToString(sig), nil
}
