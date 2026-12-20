package auth

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
)

// machineIDPattern is the one machine_id syntax rule of the server, the
// kit's own rule (ops-kit daemon validateMachineID) with a length cap.
var machineIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:@+~-]{1,128}$`)

// MachineIDRule describes ValidMachineID for messages.
const MachineIDRule = `1 to 128 of A-Z a-z 0-9 . _ : @ + ~ -, and not "." or ".."`

// ValidMachineID reports whether id is a well-formed machine_id. Every
// package that accepts a machine_id (token issue, BindMachine) uses it.
func ValidMachineID(id string) bool {
	return machineIDPattern.MatchString(id) && id != "." && id != ".."
}

// ErrMachineMismatch is matched (errors.Is) by every *MachineMismatchError.
var ErrMachineMismatch = errors.New("machine_id does not match the token's machine")

// MachineMismatchError: the body names a machine other than the one the
// caller's token is bound to. It maps to 403.
type MachineMismatchError struct {
	// Bound is the machine the token was issued for.
	Bound string
	// Claimed is the machine_id the request body named.
	Claimed string
}

func (e *MachineMismatchError) Error() string {
	return fmt.Sprintf("machine_id %q does not match the token's machine %q", e.Claimed, e.Bound)
}

// Is makes errors.Is(err, ErrMachineMismatch) true.
func (e *MachineMismatchError) Is(target error) bool { return target == ErrMachineMismatch }

// ErrMachineIDInvalid is matched by every *MachineIDError.
var ErrMachineIDInvalid = errors.New("machine_id is missing or malformed")

// MachineIDError: the body's machine_id is required but empty, or is not a
// well-formed machine_id. It maps to 400.
type MachineIDError struct {
	// Claimed is the body value; empty when it was missing.
	Claimed string
}

func (e *MachineIDError) Error() string {
	if e.Claimed == "" {
		return "machine_id is required: this credential is not bound to a machine"
	}
	return fmt.Sprintf("machine_id %q is not valid: %s", echoClaimed(e.Claimed), MachineIDRule)
}

// maxEchoBytes bounds what MachineIDError.Error repeats of the caller's
// value. The text of an error must not grow with caller input: a log line or
// a message built from it stays short, and a control character, an escape
// sequence or a multi-byte sequence in it cannot reach a log or a terminal.
const maxEchoBytes = 32

// echoClaimed returns s cut to maxEchoBytes, with every byte outside the
// machine_id character set (A-Z a-z 0-9 . _ : @ + ~ -) shown as "?", and
// "..." appended when it was cut. The result is ASCII, at most
// maxEchoBytes+3 bytes.
func echoClaimed(s string) string {
	cut := len(s) > maxEchoBytes
	if cut {
		s = s[:maxEchoBytes]
	}
	b := make([]byte, 0, len(s)+3)
	for i := 0; i < len(s); i++ {
		if c := s[i]; machineIDByte(c) {
			b = append(b, c)
		} else {
			b = append(b, '?')
		}
	}
	if cut {
		b = append(b, "..."...)
	}
	return string(b)
}

func machineIDByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	switch c {
	case '.', '_', ':', '@', '+', '~', '-':
		return true
	}
	return false
}

// Is makes errors.Is(err, ErrMachineIDInvalid) true.
func (e *MachineIDError) Is(target error) bool { return target == ErrMachineIDInvalid }

// ErrMachineWriteForbidden: the caller's kind may not write for any machine.
// It maps to 403.
var ErrMachineWriteForbidden = errors.New("this credential may not write machine data")

// BindMachine is the one binding rule for machine data (ADR-0007 Decision
// 7.1). Every handler that stores a machine_id taken from a request calls it
// with the request's principal (httpapi.PrincipalFrom; the zero Principal
// when anonymous) and the body's machine_id, possibly empty, and stores the
// machine_id it returns, never the body value. It decides by the
// principal's kind alone and fails closed, whatever tier the route declares:
//
//		principal                         empty body    same id    other id    malformed
//		machine, bound to a machine_id    stamped       accepted   403         400
//		machine, unbound (shared token)   400           -          accepted    400
//		admin                             400           -          accepted    400
//		read, human, anonymous, unknown   403           403        403         403
//
//	  - A bound machine token (per-machine token, p.MachineID set) writes only
//	    for its own machine: an empty body is stamped with it, an equal one is
//	    accepted, a different well-formed one is *MachineMismatchError.
//	  - The unbound machine token (shared, kept for side-by-side running) and
//	    the admin tier may write for any machine, but must name it: an empty
//	    body is *MachineIDError.
//	  - Every other kind is ErrMachineWriteForbidden.
//	  - A non-empty body value that is not ValidMachineID is *MachineIDError
//	    for every kind allowed to write. Comparison is exact (case-sensitive).
//
// On error the returned machine_id is empty and nothing may be written.
// BindingStatus gives the HTTP status for an error.
func BindMachine(p Principal, bodyMachineID string) (string, error) {
	if p.Kind != KindMachine && p.Kind != KindAdmin {
		return "", ErrMachineWriteForbidden
	}
	if bodyMachineID != "" && !ValidMachineID(bodyMachineID) {
		return "", &MachineIDError{Claimed: bodyMachineID}
	}
	if p.Kind == KindMachine && p.MachineID != "" {
		if bodyMachineID == "" || bodyMachineID == p.MachineID {
			return p.MachineID, nil
		}
		return "", &MachineMismatchError{Bound: p.MachineID, Claimed: bodyMachineID}
	}
	if bodyMachineID == "" {
		return "", &MachineIDError{}
	}
	return bodyMachineID, nil
}

// BindingStatus maps a BindMachine error to its HTTP status: 400 for
// ErrMachineIDInvalid, 403 for ErrMachineMismatch and
// ErrMachineWriteForbidden, 500 for anything else.
func BindingStatus(err error) int {
	switch {
	case errors.Is(err, ErrMachineIDInvalid):
		return http.StatusBadRequest
	case errors.Is(err, ErrMachineMismatch), errors.Is(err, ErrMachineWriteForbidden):
		return http.StatusForbidden
	default:
		return http.StatusInternalServerError
	}
}
