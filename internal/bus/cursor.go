package bus

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
)

// cursorPrefix names the cursor format; a cursor of another format is
// refused, so the format can change without a wrong page.
const cursorPrefix = "c1."

// A cursor is the arrival sequence number (bus_messages.seq) of the last
// message of a page. The list is newest arrival first, so the next page is
// exactly the messages with a smaller seq: it does not move when messages
// arrive, a message is never on two pages, none between them is skipped, and
// a status change between pages does not move the position either. A message
// that arrives meanwhile has a larger seq than any in the walk, so it belongs
// to the next fresh read from the top, never to the middle of this one.
//
// Wire form: "c1." + base64url (no padding) of
//
//	fingerprint (8 bytes) | seq (8 bytes, big endian) | checksum (4 bytes)
//
// The fingerprint binds the cursor to this database (bus_meta 'instance')
// and to the query it came from (project, id, agent, status, include_read:
// not limit, which may change between pages), so a cursor used with another
// filter or on another server is a 400, not a wrong page. The checksum
// catches truncation and accidental change. It is not a signature: a caller
// can build a cursor by hand, and that is no escalation, because a cursor
// only chooses where in the messages the caller may read a page starts.
const (
	fpLen     = 8
	seqLen    = 8
	sumLen    = 4
	cursorLen = fpLen + seqLen + sumLen
)

// errCursor is returned for every unusable cursor; the handler answers 400.
var errCursor = errors.New("cursor is not valid for this request")

func fingerprint(instance string, q listQuery) []byte {
	h := sha256.New()
	for _, part := range []string{"bus-cursor", instance, q.project, q.id, q.agent, q.status, boolString(q.includeRead)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return h.Sum(nil)[:fpLen]
}

func boolString(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func encodeCursor(instance string, q listQuery, seq int64) string {
	raw := append(fingerprint(instance, q), binary.BigEndian.AppendUint64(nil, uint64(seq))...)
	sum := sha256.Sum256(raw)
	raw = append(raw, sum[:sumLen]...)
	return cursorPrefix + base64.RawURLEncoding.EncodeToString(raw)
}

func decodeCursor(instance string, q listQuery, s string) (int64, error) {
	rest, ok := strings.CutPrefix(s, cursorPrefix)
	if !ok || len(s) > maxCursorBytes {
		return 0, errCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	if err != nil || len(raw) != cursorLen {
		return 0, errCursor
	}
	body, sum := raw[:cursorLen-sumLen], raw[cursorLen-sumLen:]
	want := sha256.Sum256(body)
	if string(want[:sumLen]) != string(sum) {
		return 0, errCursor
	}
	if string(body[:fpLen]) != string(fingerprint(instance, q)) {
		return 0, errCursor
	}
	seq := binary.BigEndian.Uint64(body[fpLen:])
	if seq == 0 || seq > 1<<62 {
		return 0, errCursor
	}
	return int64(seq), nil
}
