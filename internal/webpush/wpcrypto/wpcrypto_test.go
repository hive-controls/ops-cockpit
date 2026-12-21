package wpcrypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"strings"
	"testing"
)

// b64 decodes a base64url value as the RFCs print it: without padding, with
// whitespace where the text wraps.
func b64(t *testing.T, s string) []byte {
	t.Helper()
	s = strings.Join(strings.Fields(s), "")
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatalf("decoding %q: %v", s, err)
	}
	return b
}

func p256Private(t *testing.T, raw []byte) *ecdh.PrivateKey {
	t.Helper()
	k, err := ecdh.P256().NewPrivateKey(raw)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func equal(t *testing.T, name string, got, want []byte) {
	t.Helper()
	if !bytes.Equal(got, want) {
		t.Errorf("%s:\n got %s\nwant %s", name, base64.RawURLEncoding.EncodeToString(got), base64.RawURLEncoding.EncodeToString(want))
	}
}

// The example of RFC 8291 (Web Push Encryption, November 2017): the inputs
// and every intermediate value of Appendix A ("Intermediate Values for
// Encryption", pages 12 and 13) and the final body of section 5 ("Push
// Message Encryption Example", page 8), copied from the RFC text at
// rfc-editor.org.
var rfc8291 = struct {
	plaintext, asPublic, asPrivate, uaPublic, uaPrivate, salt, auth,
	ecdhSecret, prkKey, keyInfo, ikm, prk, cekInfo, cek, nonceInfo, nonce,
	header, padded, ciphertext, body string
}{
	plaintext: `V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0byBiZSBhIHdhdGVybWVsb24`,
	asPublic: `BP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27mlmlMoZIIg
	           Dll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A8`,
	asPrivate: `yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw`,
	uaPublic: `BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-
	           JvLexhqUzORcx aOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4`,
	uaPrivate:  `q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94`,
	salt:       `DGv6ra1nlYgDCS1FRnbzlw`,
	auth:       `BTBZMqHH6r4Tts7J_aSIgg`,
	ecdhSecret: `kyrL1jIIOHEzg3sM2ZWRHDRB62YACZhhSlknJ672kSs`,
	prkKey:     `Snr3JMxaHVDXHWJn5wdC52WjpCtd2EIEGBykDcZW32k`,
	keyInfo: `V2ViUHVzaDogaW5mbwAEJXGyvs3942BVG
	          q8e0PTNNmwR zr5VX4m8t7GGpTM5FzFo7OLr4BhZe9MEebhuPI-OztV3
	          ylkYfpJGmQ22ggCLDgT-M_SrDepxkU21WCP3O1SUj0Ew
	          bZIHMtu5pZpTKGSCIA5Zent7wmC6HCJ5mFgJkuk5cwAv MBKiiujwa7t45ewP`,
	ikm:       `S4lYMb_L0FxCeq0WhDx813KgSYqU26kOyzWUdsXYyrg`,
	prk:       `09_eUZGrsvxChDCGRCdkLiDXrReGOEVeSCdCcPBSJSc`,
	cekInfo:   `Q29udGVudC1FbmNvZGluZzogYWVzMTI4Z2NtAA`,
	cek:       `oIhVW04MRdy2XN9CiKLxTg`,
	nonceInfo: `Q29udGVudC1FbmNvZGluZzogbm9uY2UA`,
	nonce:     `4h_95klXJ5E_qnoN`,
	header: `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z 9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
	         mlMoZIIgDll6e3vCYLocInmYWAmS6Tlz AC8wEqKK6PBru3jl7A8`,
	padded: `V2hlbiBJIGdyb3cgdXAsIEkgd2FudCB0 byBiZSBhIHdhdGVybWVsb24C`,
	ciphertext: `8pfeW0KbunFT06SuDKoJH9Ql87S1QUrd irN6GcG7sFz1y1sqLgVi1VhjVkHsUoEs
	             bI_0LpXMuGvnzQ`,
	body: `DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml
	       mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT
	       pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN`,
}

func TestRFC8291AppendixAIntermediateValues(t *testing.T) {
	v := rfc8291
	as := p256Private(t, b64(t, v.asPrivate))
	equal(t, "as_public from as_private", as.PublicKey().Bytes(), b64(t, v.asPublic))

	k, err := deriveKeys(b64(t, v.uaPublic), b64(t, v.auth), as)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "ecdh_secret", k.ecdhSecret, b64(t, v.ecdhSecret))
	equal(t, "PRK_key", k.prkKey, b64(t, v.prkKey))
	equal(t, "key_info", k.keyInfo, b64(t, v.keyInfo))
	equal(t, "IKM", k.ikm, b64(t, v.ikm))

	// The receiver reaches the same secret with its own private key.
	ua := p256Private(t, b64(t, v.uaPrivate))
	equal(t, "ua_public from ua_private", ua.PublicKey().Bytes(), b64(t, v.uaPublic))
	asPub, err := ecdh.P256().NewPublicKey(b64(t, v.asPublic))
	if err != nil {
		t.Fatal(err)
	}
	s, err := ua.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "ECDH(ua_private, as_public)", s, b64(t, v.ecdhSecret))

	ck, err := contentKeys(k.ikm, b64(t, v.salt))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "cek_info", []byte(cekInfo), b64(t, v.cekInfo))
	equal(t, "nonce_info", []byte(nonceInfo), b64(t, v.nonceInfo))
	equal(t, "PRK", ck.prk, b64(t, v.prk))
	equal(t, "CEK", ck.cek, b64(t, v.cek))
	equal(t, "NONCE", ck.nonce, b64(t, v.nonce))

	h := header(b64(t, v.salt), RecordSize, k.asPublic)
	if len(h) != 86 {
		t.Errorf("the header is %d octets, want 86", len(h))
	}
	equal(t, "header", h, b64(t, v.header))

	ct, err := sealRecord(ck.cek, ck.nonce, b64(t, v.padded))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "ciphertext", ct, b64(t, v.ciphertext))
}

