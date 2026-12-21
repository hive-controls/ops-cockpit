package webpush

import (
	"encoding/json"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// The kinds of a push.
const (
	KindApproval = "approval"
	KindTest     = "test"
)

// MaxPayloadMachineID is the most characters of a machine id a payload
// carries. A longer id is cut to this length and the payload says so with
// "mid_cut": true.
const MaxPayloadMachineID = 40

// maxMessageN is the highest message number a payload carries: the largest
// integer a browser's JSON reads exactly (2^53 - 1). A subscription that has
// reached it gets no more messages.
const maxMessageN = 1<<53 - 1

// payload is the JSON the device's service worker reads. It carries data
// only, never text the server chose: the worker writes the notification from
// fixed strings. Its fields, in this order:
//
//	v        1
//	kind     "approval" or "test"
//	rid      the request id (approval only)
//	exp      when the request stops waiting, RFC 3339 UTC to the second (approval only)
//	sid      the subscription id
//	n        the message's number for this subscription
//	ack      the delivery receipt (receipt in key.go)
//	mid      the machine id, at most MaxPayloadMachineID characters (approval only)
//	mid_cut  true when mid was cut (absent otherwise)
//
// Nothing else of the request is in it: no command, repository, folder,
// harness, approval code or label. The machine id is the one value of the
// request it carries (the owner's choice), and the machine chose it, so it is
// treated as untrusted text: it must pass auth.ValidMachineID (1 to 128 of
// A-Z a-z 0-9 . _ : @ + ~ -, the rule the upload was already held to), or it
// is left out, and it is cut to MaxPayloadMachineID characters. The longest
// payload is well under the 255 octets a message may hold (the payload test
// builds it).
type payload struct {
	V      int    `json:"v"`
	Kind   string `json:"kind"`
	RID    string `json:"rid,omitempty"`
	Exp    string `json:"exp,omitempty"`
	SID    string `json:"sid"`
	N      int64  `json:"n"`
	Ack    string `json:"ack"`
	MID    string `json:"mid,omitempty"`
	MIDCut bool   `json:"mid_cut,omitempty"`
}

// expStamp formats a payload's exp: UTC, whole seconds.
func expStamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }

// buildPayload is the payload of notice nt as message n to subscription sid.
func buildPayload(ackKey []byte, nt notice, sid string, n int64) ([]byte, error) {
	p := payload{V: 1, Kind: nt.kind, SID: sid, N: n, Ack: receipt(ackKey, sid, n)}
	if nt.kind == KindApproval {
		p.RID, p.Exp = nt.requestID, expStamp(nt.lifeEnd)
		if auth.ValidMachineID(nt.machineID) {
			p.MID = nt.machineID
			if len(p.MID) > MaxPayloadMachineID {
				p.MID, p.MIDCut = p.MID[:MaxPayloadMachineID], true
			}
		}
	}
	return json.Marshal(p)
}
