package approvals

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// caps names each route's body cap, as approvals.go names it.
var caps = map[string]int64{
	"maxUploadBody": maxUploadBody, "maxApproveBody": maxApproveBody, "maxDenyBody": maxDenyBody,
	"maxStatusBody": maxStatusBody, "maxEnrolBody": maxEnrolBody, "maxCompleteBody": maxCompleteBody,
}

// TestBodyCapsAreStatedNextToTheirRoutes: every route with a body is
// registered through capped, and the number its comment states is the cap
// the constants give, so the comment cannot drift from the code.
func TestBodyCapsAreStatedNextToTheirRoutes(t *testing.T) {
	src, err := os.ReadFile("approvals.go")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`rt\.HandleFunc\("POST "[^\n]*capped\((\w+), [^\n]*// body cap: (\w+) = (\d+) bytes`)
	found := map[string]bool{}
	for _, m := range line.FindAllStringSubmatch(string(src), -1) {
		name, stated := m[1], m[3]
		if m[2] != name {
			t.Errorf("the route capped by %s states the cap of %s", name, m[2])
		}
		v, ok := caps[name]
		if !ok {
			t.Errorf("%s is not a known cap", name)
			continue
		}
		if n, _ := strconv.ParseInt(stated, 10, 64); n != v {
			t.Errorf("%s: the comment says %s bytes, the constants give %d", name, stated, v)
		}
		found[name] = true
	}
	if posts := strings.Count(string(src), `rt.HandleFunc("POST "`); posts != len(caps) || len(found) != len(caps) {
		t.Errorf("%d POST routes, %d with a stated cap; want %d of each", posts, len(found), len(caps))
	}
	for name, v := range caps {
		if v >= cockpitapi.MaxRequestBytes {
			t.Errorf("%s = %d is not below the chain's cap", name, v)
		}
	}
}

// worstJSON writes v (a JSON document) in its longest form without white
// space: every character of every key and string as a \u escape.
func worstJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	var write func(x any)
	str := func(s string) {
		b.WriteByte('"')
		for _, r := range s {
			if r > 0xFFFF {
				t.Fatalf("worstJSON: %q is outside the BMP", r)
			}
			fmt.Fprintf(&b, `\u%04x`, r)
		}
		b.WriteByte('"')
	}
	write = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			b.WriteByte('{')
			for i, k := range keys {
				if i > 0 {
					b.WriteByte(',')
				}
				str(k)
				b.WriteByte(':')
				write(x[k])
			}
			b.WriteByte('}')
		case []any:
			b.WriteByte('[')
			for i, e := range x {
				if i > 0 {
					b.WriteByte(',')
				}
				write(e)
			}
			b.WriteByte(']')
		case string:
			str(x)
		default:
			enc, _ := json.Marshal(x)
			b.Write(enc)
		}
	}
	write(doc)
	return b.Bytes()
}

// padTo pads body with trailing spaces (valid JSON white space) to n bytes.
func padTo(t *testing.T, body []byte, n int64) string {
	t.Helper()
	if int64(len(body)) > n {
		t.Fatalf("the body is %d bytes, over %d already", len(body), n)
	}
	return string(body) + strings.Repeat(" ", int(n)-len(body))
}

// longest is the longest machine id (auth.MachineIDRule) and its token.
var longest = strings.Repeat("a", 128)

func longestTime(t time.Time) string { return t.Format("2006-01-02T15:04:05.000000000Z") }

// longestUpload has every field at its limit, its times at nanosecond
// precision and the longest machine id.
func (e *env) longestUpload() cockpitapi.ApprovalUpload {
	up := e.upload(longest, 10*time.Minute)
	now := e.clock.Now()
	up.CreatedAt, up.ExpiresAt = longestTime(now), longestTime(now.Add(10*time.Minute))
	up.CommandText = strings.Repeat("<", cockpitapi.ApprovalMaxCommandBytes) // "<" is what an encoder escapes
	up.Folder = strings.Repeat("f", cockpitapi.ApprovalMaxFolderBytes)
	up.RepoName = strings.Repeat("r", cockpitapi.ApprovalMaxRepoNameBytes)
	up.Harness = strings.Repeat("h", cockpitapi.ApprovalMaxHarnessBytes)
	up.Rules = nil
	for i := 0; i < cockpitapi.ApprovalMaxRules; i++ {
		up.Rules = append(up.Rules, cockpitapi.ApprovalRule{RuleID: strings.Repeat(strconv.Itoa(i), cockpitapi.ApprovalMaxRuleIDBytes),
			Words: strings.Repeat("&", cockpitapi.ApprovalMaxRuleWordsBytes)})
	}
	up.RPID = strings.Repeat("a", cockpitapi.ApprovalMaxRPIDBytes)
	up.CredentialIDs = nil
	for i := 0; i < cockpitapi.ApprovalMaxCredentialIDs; i++ {
		up.CredentialIDs = append(up.CredentialIDs, randB64(e.t, cockpitapi.ApprovalMaxCredentialIDBytes))
	}
	return up
}

