package webpush

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestTheSenderSeamIsReachableOnlyFromNewSender: the seam that can aim the
// sender at another dialer (newSender, newClient, a dialFunc value, the
// guarded dialer itself) is used in the package's production files only on
// the one path NewSender -> newSender -> newClient. So no exported
// constructor, option, field, flag, environment variable or build tag can
// point a production sender at a private address: a new use anywhere else
// fails here. The same walk refuses the other ways to give a sender another
// client: an assignment to a client field, or a Sender literal, outside
// newSender; and an http.Transport, http.Client or net.Dialer made (a
// literal, or new) outside newClient and guardedDialer.
func TestTheSenderSeamIsReachableOnlyFromNewSender(t *testing.T) {
	allowed := map[string]map[string]bool{
		"newSender":     {"NewSender": true, "func newSender": true},
		"newClient":     {"newSender": true, "func newClient": true},
		"dialFunc":      {"newSender": true, "newClient": true, "type dialFunc": true},
		"guardedDialer": {"NewSender": true, "func guardedDialer": true},
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := gotoken.NewFileSet()
	uses := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		if af.Name.Name != "webpush" {
			continue
		}
		imports := importNames(af)
		for _, d := range af.Decls {
			where := ""
			switch d := d.(type) {
			case *ast.FuncDecl:
				where = d.Name.Name
				if d.Recv != nil {
					where = "method " + d.Name.Name
				}
			case *ast.GenDecl:
				if len(d.Specs) == 1 {
					if ts, ok := d.Specs[0].(*ast.TypeSpec); ok {
						where = "type " + ts.Name.Name
					}
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				if what := clientMaker(n, imports); what != "" {
					uses++
					if !clientMakers[what][where] {
						t.Errorf("%s: %s in %q: the sender's client may be made only by newSender, newClient and guardedDialer",
							fset.Position(n.Pos()), what, where)
					}
				}
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				ok2, seam := allowed[id.Name]
				if !seam {
					return true
				}
				uses++
				here := where
				if fd, isFunc := d.(*ast.FuncDecl); isFunc && fd.Name == id {
					here = "func " + id.Name
				}
				if !ok2[here] {
					t.Errorf("%s: %s is used in %q: the sender's seam may be used only on the path NewSender -> newSender -> newClient",
						fset.Position(id.Pos()), id.Name, here)
				}
				return true
			})
		}
	}
	if uses < 11 {
		t.Fatalf("found %d uses of the seam; the guard is not reading the package", uses)
	}
}

// clientMakers says where each way to make or change the sender's client
// is allowed (the where of the walk above).
var clientMakers = map[string]map[string]bool{
	"an assignment to a client field": {},
	"a Sender literal":                {"newSender": true},
	"an http.Transport":               {"newClient": true},
	"an http.Client":                  {"newClient": true},
	"a net.Dialer":                    {"guardedDialer": true},
}

// clientMaker names what n does to the sender's client ("" for nothing):
// an assignment to a field named client, a Sender literal, or an
// http.Transport, http.Client or net.Dialer literal or new(...).
func clientMaker(n ast.Node, imports map[string]string) string {
	typeName := func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.Ident:
			if e.Name == "Sender" {
				return "a Sender literal"
			}
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok {
				switch imports[x.Name] + "." + e.Sel.Name {
				case "net/http.Transport":
					return "an http.Transport"
				case "net/http.Client":
					return "an http.Client"
				case "net.Dialer":
					return "a net.Dialer"
				}
			}
		}
		return ""
	}
	switch n := n.(type) {
	case *ast.AssignStmt:
		for _, l := range n.Lhs {
			if sel, ok := l.(*ast.SelectorExpr); ok && sel.Sel.Name == "client" {
				return "an assignment to a client field"
			}
		}
	case *ast.CompositeLit:
		return typeName(n.Type)
	case *ast.CallExpr:
		if f, ok := n.Fun.(*ast.Ident); ok && f.Name == "new" && len(n.Args) == 1 {
			if what := typeName(n.Args[0]); what != "a Sender literal" {
				return what
			}
			return "a Sender made with new"
		}
	}
	return ""
}

// importNames maps each import's name in the file to its path.
func importNames(af *ast.File) map[string]string {
	out := map[string]string{}
	for _, im := range af.Imports {
		path := strings.Trim(im.Path.Value, `"`)
		name := path[strings.LastIndex(path, "/")+1:]
		if im.Name != nil {
			name = im.Name.Name
		}
		out[name] = path
	}
	return out
}

// localFake is a localNets over a fixed list of interface addresses.
func localFake(addrs []net.Addr, err error) (*localNets, *int) {
	reads := 0
	return &localNets{read: func() ([]net.Addr, error) { reads++; return addrs, err }, refresh: time.Minute,
		now: func() time.Time { return time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC) }}, &reads
}

