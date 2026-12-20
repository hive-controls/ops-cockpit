package rooms

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/store/storetest"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

func randSecret(t testing.TB) string {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// clock is an injectable time source.
type clock struct {
	mu   sync.Mutex
	now  time.Time
	live bool // follow the wall clock (for a test whose clients use it)
}

func newClock() *clock { return &clock{now: time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.live {
		return time.Now().UTC()
	}
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// wakes records the wake events the lane publishes.
type wakes struct {
	mu     sync.Mutex
	events []string // "type:id"
}

func (w *wakes) Publish(eventType, id string) {
	w.mu.Lock()
	w.events = append(w.events, eventType+":"+id)
	w.mu.Unlock()
}

// take returns and clears the recorded events.
func (w *wakes) take() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := w.events
	w.events = nil
	return out
}

const testOrigin = "http://127.0.0.1:8740"

type creds struct{ login, read, mach, admin string }

// env is one test server: the real router, middleware chain and verifier chain
// (static tier tokens, per-machine tokens, human sessions), the sessions lane for
// the credentials, and the rooms lane under test.
type env struct {
	t      *testing.T
	dir    string
	creds  creds
	db     *store.DB
	clock  *clock
	wakes  *wakes
	sess   *session.Service
	srv    *server.Server
	h      http.Handler
	tokA   string // per-machine token bound to machine-a
	tokB   string // per-machine token bound to machine-b
	toks   *session.Tokens
	listen string
	opts   []option
	up     bool
	n      atomic.Int64
	logs   logBuf // everything the server logged, at every level
	person string // asPerson's session cookie, signed in once (sign-in is rate limited)
}

// logBuf is a log sink that many requests may write at once.
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newEnv(t *testing.T, opts ...option) *env { return newEnvAt(t, "127.0.0.1:8740", opts...) }

// newEnvAt is newEnv for a server that is bound to listen (port 0: any port, for
// a test that serves the handler over a real listener).
func newEnvAt(t *testing.T, listen string, opts ...option) *env {
	t.Helper()
	e := &env{t: t, wakes: &wakes{}, clock: newClock(), dir: t.TempDir(), opts: opts, listen: listen}
	e.creds = creds{login: randSecret(t), read: randSecret(t), mach: randSecret(t), admin: randSecret(t)}
	e.start()
	t.Cleanup(e.stop)
	for _, m := range []struct {
		machine string
		into    *string
	}{{"machine-a", &e.tokA}, {"machine-b", &e.tokB}} {
		_, tok := e.issue(m.machine)
		*m.into = tok
	}
	return e
}

// issue makes a per-machine token and returns its id and secret.
func (e *env) issue(machine string) (id, token string) {
	e.t.Helper()
	rec, tok, err := e.toks.Issue(context.Background(), machine)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec.ID, tok
}

// start opens the database in e.dir and serves the lanes over it; stop closes
// them, and restart is a server restart over the same database.
func (e *env) start() {
	e.t.Helper()
	cfg := config.Config{
		Listen: e.listen, DataDir: e.dir, Mode: cockpitapi.MetaModeFleet,
		LoginSecret: config.Secret(e.creds.login), PublicOrigin: testOrigin,
		Sources:            map[string]string{"LOGIN_SECRET": config.SourceEnvironment},
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
	}
	e.sess = session.New(cfg)
	e.db = storetest.Open(e.t, e.dir, store.MigrationSet{Owner: "session", FS: e.sess.Feature().Migrations}, store.MigrationSet{Owner: "rooms", FS: migrationsFS()})
	if err := e.sess.Open(e.db); err != nil {
		e.t.Fatal(err)
	}
	static, err := auth.NewStaticTokens(e.creds.read, e.creds.mach, e.creds.admin)
	if err != nil {
		e.t.Fatal(err)
	}
	vs := e.sess.Verifiers()
	srv, err := server.New(server.Options{
		Deps: feature.Deps{DB: e.db, Verifier: append(auth.Chain{static}, vs...), Config: cfg,
			Logger: slog.New(slog.NewTextHandler(&e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})), Publisher: e.wakes, Keys: e.sess},
		Features: []feature.Feature{e.sess.Feature(), newFeature(e.clock.Now, e.opts...)},
		Version:  "test",
	})
	if err != nil {
		e.t.Fatal(err)
	}
	e.srv, e.h, e.toks, e.up = srv, srv.Handler(), vs[0].(*session.Tokens), true
}

func (e *env) stop() {
	if !e.up {
		return
	}
	e.up = false
	e.srv.Close()
	e.sess.Close()
	_ = e.db.Close()
}

func (e *env) restart() {
	e.t.Helper()
	e.stop()
	e.start()
}

// uniq returns a fresh name for this test.
func (e *env) uniq(prefix string) string { return fmt.Sprintf("%s-%d", prefix, e.n.Add(1)) }

// call is one request.
type call struct {
	method, path string
	body         any // string and []byte are sent as they are, anything else as JSON
	bearer       string
	cookie       string
	origin       string
}

func (e *env) do(c call) *httptest.ResponseRecorder {
	e.t.Helper()
	var rd io.Reader
	switch b := c.body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(c.method, c.path, rd)
	r.Host = "127.0.0.1:8740"
	if c.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.cookie != "" {
		r.Header.Set("Cookie", session.CookieName(testOrigin)+"="+c.cookie)
	}
	if c.origin != "" {
		r.Header.Set("Origin", c.origin)
	}
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	// Every answer of the lane, a refusal or not, is never cached: rooms
	// answers carry transcripts and invite codes.
	if strings.HasPrefix(c.path, "/v1/rooms") && w.Header().Get("Cache-Control") != "no-store" {
		e.t.Errorf("%s %s answered %d without Cache-Control: no-store (%q)", c.method, c.path, w.Code, w.Header().Get("Cache-Control"))
	}
	return w
}

func (e *env) humanCookie() string {
	e.t.Helper()
	w := e.do(call{method: "POST", path: cockpitapi.RouteSession, body: map[string]string{"login_secret": e.creds.login}, origin: testOrigin})
	if w.Code != http.StatusNoContent {
		e.t.Fatalf("sign-in: %d %s", w.Code, w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == session.CookieName(testOrigin) {
			return c.Value
		}
	}
	e.t.Fatal("no session cookie")
	return ""
}

func (e *env) post(bearer, path string, body any) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(call{method: "POST", path: path, body: body, bearer: bearer})
}

func (e *env) get(bearer, path string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(call{method: "GET", path: path, bearer: bearer})
}

func mustStatus(t testing.TB, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d; body %s", w.Code, want, w.Body.String())
	}
}