func TestRFC8291Section5Body(t *testing.T) {
	v := rfc8291
	pt := b64(t, v.plaintext)
	if string(pt) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("the plaintext decodes to %q", pt)
	}
	// The RFC's example is not padded: the record is the data and the
	// delimiter only.
	body, err := encrypt(b64(t, v.uaPublic), b64(t, v.auth), pt, p256Private(t, b64(t, v.asPrivate)), b64(t, v.salt), len(pt)+1)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "body", body, b64(t, v.body))
}

// The examples of RFC 8188 (Encrypted Content-Encoding for HTTP, June 2017),
// section 3.1 ("Encryption of a Response", pages 6 and 7) and section 3.2
// ("Encryption with Multiple Records", page 7), copied from the RFC text at
// rfc-editor.org.
func TestRFC8188Section31SingleRecord(t *testing.T) {
	ikm := b64(t, `yqdlZ-tYemfogSmv7Ws5PQ`)
	salt := b64(t, `I1BsxtFttlv3u_Oo94xnmw`)
	ck, err := contentKeys(ikm, salt)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "PRK", ck.prk, b64(t, `zyeH5phsIsgUyd4oiSEIy35x-gIi4aM7y0hCF8mwn9g`))
	equal(t, "CEK", ck.cek, b64(t, `_wniytB-ofscZDh4tbSjHw`))
	equal(t, "NONCE", ck.nonce, b64(t, `Bcs8gkIRKLI8GeI8`))
	record := b64(t, `SSBhbSB0aGUgd2FscnVzAg`)
	if string(record) != "I am the walrus\x02" {
		t.Fatalf("the unencrypted data decodes to %q", record)
	}
	ct, err := sealRecord(ck.cek, ck.nonce, record)
	if err != nil {
		t.Fatal(err)
	}
	body := append(header(salt, 4096, nil), ct...)
	equal(t, "body", body, b64(t, `I1BsxtFttlv3u_Oo94xnmwAAEAAA-NAVub2qFgBEuQKRapoZu-IxkIva3MEB1PD-
	                               ly8Thjg`))
}

func TestRFC8188Section32MultipleRecords(t *testing.T) {
	ikm := b64(t, `BO3ZVPxUlnLORbVGMpbT1Q`)
	body := b64(t, `uNCkWiNYzKTnBN9ji3-qWAAAABkCYTHOG8chz_gnvgOqdGYovxyjuqRyJFjEDyoF
	                1Fvkj6hQPdPHI51OEUKEpgz3SsLWIqS_uA`)
	salt := body[:16]
	h := header(salt, 25, []byte("a1"))
	equal(t, "header", body[:len(h)], h)
	ck, err := contentKeys(ikm, salt)
	if err != nil {
		t.Fatal(err)
	}
	// Each record has its own nonce: NONCE XOR the record's sequence number
	// (section 2.3). The first record ends with the delimiter 0x01 and one
	// zero octet, the last with 0x02 (section 2).
	records := body[len(h):]
	var got []byte
	for seq := 0; len(records) > 0; seq++ {
		n := min(25, len(records))
		nonce := bytes.Clone(ck.nonce)
		last := binary.BigEndian.Uint64(nonce[4:]) ^ uint64(seq)
		binary.BigEndian.PutUint64(nonce[4:], last)
		pt := open(t, ck.cek, nonce, records[:n])
		records = records[n:]
		end := bytes.TrimRight(pt, "\x00")
		want := byte(0x01)
		if len(records) == 0 {
			want = 0x02
		}
		if len(end) == 0 || end[len(end)-1] != want {
			t.Fatalf("record %d: the delimiter is not 0x%02x: %x", seq, want, pt)
		}
		got = append(got, end[:len(end)-1]...)
	}
	if string(got) != "I am the walrus" {
		t.Fatalf("the records decrypt to %q", got)
	}
}

func open(t *testing.T, cek, nonce, ct []byte) []byte {
	t.Helper()
	block, err := aes.NewCipher(cek)
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		t.Fatalf("decrypting: %v", err)
	}
	return pt
}