func ipNet(a netip.Addr, bits int) *net.IPNet {
	return &net.IPNet{IP: net.IP(a.AsSlice()), Mask: net.CIDRMask(bits, a.BitLen())}
}

// TestOwnNetworksAreRefused: an address equal to one of the server's
// interface addresses, or inside an interface's prefix, is refused; the
// next prefix is not. IPv4 is written as octets (the privacy scan).
func TestOwnNetworksAreRefused(t *testing.T) {
	l, _ := localFake([]net.Addr{
		ipNet(a6("2a02:1:2:3::5"), 64),
		ipNet(a4(1, 2, 3, 4), 24),
		&net.IPAddr{IP: net.IP(a6("2a05:9::7").AsSlice())},
		// A 16-byte mask over an IPv4 address, as some systems report it.
		&net.IPNet{IP: net.IP(a4(5, 6, 7, 8).AsSlice()).To16(), Mask: net.CIDRMask(96+16, 128)},
	}, nil)
	for _, c := range []struct {
		a       netip.Addr
		refused bool
	}{
		{a6("2a02:1:2:3::5"), true},      // the interface's own address
		{a6("2a02:1:2:3:ffff::1"), true}, // a host of its network
		{a6("2a02:1:2:4::1"), false},     // the next network
		{a4(1, 2, 3, 4), true},           // the server's own public address
		{a4(1, 2, 3, 200), true},         // its network
		{a6("::ffff:1.2.3.9"), true},     // the same, IPv4-mapped
		{a4(1, 2, 4, 1), false},          // outside it
		{a6("2a05:9::7"), true},          // a single address
		{a6("2a05:9::8"), false},         // its neighbour
		{a4(5, 6, 200, 1), true},         // inside the 16-byte-mask network
		{a4(5, 7, 0, 1), false},          // outside it
		{a6("2a02:1:2:3::5%eth0"), true}, // a zone does not hide it
		{a6("2a01:4f8::1"), false},       // any other public address
		{netip.AddrFrom16(a6("2a02:1:2:3::9").As16()), true},
	} {
		err := l.check(c.a)
		if got := err != nil; got != c.refused {
			t.Errorf("%s: refused = %v (%v), want %v", c.a, got, err, c.refused)
		}
		if err != nil && !errors.Is(err, errAddress) {
			t.Errorf("%s: %v does not wrap the address rule's error", c.a, err)
		}
	}
}

// TestOwnNetworksUnreadableRefusesEveryConnect: when the interfaces cannot
// be read, every address is refused, and the failure is not kept.
func TestOwnNetworksUnreadableRefusesEveryConnect(t *testing.T) {
	l, reads := localFake(nil, errors.New("no interfaces"))
	for _, a := range []netip.Addr{a4(1, 2, 3, 4), a6("2a01:4f8::1")} {
		if err := l.check(a); !errors.Is(err, errAddress) {
			t.Errorf("%s: err = %v, want a refusal", a, err)
		}
	}
	if *reads != 2 {
		t.Errorf("read %d times, want 2: a failed read is not kept", *reads)
	}
}

// TestOwnNetworksAreReadAgainAfterTheRefresh: the list is kept for
// localRefresh, then read again; a clock that went back reads it again.
func TestOwnNetworksAreReadAgainAfterTheRefresh(t *testing.T) {
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	reads := 0
	addrs := []net.Addr{ipNet(a4(1, 2, 3, 4), 24)}
	l := &localNets{read: func() ([]net.Addr, error) { reads++; return addrs, nil }, refresh: localRefresh, now: func() time.Time { return now }}
	_ = l.check(a4(8, 8, 8, 8))
	_ = l.check(a4(8, 8, 8, 8))
	if reads != 1 {
		t.Fatalf("read %d times inside the refresh, want 1", reads)
	}
	addrs = []net.Addr{ipNet(a4(8, 8, 8, 1), 24)} // the server moved
	now = now.Add(localRefresh)
	if err := l.check(a4(8, 8, 8, 8)); err == nil || reads != 2 {
		t.Fatalf("after the refresh: err = %v, reads = %d; want the new network refused", err, reads)
	}
	now = now.Add(-time.Hour)
	_ = l.check(a4(8, 8, 8, 8))
	if reads != 3 {
		t.Fatalf("a clock that went back did not read again (reads = %d)", reads)
	}
	if localRefresh > time.Minute {
		t.Errorf("localRefresh %v is not short", localRefresh)
	}
}