// decode reads a 2xx reply into v.
func decode[T any](t testing.TB, w *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if w.Code < 200 || w.Code > 299 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return v
}

// errorBody decodes a non-2xx reply, requiring the contract's error shape.
func errorBody(t testing.TB, w *httptest.ResponseRecorder) cockpitapi.ErrorBody {
	t.Helper()
	var b cockpitapi.ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &b); err != nil || b.Error == "" {
		t.Fatalf("status %d body %q is not a cockpitapi.ErrorBody", w.Code, w.Body.String())
	}
	return b
}

// refused requires status want and an ErrorBody.
func refused(t testing.TB, w *httptest.ResponseRecorder, want int) cockpitapi.ErrorBody {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status %d, want %d; body %s", w.Code, want, w.Body.String())
	}
	return errorBody(t, w)
}

// ---- domain helpers --------------------------------------------------------

// takeReq is a take of a fresh session of machine-a.
func (e *env) takeReq(wake string) cockpitapi.TakeSeatRequest {
	n := e.uniq("s")
	req := cockpitapi.TakeSeatRequest{Repo: "repo-" + n, MachineID: "machine-a", Runtime: "test", SessionID: "sess-" + n, WakeKind: wake}
	if wake == cockpitapi.WakeKindT3 {
		req.WakeAddress = "thread-" + n
	}
	return req
}

// seat takes a fresh seat of the given wake kind for machine-a (token tokA) and
// returns its handle.
func (e *env) seat(wake string) string {
	e.t.Helper()
	return e.seatOn(e.tokA, "machine-a", wake)
}

func (e *env) seatOn(bearer, machine, wake string) string {
	e.t.Helper()
	req := e.takeReq(wake)
	req.MachineID = machine
	w := e.post(bearer, cockpitapi.RouteRoomsSeatsTake, req)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.TakeSeatResponse](e.t, w).Seat.Handle
}

