package webpush

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"

	"github.com/hive-controls/ops-cockpit/internal/feature"
)

// The purposes of the lane's two keys, each derived from the session key
// through feature.Keys: the server key (VAPID, RFC 8292) and the key of the
// delivery receipt. Changing either changes the key for every device.
const (
	vapidPurpose = "web push vapid v1"
	ackPurpose   = "web push ack v1"
)

// serverKey is the server's P-256 key and what is published of it.
type serverKey struct {
	priv *ecdsa.PrivateKey
	// public is the uncompressed public key, base64url without padding: the
	// applicationServerKey a browser subscribes with.
	public string
	// id is the first 8 hex digits of SHA-256 of the uncompressed public key.
	id string
}

// deriveServerKey reads the 32 bytes of keys.DeriveKey(vapidPurpose) as a
// P-256 private scalar. A value that is not one (zero, or at or above the
// order of the curve: about one in 2^32) is derived again under
// "web push vapid v1/1", then "/2", and so on. With no keys (a test without a
// sessions lane) the key is random and lasts until the server stops.
func deriveServerKey(keys feature.Keys) (serverKey, error) {
	for i := 0; i < 64; i++ {
		var b []byte
		if keys == nil {
			b = make([]byte, 32)
			if _, err := rand.Read(b); err != nil {
				return serverKey{}, err
			}
		} else {
			purpose := vapidPurpose
			if i > 0 {
				purpose += "/" + strconv.Itoa(i)
			}
			b = keys.DeriveKey(purpose)
		}
		priv, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), b)
		if err != nil {
			continue
		}
		pub, err := priv.PublicKey.Bytes()
		if err != nil {
			return serverKey{}, err
		}
		sum := sha256.Sum256(pub)
		return serverKey{priv: priv, public: base64.RawURLEncoding.EncodeToString(pub), id: hex.EncodeToString(sum[:4])}, nil
	}
	return serverKey{}, errors.New("webpush: no server key could be derived")
}

// ackKeyFrom is the receipt's key: keys.DeriveKey(ackPurpose), or random
// with no keys.
func ackKeyFrom(keys feature.Keys) []byte {
	if keys != nil {
		return keys.DeriveKey(ackPurpose)
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}

// ackLen is the length of a receipt's MAC in octets, and ackChars of its
// base64url text.
const (
	ackLen   = 16
	ackChars = 22
)

// receipt is the delivery receipt of message n to subscription sid:
// HMAC-SHA256 under the receipt key of sid (its 32 hex digits) followed by n
// as 8 octets big-endian, cut to ackLen octets, base64url without padding.
// It travels only inside the encrypted payload, so only the device has it.
func receipt(key []byte, sid string, n int64) string {
	return base64.RawURLEncoding.EncodeToString(receiptMAC(key, sid, n))
}

func receiptMAC(key []byte, sid string, n int64) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(sid))
	var nb [8]byte
	binary.BigEndian.PutUint64(nb[:], uint64(n))
	m.Write(nb[:])
	return m.Sum(nil)[:ackLen]
}

// receiptValid checks a receipt in constant time.
func receiptValid(key []byte, sid string, n int64, ack string) bool {
	if len(ack) != ackChars {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(ack)
	if err != nil || len(got) != ackLen {
		return false
	}
	return hmac.Equal(got, receiptMAC(key, sid, n))
}