func (e *env) longestAssertion() cockpitapi.ApprovalAssertion {
	return cockpitapi.ApprovalAssertion{
		AuthenticatorData: randB64(e.t, cockpitapi.ApprovalMaxAuthenticatorDataBytes),
		ClientDataJSON:    randB64(e.t, cockpitapi.ApprovalMaxClientDataBytes),
		CredentialID:      randB64(e.t, cockpitapi.ApprovalMaxCredentialIDBytes),
		Signature:         randB64(e.t, cockpitapi.ApprovalMaxSignatureBytes),
		UserHandle:        randB64(e.t, cockpitapi.ApprovalMaxUserHandleBytes),
	}
}

func (e *env) longestIntent() cockpitapi.EnrolmentIntent {
	in := e.intent(longest, 5*time.Minute)
	now := e.clock.Now()
	in.CreatedAt, in.ExpiresAt = longestTime(now), longestTime(now.Add(5*time.Minute))
	in.Label = strings.Repeat(">", cockpitapi.ApprovalMaxLabelBytes)
	in.RPID = strings.Repeat("a", cockpitapi.ApprovalMaxRPIDBytes)
	return in
}

func (e *env) longestCompletion() cockpitapi.EnrolmentCompletion {
	c := cockpitapi.EnrolmentCompletion{
		ClientDataJSON: randB64(e.t, cockpitapi.ApprovalMaxClientDataBytes),
		CredentialID:   randB64(e.t, cockpitapi.ApprovalMaxCredentialIDBytes),
		Proof:          e.longestAssertion(),
		PublicKeyAlg:   cockpitapi.ApprovalAlgRS256,
		PublicKeySPKI:  randB64(e.t, cockpitapi.ApprovalMaxPublicKeyBytes),
	}
	for i := 0; i < cockpitapi.ApprovalMaxTransports; i++ {
		c.Transports = append(c.Transports, strings.Repeat("t", cockpitapi.ApprovalMaxTransportBytes))
	}
	return c
}