// decrypt is the browser's side of RFC 8291, written here from the RFC so
// that Encrypt's output is checked by code it does not share: it reads the
// header, derives the keys with the browser's private key and opens the one
// record.
func decrypt(t *testing.T, body []byte, ua *ecdh.PrivateKey, auth []byte) (record []byte, rs uint32) {
	t.Helper()
	if len(body) < 86 || body[20] != 65 {
		t.Fatalf("the header is not 86 octets with a 65-octet key id: %x", body[:min(len(body), 86)])
	}
	salt, keyID := body[:16], body[21:86]
	rs = binary.BigEndian.Uint32(body[16:20])
	asPub, err := ecdh.P256().NewPublicKey(keyID)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := ua.ECDH(asPub)
	if err != nil {
		t.Fatal(err)
	}
	info := append(append(append([]byte("WebPush: info\x00"), ua.PublicKey().Bytes()...), keyID...), 1)
	prkKey := hmacSHA256(auth, secret)
	ikm := hmacSHA256(prkKey, info)
	prk := hmacSHA256(salt, ikm)
	cek := hmacSHA256(prk, []byte(cekInfo+"\x01"))[:16]
	nonce := hmacSHA256(prk, []byte(nonceInfo+"\x01"))[:12]
	return open(t, cek, nonce, body[86:]), rs
}

func TestEncryptPadsEveryMessageToOneSize(t *testing.T) {
	ua, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	rand.Read(auth)
	for _, n := range []int{0, 1, 100, MaxPlaintext} {
		as, _ := ecdh.P256().GenerateKey(rand.Reader)
		salt := make([]byte, 16)
		rand.Read(salt)
		data := bytes.Repeat([]byte{'x'}, n)
		body, err := Encrypt(ua.PublicKey().Bytes(), auth, data, as, salt)
		if err != nil {
			t.Fatalf("%d octets: %v", n, err)
		}
		if len(body) != 86+PaddedSize+16 {
			t.Errorf("%d octets: the body is %d octets, want %d", n, len(body), 86+PaddedSize+16)
		}
		record, rs := decrypt(t, body, ua, auth)
		if rs != RecordSize || rs <= PaddedSize+16 {
			t.Errorf("rs = %d", rs)
		}
		if len(record) != PaddedSize {
			t.Fatalf("%d octets: the record is %d octets, want %d", n, len(record), PaddedSize)
		}
		if !bytes.Equal(record[:n], data) || record[n] != 0x02 || len(bytes.Trim(record[n+1:], "\x00")) != 0 {
			t.Errorf("%d octets: the record is not data, 0x02, zeros: %x", n, record)
		}
	}
	as, _ := ecdh.P256().GenerateKey(rand.Reader)
	if _, err := Encrypt(ua.PublicKey().Bytes(), auth, make([]byte, MaxPlaintext+1), as, make([]byte, 16)); err == nil {
		t.Error("a plaintext over MaxPlaintext was encrypted")
	}
}

// TestEncryptRefusesABadBrowserKey: RFC 8291 section 7 requires the browser's
// public key to be checked to be on P-256; section 3.2 fixes the secret at 16
// octets.
func TestEncryptRefusesABadBrowserKey(t *testing.T) {
	v := rfc8291
	good := b64(t, v.uaPublic)
	offCurve := bytes.Clone(good)
	offCurve[64] ^= 1
	zero := make([]byte, 65)
	zero[0] = 4
	// x = p, the field prime: out of range.
	xIsP := bytes.Clone(good)
	pHex, _ := hex.DecodeString("ffffffff00000001000000000000000000000000ffffffffffffffffffffffff")
	copy(xIsP[1:33], pHex)
	wrongForm := bytes.Clone(good)
	wrongForm[0] = 5
	compressed := append([]byte{2 + good[64]&1}, good[1:33]...)
	auth := b64(t, v.auth)
	as := p256Private(t, b64(t, v.asPrivate))
	salt := b64(t, v.salt)
	for name, c := range map[string]struct{ key, auth []byte }{
		"off the curve":       {offCurve, auth},
		"point (0, 0)":        {zero, auth},
		"x out of range":      {xIsP, auth},
		"not uncompressed":    {wrongForm, auth},
		"compressed":          {compressed, auth},
		"empty":               {nil, auth},
		"secret of 15 octets": {good, auth[:15]},
		"secret of 17 octets": {good, append(bytes.Clone(auth), 0)},
	} {
		if _, err := Encrypt(c.key, c.auth, []byte("x"), as, salt); err == nil {
			t.Errorf("%s: encrypted", name)
		}
	}
	x25519, _ := ecdh.X25519().GenerateKey(rand.Reader)
	if _, err := Encrypt(good, auth, []byte("x"), x25519, salt); err == nil {
		t.Error("an X25519 server key was used")
	}
	if _, err := Encrypt(good, auth, []byte("x"), as, salt[:15]); err == nil {
		t.Error("a 15-octet salt was used")
	}
	if _, err := Encrypt(good, auth, []byte("x"), as, salt); err != nil {
		t.Errorf("the good key was refused: %v", err)
	}
}

func hmacSHA256(key, data []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(data)
	return m.Sum(nil)
}