func (e *env) owner(action string, req cockpitapi.RoomOwnerRequest) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(e.creds.admin, cockpitapi.RouteRoomsOwner+"/"+action, req)
}

// room makes a room (admin) with the members and returns its id.
func (e *env) room(members ...string) string {
	e.t.Helper()
	w := e.owner(cockpitapi.RoomOwnerCreate, cockpitapi.RoomOwnerRequest{Name: e.uniq("room") + " room", Members: members})
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RoomOwnerResponse](e.t, w).Room
}

// say sends an owner message and returns its seq.
func (e *env) say(room, text string) int {
	e.t.Helper()
	w := e.owner(cockpitapi.RoomOwnerSend, cockpitapi.RoomOwnerRequest{Room: room, Text: text, ID: e.uniq("say")})
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RoomOwnerResponse](e.t, w).Seq
}

func target(room, seat string) cockpitapi.RoomTarget {
	return cockpitapi.RoomTarget{Room: room, Seat: seat}
}

// postAs posts as the seat with machine-a's token.
func (e *env) postAs(seat, room, text string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.post(e.tokA, cockpitapi.RouteRoomsPost, cockpitapi.PostRoomRequest{RoomTarget: target(room, seat), ID: e.uniq("p"), Text: text, Doing: "testing"})
}

func (e *env) postOK(seat, room, text string) cockpitapi.PostRoomResponse {
	e.t.Helper()
	w := e.postAs(seat, room, text)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.PostRoomResponse](e.t, w)
}

// readAs is the seat's own read (moves its cursor).
func (e *env) readAs(seat, room string) cockpitapi.ReadRoomResponse {
	e.t.Helper()
	w := e.post(e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, seat)})
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.ReadRoomResponse](e.t, w)
}

func (e *env) detail(room string) cockpitapi.RoomDetailResponse {
	e.t.Helper()
	w := e.get(e.creds.read, cockpitapi.RouteRooms+"/"+room)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RoomDetailResponse](e.t, w)
}

func (e *env) transcript(room, query string) cockpitapi.RoomMessagesResponse {
	e.t.Helper()
	w := e.get(e.creds.read, cockpitapi.RouteRooms+"/"+room+cockpitapi.RoomsMessagesSuffix+query)
	mustStatus(e.t, w, http.StatusOK)
	return decode[cockpitapi.RoomMessagesResponse](e.t, w)
}

// texts is the body of each message.
func texts(ms []cockpitapi.RoomMessageRecord) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Body)
	}
	return out
}

// memberOf returns the seat's entry in a room's detail.
func memberOf(d cockpitapi.RoomDetailResponse, seat string) (cockpitapi.SeatInfo, bool) {
	for _, m := range d.Members {
		if m.Handle == seat {
			return m, true
		}
	}
	return cockpitapi.SeatInfo{}, false
}

// turnsOf returns the turns of a room's detail for one seat.
func turnsOf(d cockpitapi.RoomDetailResponse, seat string) []cockpitapi.RoomTurn {
	var out []cockpitapi.RoomTurn
	for _, t := range d.Turns {
		if t.Seat == seat {
			out = append(out, t)
		}
	}
	return out
}

// sql runs a statement on the database, bypassing the lane (a test sets up state
// the routes of this slice cannot: a muted seat, a paused room).
func (e *env) sql(q string, args ...any) {
	e.t.Helper()
	if _, err := e.db.Unguarded().Exec(q, args...); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", q, err)
	}
	return n
}

// dump is every row of every rooms table, as text: two dumps are equal when the
// lane has written nothing between them.
func (e *env) dump() string {
	e.t.Helper()
	tables := []string{"rooms_seats", "rooms_rooms", "rooms_members", "rooms_messages", "rooms_asks", "rooms_turns",
		"rooms_relays", "rooms_requests", "rooms_pins", "rooms_reactions", "rooms_invites"}
	var b strings.Builder
	for _, tbl := range tables {
		rows, err := e.db.Query(`SELECT * FROM ` + tbl)
		if err != nil {
			e.t.Fatal(err)
		}
		cols, _ := rows.Columns()
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				e.t.Fatal(err)
			}
			lines = append(lines, fmt.Sprint(vals...))
		}
		_ = rows.Close()
		sort.Strings(lines)
		fmt.Fprintf(&b, "%s\n%s\n", tbl, strings.Join(lines, "\n"))
	}
	return b.String()
}