// TestBodyCapsTakeTheLongestValidBodyAndRefuseOneByteMore: for each route,
// the longest valid body (every field at its limit, the longest machine id,
// nanosecond times, every character a \u escape) fits under the cap and is
// served; a body of exactly the cap is read; one byte more is 413 with the
// limit in the hint, and nothing is stored.
func TestBodyCapsTakeTheLongestValidBodyAndRefuseOneByteMore(t *testing.T) {
	e := newEnv(t)
	tok := "mach:" + longest
	upload := func() cockpitapi.ApprovalUpload {
		up := e.longestUpload()
		e.want(e.do("POST", cockpitapi.RouteApprovals, tok, string(worstJSON(t, up))), http.StatusCreated, "the longest upload")
		return up
	}
	intent := func() cockpitapi.EnrolmentIntent {
		in := e.longestIntent()
		e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tok, string(worstJSON(t, in))), http.StatusCreated, "the longest intent")
		return in
	}
	for _, c := range []struct {
		name, cred string
		max        int64
		// path is the route for a fresh resource and body its longest valid
		// body, which the route serves with ok.
		path func() string
		body func() any
		ok   int
	}{
		{"upload", tok, maxUploadBody, func() string { return cockpitapi.RouteApprovals },
			func() any { return e.longestUpload() }, http.StatusCreated},
		{"approve", person, maxApproveBody, func() string { return path(upload().RequestID, cockpitapi.ApprovalsApproveSuffix) },
			func() any { return e.longestAssertion() }, http.StatusOK},
		{"deny", person, maxDenyBody, func() string { return path(upload().RequestID, cockpitapi.ApprovalsDenySuffix) },
			func() any {
				return cockpitapi.ApprovalDenyRequest{Reason: strings.Repeat("\x01", cockpitapi.ApprovalMaxReasonBytes)}
			}, http.StatusOK},
		{"status", tok, maxStatusBody, func() string {
			id := upload().RequestID
			e.want(e.do("POST", path(id, cockpitapi.ApprovalsDenySuffix), person, `{}`), http.StatusOK, "deny")
			return path(id, cockpitapi.ApprovalsStatusSuffix)
		}, func() any {
			return cockpitapi.ApprovalStatus{At: longestTime(e.clock.Now()), State: cockpitapi.ApprovalStateDenied}
		}, http.StatusNoContent},
		{"enrol", tok, maxEnrolBody, func() string { return cockpitapi.RouteApprovalEnrolments },
			func() any { return e.longestIntent() }, http.StatusCreated},
		{"complete", person, maxCompleteBody, func() string {
			return enrolPath(intent().EnrolmentID, cockpitapi.EnrolmentsCompleteSuffix)
		}, func() any { return e.longestCompletion() }, http.StatusOK},
	} {
		t.Run(c.name, func(t *testing.T) {
			worst := worstJSON(t, c.body())
			if int64(len(worst)) > c.max {
				t.Fatalf("the longest valid body is %d bytes, over the cap of %d", len(worst), c.max)
			}
			t.Logf("the longest valid body is %d bytes; the cap is %d", len(worst), c.max)
			p := c.path()
			before := e.snapshot()
			w := e.do("POST", p, c.cred, padTo(t, worstJSON(t, c.body()), c.max+1))
			if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), strconv.FormatInt(c.max, 10)) {
				t.Fatalf("a body one byte over the cap: %d %s, want 413 naming %d", w.Code, w.Body.String(), c.max)
			}
			if e.snapshot() != before {
				t.Fatal("a refused body changed the store")
			}
			e.want(e.do("POST", p, c.cred, padTo(t, worst, c.max)), c.ok, "the longest valid body, padded to exactly the cap")
		})
		if c.name == "enrol" {
			e.clock.now = e.clock.now.Add(11 * time.Minute) // the open enrolment ends; complete makes its own
		}
	}
}

// snapshot is every row of the lane's tables, in order.
func (e *env) snapshot() string {
	e.t.Helper()
	var b strings.Builder
	for _, tbl := range []string{"approvals_requests", "approvals_statuses", "approvals_enrolments"} {
		rows, err := e.db.QueryContext(e.t.Context(), "SELECT * FROM "+tbl+" ORDER BY 1, 2")
		if err != nil {
			e.t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				e.t.Fatal(err)
			}
			fmt.Fprintf(&b, "%s %v\n", tbl, vals)
		}
		if err := rows.Close(); err != nil {
			e.t.Fatal(err)
		}
	}
	return b.String()
}

// stringLeaves returns the path of every string in a JSON document, in a
// fixed order, each as the keys and indexes leading to it.
func stringLeaves(doc any, at []any, out *[][]any) {
	switch x := doc.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			stringLeaves(x[k], append(append([]any(nil), at...), k), out)
		}
	case []any:
		for i, v := range x {
			stringLeaves(v, append(append([]any(nil), at...), i), out)
		}
	case string:
		*out = append(*out, at)
	}
}

func setLeaf(doc any, at []any, v string) {
	for i, step := range at {
		last := i == len(at)-1
		switch s := step.(type) {
		case string:
			m := doc.(map[string]any)
			if last {
				m[s] = v
				return
			}
			doc = m[s]
		case int:
			a := doc.([]any)
			if last {
				a[s] = v
				return
			}
			doc = a[s]
		}
	}
}

