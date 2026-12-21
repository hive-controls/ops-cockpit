// Package wpcrypto is the cryptography of web push, written with the Go
// standard library only: the message encryption of RFC 8291 over the
// "aes128gcm" content coding of RFC 8188 (Encrypt), and the ES256 token of
// RFC 8292 that identifies the server to a push service (SignJWT).
//
// Both functions take every random value as a parameter (the server's
// one-time key pair and the salt of Encrypt), so the tests can feed in the
// values the RFCs print and compare every byte. The caller makes fresh random
// values for each message.
//
// # The message
//
// A message is one record (RFC 8291 section 4). Its plaintext is padded to
// PaddedSize octets: the data, the delimiter 0x02, then zero octets. Every
// message therefore has the same length, so the push service cannot tell one
// from another by size (RFC 8291 section 7). The data may be at most
// MaxPlaintext octets. The record size in the header is RecordSize.
//
// The browser's public key is checked to be a valid uncompressed point on
// P-256 before it is used (RFC 8291 section 7); the authentication secret
// must be 16 octets (section 3.2).
package wpcrypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// PaddedSize is the length of every record's plaintext: data, the
	// delimiter and the zero padding.
	PaddedSize = 256
	// MaxPlaintext is the most data one message carries.
	MaxPlaintext = PaddedSize - 1
	// RecordSize is the "rs" of the content-coding header. It must be larger
	// than the padded plaintext plus the 16-octet tag (RFC 8291 section 4);
	// 4096 is the value of the RFC's own example.
	RecordSize = 4096

	authSize  = 16 // RFC 8291 section 3.2
	saltSize  = 16 // RFC 8188 section 2.1
	keySize   = 65 // an uncompressed P-256 point
	tagSize   = 16 // AEAD_AES_128_GCM
	delimLast = 0x02
)

// Encrypt encrypts plaintext for the browser whose subscription holds the
// public key uaPublic (65 octets, uncompressed) and the authentication
// secret auth (16 octets). asPrivate is the server's one-time P-256 key for
// this message and salt its 16 random octets. The result is the whole
// request body: the 86-octet header followed by the one encrypted record.
func Encrypt(uaPublic, auth, plaintext []byte, asPrivate *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, fmt.Errorf("wpcrypto: plaintext of %d octets is over the limit of %d", len(plaintext), MaxPlaintext)
	}
	return encrypt(uaPublic, auth, plaintext, asPrivate, salt, PaddedSize)
}

// encrypt is Encrypt with the padded size as a parameter: the RFC's example
// is not padded (size len(plaintext)+1).
func encrypt(uaPublic, auth, plaintext []byte, asPrivate *ecdh.PrivateKey, salt []byte, size int) ([]byte, error) {
	if len(salt) != saltSize {
		return nil, fmt.Errorf("wpcrypto: the salt must be %d octets", saltSize)
	}
	if size < len(plaintext)+1 || size+tagSize > RecordSize {
		return nil, errors.New("wpcrypto: the padded size does not fit one record")
	}
	k, err := deriveKeys(uaPublic, auth, asPrivate)
	if err != nil {
		return nil, err
	}
	ck, err := contentKeys(k.ikm, salt)
	if err != nil {
		return nil, err
	}
	record := make([]byte, size)
	copy(record, plaintext)
	record[len(plaintext)] = delimLast
	ct, err := sealRecord(ck.cek, ck.nonce, record)
	if err != nil {
		return nil, err
	}
	return append(header(salt, RecordSize, k.asPublic), ct...), nil
}

// webpushKeys are the values of RFC 8291 section 3.4 up to IKM.
type webpushKeys struct {
	asPublic   []byte
	ecdhSecret []byte
	prkKey     []byte
	keyInfo    []byte
	ikm        []byte
}

// deriveKeys checks the browser's key and secret and combines the ECDH
// secret with the authentication secret (RFC 8291 sections 3.3 and 3.4).
func deriveKeys(uaPublic, auth []byte, asPrivate *ecdh.PrivateKey) (webpushKeys, error) {
	if len(auth) != authSize {
		return webpushKeys{}, fmt.Errorf("wpcrypto: the authentication secret must be %d octets", authSize)
	}
	if len(uaPublic) != keySize {
		return webpushKeys{}, fmt.Errorf("wpcrypto: the browser's public key must be %d octets", keySize)
	}
	// NewPublicKey accepts only a valid uncompressed point on the curve:
	// not the point at infinity, coordinates in range, on the curve (RFC
	// 8291 section 7).
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return webpushKeys{}, fmt.Errorf("wpcrypto: the browser's public key is not a P-256 point: %w", err)
	}
	if asPrivate == nil || asPrivate.Curve() != ecdh.P256() {
		return webpushKeys{}, errors.New("wpcrypto: the server's key must be a P-256 key")
	}
	secret, err := asPrivate.ECDH(ua)
	if err != nil {
		return webpushKeys{}, fmt.Errorf("wpcrypto: ECDH: %w", err)
	}
	asPublic := asPrivate.PublicKey().Bytes()
	prkKey, err := hkdf.Extract(sha256.New, secret, auth)
	if err != nil {
		return webpushKeys{}, err
	}
	info := make([]byte, 0, len("WebPush: info")+1+2*keySize)
	info = append(info, "WebPush: info"...)
	info = append(info, 0)
	info = append(info, uaPublic...)
	info = append(info, asPublic...)
	ikm, err := hkdf.Expand(sha256.New, prkKey, string(info), 32)
	if err != nil {
		return webpushKeys{}, err
	}
	return webpushKeys{asPublic: asPublic, ecdhSecret: secret, prkKey: prkKey, keyInfo: info, ikm: ikm}, nil
}

// cekInfo and nonceInfo are the HKDF info strings of RFC 8188 sections 2.2
// and 2.3.
const (
	cekInfo   = "Content-Encoding: aes128gcm\x00"
	nonceInfo = "Content-Encoding: nonce\x00"
)

// recordKeys are the values of RFC 8188 sections 2.2 and 2.3.
type recordKeys struct {
	prk, cek, nonce []byte
}

// contentKeys derives the content-encryption key and the nonce of the first
// record from the input keying material and the salt (RFC 8188 sections 2.2
// and 2.3).
func contentKeys(ikm, salt []byte) (recordKeys, error) {
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return recordKeys{}, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, cekInfo, 16)
	if err != nil {
		return recordKeys{}, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, nonceInfo, 12)
	if err != nil {
		return recordKeys{}, err
	}
	return recordKeys{prk: prk, cek: cek, nonce: nonce}, nil
}

// header is the content-coding header of RFC 8188 section 2.1: salt, record
// size, the key id's length and the key id.
func header(salt []byte, rs uint32, keyID []byte) []byte {
	h := make([]byte, 0, saltSize+4+1+len(keyID))
	h = append(h, salt...)
	h = binary.BigEndian.AppendUint32(h, rs)
	h = append(h, byte(len(keyID)))
	return append(h, keyID...)
}

// sealRecord encrypts one record with AEAD_AES_128_GCM and empty additional
// data (RFC 8188 section 2). nonce is the nonce of this record.
func sealRecord(cek, nonce, record []byte) ([]byte, error) {
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Seal(nil, nonce, record, nil), nil
}
