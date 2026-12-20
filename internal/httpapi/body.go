package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"unicode/utf8"
)

// JSONBody says how ReadJSON reads one route's body.
type JSONBody struct {
	// Max caps this route's body below the chain's whole-request cap
	// (cockpitapi.MaxRequestBytes, applied by Chain to every request). Zero
	// means the chain's cap alone. A larger value has no effect: the chain's
	// cap is read first.
	Max int64
	// ValidUTF8 refuses a body that is not valid UTF-8 (400) instead of
	// letting the decoder replace the bad bytes: a route that must never
	// store a replacement character sets it.
	ValidUTF8 bool
	// Hint tells the caller what to send; it is the hint of the 400 answer.
	// Empty means a generic one.
	Hint string
}

// ReadJSON decodes exactly one JSON value from the request body into v: the
// one body reader of the server. Unknown object fields are ignored (the
// contract grows additively). It reports whether v is filled; when it is not,
// the answer has been written and the handler returns:
//
//   - 413 "request body too large", the limit in the hint, when the body is
//     over the route's Max or the chain's cap (the same answer the chain
//     gives for a declared Content-Length over its cap);
//   - 400 when the body is not valid UTF-8 (only with ValidUTF8), is empty or
//     not valid JSON, does not fit v, or has anything after its one value.
//
// The answers carry no part of the body.
func ReadJSON(w http.ResponseWriter, r *http.Request, o JSONBody, v any) bool {
	body := io.Reader(http.NoBody)
	if r.Body != nil {
		body = r.Body
		if o.Max > 0 {
			body = http.MaxBytesReader(w, r.Body, o.Max)
		}
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			WriteTooLarge(w, tooBig.Limit)
			return false
		}
		WriteError(w, http.StatusBadRequest, "the request body could not be read", "")
		return false
	}
	hint := o.Hint
	if hint == "" {
		hint = "send one JSON value of the shape of this route"
	}
	if o.ValidUTF8 && !utf8.Valid(raw) {
		WriteError(w, http.StatusBadRequest, "the body is not valid UTF-8", "send JSON encoded as UTF-8")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		WriteError(w, http.StatusBadRequest, "malformed request body", hint)
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		WriteError(w, http.StatusBadRequest, "malformed request body",
			"the body must be one JSON value, with nothing after it")
		return false
	}
	return true
}

// WriteTooLarge is the one 413 answer, for a body over limit bytes.
func WriteTooLarge(w http.ResponseWriter, limit int64) {
	WriteError(w, http.StatusRequestEntityTooLarge, "request body too large", fmt.Sprintf("the limit is %d bytes", limit))
}
