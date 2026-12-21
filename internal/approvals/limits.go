package approvals

import (
	"net/http"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// The body cap of each approvals route that takes a body, derived from the
// contract's own field limits (cockpitapi/limits.go) and never typed by
// hand. A body over its route's cap is 413 before any of it is parsed; a
// body at the cap is read. Each cap is the longest valid body the route can
// get, counted generously, plus bodyAllowance:
//
//   - every string field at jsonBytes of its longest value: six bytes a
//     byte, the longest JSON form of a character (a \u escape), so no valid
//     body is refused however its sender escapes it;
//   - a base64url field's longest value is b64 of its decoded limit;
//   - bodyAllowance holds the keys, the punctuation, white space and the
//     fixed-shape fields (ids, times, digests, codes, the state and check
//     words), escaped the same way.
//
// The numbers are stated next to each route in approvals.go; a test holds the
// two together.
const bodyAllowance = 4 << 10

// jsonBytes is the longest JSON form of n bytes of a string's value.
func jsonBytes(n int) int64 { return 6 * int64(n) }

// b64 is the length of n bytes in unpadded base64url.
func b64(n int) int { return (4*n + 2) / 3 }

// assertionText is the text of an ApprovalAssertion's fields at their limits.
var assertionText = b64(cockpitapi.ApprovalMaxClientDataBytes) + b64(cockpitapi.ApprovalMaxAuthenticatorDataBytes) +
	b64(cockpitapi.ApprovalMaxSignatureBytes) + b64(cockpitapi.ApprovalMaxCredentialIDBytes) +
	b64(cockpitapi.ApprovalMaxUserHandleBytes)

var (
	maxUploadBody = jsonBytes(cockpitapi.ApprovalMaxCommandBytes+cockpitapi.ApprovalMaxFolderBytes+
		cockpitapi.ApprovalMaxRepoNameBytes+cockpitapi.ApprovalMaxHarnessBytes+cockpitapi.ApprovalSessionHintBytes+
		cockpitapi.ApprovalMaxRules*(cockpitapi.ApprovalMaxRuleIDBytes+cockpitapi.ApprovalMaxRuleWordsBytes)+
		// contract 1.10: rp_id, and credential_ids at their most entries
		cockpitapi.ApprovalMaxRPIDBytes+cockpitapi.ApprovalMaxCredentialIDs*b64(cockpitapi.ApprovalMaxCredentialIDBytes)) +
		3*cockpitapi.ApprovalMaxCredentialIDs + // each entry's two quotes and comma, beyond the allowance
		bodyAllowance
	maxApproveBody  = jsonBytes(assertionText) + bodyAllowance
	maxDenyBody     = jsonBytes(cockpitapi.ApprovalMaxReasonBytes) + bodyAllowance
	maxStatusBody   = int64(bodyAllowance) // at, check and state: fixed shapes only
	maxEnrolBody    = jsonBytes(cockpitapi.ApprovalMaxLabelBytes+cockpitapi.ApprovalMaxRPIDBytes) + bodyAllowance
	maxCompleteBody = jsonBytes(b64(cockpitapi.ApprovalMaxClientDataBytes)+b64(cockpitapi.ApprovalMaxCredentialIDBytes)+
		assertionText+b64(cockpitapi.ApprovalMaxPublicKeyBytes)+
		cockpitapi.ApprovalMaxTransports*cockpitapi.ApprovalMaxTransportBytes) + bodyAllowance
)

// capped serves h with the request body capped at max bytes. The cap acts
// where the handler reads its body (readObject, at the body step of the
// route's order of checks): a longer body is 413 there, with the limit in the
// hint, and no byte of it is parsed.
func capped(max int64, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, max)
		}
		h(w, r)
	}
}