// TestEveryTextFieldRefusesTextThatIsNotUTF8: one row per string field of
// every approvals body (found by walking the body, so a new field gets its
// row without a change here): the field holding a byte that is not UTF-8,
// or a \u escape of half a surrogate pair (which a decoder would store as
// U+FFFD), is 400 and stores nothing. The contract: stored as sent, and a
// field that breaks its rule is 400 with nothing stored. Only reason may hold
// non-ASCII text at all; for it these rows are the whole defence.
func TestEveryTextFieldRefusesTextThatIsNotUTF8(t *testing.T) {
	e := newEnv(t)
	pending := e.upload("m1", 10*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, pending), http.StatusCreated, "a pending request")
	denied := e.upload("m1", 10*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovals, tokM1, denied), http.StatusCreated, "a request to deny")
	e.want(e.do("POST", path(denied.RequestID, cockpitapi.ApprovalsDenySuffix), person, `{}`), http.StatusOK, "deny")
	open := e.intent("m1", 5*time.Minute)
	e.want(e.do("POST", cockpitapi.RouteApprovalEnrolments, tokM1, open), http.StatusCreated, "an open enrolment")
	c := e.completion()
	c.Transports = []string{"usb", "internal"}
	assertion := e.assertion()
	routes := []struct {
		name, path, cred string
		body             any
	}{
		{"upload", cockpitapi.RouteApprovals, tokM1, e.upload("m1", 10*time.Minute)},
		{"approve", path(pending.RequestID, cockpitapi.ApprovalsApproveSuffix), person, assertion},
		{"deny", path(pending.RequestID, cockpitapi.ApprovalsDenySuffix), person, cockpitapi.ApprovalDenyRequest{Reason: "no"}},
		{"status", path(denied.RequestID, cockpitapi.ApprovalsStatusSuffix), tokM1,
			cockpitapi.ApprovalStatus{At: e.clock.Now().Format(time.RFC3339), State: cockpitapi.ApprovalStateRejected, Check: "V5"}},
		{"enrol", cockpitapi.RouteApprovalEnrolments, tokM1, e.intent("m1", 5*time.Minute)},
		{"complete", enrolPath(open.EnrolmentID, cockpitapi.EnrolmentsCompleteSuffix), person, c},
	}
	rows := 0
	for _, r := range routes {
		raw, _ := json.Marshal(r.body)
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		var leaves [][]any
		stringLeaves(doc, nil, &leaves)
		if len(leaves) == 0 {
			t.Fatalf("%s: no string field", r.name)
		}
		for _, at := range leaves {
			for _, bad := range []struct{ name, json string }{
				{"a byte that is not UTF-8", "\"ok\xffok\""},
				{"half a surrogate pair", `"ok\ud800ok"`},
				{"a low half alone", `"ok\udc00ok"`},
			} {
				var again any
				_ = json.Unmarshal(raw, &again)
				setLeaf(again, at, "MARKER-ZQ")
				b, _ := json.Marshal(again)
				body := strings.Replace(string(b), `"MARKER-ZQ"`, bad.json, 1)
				before := e.snapshot()
				w := e.do("POST", r.path, r.cred, body)
				if w.Code != http.StatusBadRequest {
					t.Errorf("%s %v with %s: %d %s, want 400", r.name, at, bad.name, w.Code, w.Body.String())
				}
				if e.snapshot() != before {
					t.Errorf("%s %v with %s: the store changed", r.name, at, bad.name)
				}
				rows++
			}
		}
	}
	// A whole pair and a literal U+FFFD are valid UTF-8 and stored as sent.
	w := e.do("POST", path(pending.RequestID, cockpitapi.ApprovalsDenySuffix), person, `{"reason":"pair 😀, sent �"}`)
	e.want(w, http.StatusOK, "a reason with a whole surrogate pair and a U+FFFD")
	if got := decode[cockpitapi.Approval](t, w).Reason; got != "pair \U0001F600, sent �" {
		t.Errorf("the reason is stored as %q", got)
	}
	t.Logf("%d rows", rows)
}

func TestLoneSurrogate(t *testing.T) {
	for _, c := range []struct {
		raw  string
		want bool
	}{
		{`{"a":"plain"}`, false},
		{`{"a":"😀"}`, false},
		{`{"a":"\\ud800"}`, false}, // an escaped backslash, then text
		{`{"a":"\"\ud800"}`, true},
		{`{"a":"\ud800"}`, true},
		{`{"a":"\ud800A"}`, true},
		{`{"a":"\udc00"}`, true},
		{`{"a":"x\ud83d"}`, true},
		{`{"a":"é😀A"}`, false},
	} {
		if got := loneSurrogate([]byte(c.raw)); got != c.want {
			t.Errorf("loneSurrogate(%s) = %v, want %v", c.raw, got, c.want)
		}
	}
}