// TestControlRefusesAnOwnNetwork: the dialer's Control applies the check
// to the address actually connected to.
func TestControlRefusesAnOwnNetwork(t *testing.T) {
	old := local
	t.Cleanup(func() { local = old })
	local, _ = localFake([]net.Addr{ipNet(a6("2a02:1:2:3::5"), 64)}, nil)
	if err := controlAddress("tcp6", "[2a02:1:2:3::99]:443", nil); !errors.Is(err, errAddress) {
		t.Errorf("an address of the server's own network: err = %v", err)
	}
	if err := controlAddress("tcp6", "[2a02:1:9::1]:443", nil); err != nil {
		t.Errorf("another public address refused: %v", err)
	}
	local, _ = localFake(nil, errors.New("unreadable"))
	if err := controlAddress("tcp6", "[2a02:1:9::1]:443", nil); !errors.Is(err, errAddress) {
		t.Errorf("interfaces unreadable: err = %v, want a refusal", err)
	}
}

// TestOwnNetworksOfThisHost runs the production list on this host (each
// operating system reports its interfaces its own way): every address it
// reports for an interface is refused.
func TestOwnNetworksOfThisHost(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("this host's interfaces cannot be read: %v", err)
	}
	fresh := &localNets{read: local.read, refresh: localRefresh, now: time.Now}
	n := 0
	for _, a := range addrs {
		p, ok := addrPrefix(a)
		if !ok {
			continue
		}
		n++
		if err := fresh.check(p.Addr()); err == nil {
			t.Errorf("an address of this host's interface (%d bits) is not refused", p.Bits())
		}
	}
	if n == 0 {
		t.Skip("this host reports no interface address")
	}
}

// TestISATAPInterfaceIDsAreRefused: both ISATAP forms, whatever the IPv4
// address inside, also inside a 6to4 address; a near form is not.
func TestISATAPInterfaceIDsAreRefused(t *testing.T) {
	isatap := func(prefix string, u byte, v4 netip.Addr) netip.Addr {
		b := a6(prefix).As16()
		b[8], b[9], b[10], b[11] = u, 0, 0x5e, 0xfe
		copy(b[12:], v4.AsSlice())
		return netip.AddrFrom16(b)
	}
	for _, a := range []netip.Addr{
		isatap("2a01:4f8:1:2::", 0x00, a4(10, 0, 0, 1)),
		isatap("2a01:4f8:1:2::", 0x02, a4(192, 168, 1, 1)),
		isatap("2a01:4f8:1:2::", 0x00, a4(8, 8, 8, 8)),
		isatap("2a01:4f8:1:2::", 0x02, a4(8, 8, 8, 8)),
		isatap("2002:808:808:1::", 0x00, a4(10, 0, 0, 1)),
	} {
		if err := checkAddr(a); !errors.Is(err, errAddress) {
			t.Errorf("%s accepted", a)
		}
	}
	near := a6("2a01:4f8:1:2:0:5eff:808:808")
	if err := checkAddr(near); err != nil {
		t.Errorf("%s (not an ISATAP id) refused: %v", near, err)
	}
	other := a6("2a01:4f8:1:2:100:5efe:808:808")
	if err := checkAddr(other); err != nil {
		t.Errorf("%s (u/l byte 0x01, not one of the two forms) refused: %v", other, err)
	}
}

// TestTokenCacheIsBounded: more than maxTokens push service origins keep at
// most maxTokens tokens, and the newest is among them.
func TestTokenCacheIsBounded(t *testing.T) {
	f := newFixture(t, status(http.StatusCreated))
	for i := range 3 * maxTokens {
		if _, err := f.s.authorization(fmt.Sprintf("https://push%d.example.com", i)); err != nil {
			t.Fatal(err)
		}
		f.clock.add(time.Second)
	}
	f.s.mu.Lock()
	n, newest := len(f.s.tokens), f.s.tokens[fmt.Sprintf("https://push%d.example.com", 3*maxTokens-1)]
	f.s.mu.Unlock()
	if n > maxTokens || newest.authorization == "" {
		t.Fatalf("%d tokens kept (newest kept: %v), want at most %d", n, newest.authorization != "", maxTokens)
	}
	if maxTokens != 64 {
		t.Errorf("maxTokens = %d, want 64", maxTokens)
	}
}

// TestTokenCachePrunesExpiredFirst: on overflow every expired token goes
// first (not just one), and only then the one that expires soonest.
func TestTokenCachePrunesExpiredFirst(t *testing.T) {
	f := newFixture(t, status(http.StatusCreated))
	host := func(i int) string { return fmt.Sprintf("https://push%d.example.com", i) }
	for i := range maxTokens / 2 {
		_, _ = f.s.authorization(host(i))
	}
	f.clock.add(jwtLifetime + time.Minute) // the first half has expired
	for i := maxTokens / 2; i < maxTokens; i++ {
		_, _ = f.s.authorization(host(i))
		f.clock.add(time.Second)
	}
	_, _ = f.s.authorization(host(maxTokens))
	f.s.mu.Lock()
	n := len(f.s.tokens)
	_, kept := f.s.tokens[host(maxTokens/2)]
	f.s.mu.Unlock()
	if n != maxTokens/2+1 || !kept {
		t.Fatalf("%d tokens after the overflow, oldest live kept = %v; want %d: every expired token goes first", n, kept, maxTokens/2+1)
	}
	// Full of live tokens: the one that expires soonest goes.
	for i := maxTokens + 1; len(f.s.tokens) < maxTokens; i++ {
		_, _ = f.s.authorization(host(i))
		f.clock.add(time.Second)
	}
	_, _ = f.s.authorization(host(10 * maxTokens))
	f.s.mu.Lock()
	_, soonest := f.s.tokens[host(maxTokens/2)]
	_, second := f.s.tokens[host(maxTokens/2+1)]
	n = len(f.s.tokens)
	f.s.mu.Unlock()
	if soonest || !second || n != maxTokens {
		t.Fatalf("soonest kept = %v, next kept = %v, %d tokens: want the soonest-expiring one dropped", soonest, second, n)
	}
}

// causeSender is a real sender (newSender, as NewSender builds it) whose
// every connection fails with err, on the test's clock and without waits.
func causeSender(t *testing.T, c *clock, err error, logs *lockedWriter) *Sender {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	s, e := newSender(key, testContact, newLog(logs), func(context.Context, string, string) (net.Conn, error) { return nil, err }, nil)
	if e != nil {
		t.Fatal(e)
	}
	s.now = c.now
	s.wait = func(context.Context, time.Duration) error { return nil }
	return s
}

// TestFailureCausesAreTheSameToEveryCaller (S4): an address refused, a name
// not resolved and a connection that failed are told apart in the server's
// log only. Every field the routes return after each is the same.
func TestFailureCausesAreTheSameToEveryCaller(t *testing.T) {
	causes := []struct {
		word string
		err  error
	}{
		{"address refused", &net.OpError{Op: "dial", Net: "tcp", Err: fmt.Errorf("%w: on a network of this server", errAddress)}},
		{"name not resolved", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "push.example.com", IsNotFound: true}}},
		{"connection failed", &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}},
	}
	var seen []string
	for _, c := range causes {
		logs := &lockedWriter{w: new(bytes.Buffer)}
		e := newLaneEnvWith(t, func(cl *clock) Pusher { return causeSender(t, cl, c.err, logs) })
		b := e.newBrowser()
		put := e.put(b, "")
		e.want(put, http.StatusCreated, "subscribe")
		e.waitSends(1)
		var fields []string
		again := e.put(b, "")
		e.want(again, http.StatusOK, "subscribe again")
		fields = append(fields, again.Body.String())
		list := e.do("POST", RouteDevices, credPerson, "{}")
		e.want(list, http.StatusOK, "devices")
		fields = append(fields, list.Body.String())
		e.clock.add(testEvery)
		test := e.do("POST", RouteSubscription+"/"+e.idOf(put)+TestSuffix, credPerson, "{}")
		e.want(test, http.StatusAccepted, "test")
		fields = append(fields, test.Body.String())
		e.waitSends(1)
		list = e.do("POST", RouteDevices, credPerson, "{}")
		fields = append(fields, list.Body.String())
		all := strings.ReplaceAll(strings.Join(fields, "\n"), e.idOf(put), "<id>")
		seen = append(seen, all)
		if !strings.Contains(all, `"last_failure":"unreachable"`) || strings.Contains(all, `last_status`) {
			t.Fatalf("%s: the routes do not show the failure: %s", c.word, all)
		}
		if text := logText(logs); !strings.Contains(text, `"cause":"`+c.word+`"`) {
			t.Fatalf("%s: the log does not hold the cause, so the case is not what it claims: %s", c.word, text)
		}
		for _, other := range causes {
			if strings.Contains(all, other.word) {
				t.Errorf("%s: a route shows %q", c.word, other.word)
			}
		}
	}
	for i := 1; i < len(seen); i++ {
		if seen[i] != seen[0] {
			t.Errorf("%s and %s read differently:\n%s\n----\n%s", causes[0].word, causes[i].word, seen[0], seen[i])
		}
	}
}

// decodeDevices reads a devices answer.
func decodeDevices(t *testing.T, body []byte) []Device {
	t.Helper()
	var d DevicesResponse
	if err := json.Unmarshal(body, &d); err != nil {
		t.Fatal(err)
	}
	return d.Devices
}
