package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/auth"
)

// logRecord is one record a recLog was given, with its attributes by name.
type logRecord struct {
	level slog.Level
	msg   string
	attrs map[string]any
}

// recLog records every record it is given, attributes included.
type recLog struct {
	mu   sync.Mutex
	recs []logRecord
}

func (l *recLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *recLog) Handle(_ context.Context, r slog.Record) error {
	rec := logRecord{level: r.Level, msg: r.Message, attrs: map[string]any{}}
	r.Attrs(func(a slog.Attr) bool { rec.attrs[a.Key] = a.Value.Any(); return true })
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, rec)
	return nil
}
func (l *recLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *recLog) WithGroup(string) slog.Handler      { return l }

func (l *recLog) at(level slog.Level) []logRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []logRecord
	for _, r := range l.recs {
		if r.level == level {
			out = append(out, r)
		}
	}
	return out
}

func (l *recLog) named(msg string) []logRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []logRecord
	for _, r := range l.recs {
		if r.msg == msg {
			out = append(out, r)
		}
	}
	return out
}

// errVerifier answers every request with err.
type errVerifier struct{ err error }

func (v errVerifier) Verify(*http.Request) (auth.Principal, error) { return auth.Principal{}, v.err }

// serveWith runs one GET /v1/meta through the real chain (request log, panic recovery, router) with a verifier that
// answers err. gone cancels the request's context before the verifier answers, as a browser that abandons the
// request does.
func serveWith(t *testing.T, err error, gone bool) (*httptest.ResponseRecorder, *recLog) {
	t.Helper()
	var l recLog
	log := slog.New(&l)
	rt := NewRouter(errVerifier{err}, log)
	rt.HandleFunc("GET /v1/meta", auth.Optional, ok)
	h := Chain(rt, ChainOptions{Logger: log})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if gone {
		cancel()
	}
	r := httptest.NewRequest("GET", "/v1/meta", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w, &l
}

// TestARequestTheClientAbandonedIsNotAServerError: when the client cancels a request while its credential is being
// looked up (a browser abandoning /v1/meta as the server restarts), the lookup fails with "context canceled". That
// is not a server failure: no ERROR record, no 500, and the request line is not one an operator reads as a server
// error (debug, marked client_gone).
func TestARequestTheClientAbandonedIsNotAServerError(t *testing.T) {
	lookup := fmt.Errorf("session lookup: %w", context.Canceled) // what internal/session/sessions.go returns
	w, l := serveWith(t, lookup, true)
	if w.Code == http.StatusInternalServerError {
		t.Fatalf("status %d: a cancelled request is counted as a server error", w.Code)
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want the 503 an ended request gets (WriteDatabaseError)", w.Code)
	}
	if errs := l.at(slog.LevelError); len(errs) != 0 {
		t.Fatalf("logged at ERROR: %+v", errs)
	}
	if infos := l.at(slog.LevelInfo); len(infos) != 0 {
		t.Fatalf("logged at INFO, the default level an operator reads: %+v", infos)
	}
	req := l.named("request")
	if len(req) != 1 || req[0].attrs["client_gone"] != true || req[0].level != slog.LevelDebug {
		t.Fatalf("request line %+v, want one debug line marked client_gone", req)
	}
}

// TestARealLookupFailureStillLogsAtErrorAndAnswers500: only a request whose own context ended is let off. A failure
// that has nothing to do with the client, and a "context canceled" that surfaced while the client was still there,
// stay what they were: an ERROR record, a 500, and a request line at info with no client_gone mark.
func TestARealLookupFailureStillLogsAtErrorAndAnswers500(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		gone bool
	}{
		"the store failed, client still there":     {errors.New("session lookup: disk I/O error"), false},
		"the store failed, client gone as well":    {errors.New("session lookup: disk I/O error"), true},
		"canceled inside the server, client there": {fmt.Errorf("session lookup: %w", context.Canceled), false},
	} {
		t.Run(name, func(t *testing.T) {
			w, l := serveWith(t, tc.err, tc.gone)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status %d, want 500", w.Code)
			}
			errs := l.at(slog.LevelError)
			if len(errs) != 1 || errs[0].msg != "credential verification failed" {
				t.Fatalf("ERROR records %+v, want one \"credential verification failed\"", errs)
			}
			req := l.named("request")
			if len(req) != 1 || req[0].attrs["status"] != int64(500) {
				t.Fatalf("request line %+v, want one with status 500", req)
			}
			if tc.gone {
				return // a 5xx to a client that had left is logged at debug, whatever caused it
			}
			if req[0].level != slog.LevelInfo || req[0].attrs["client_gone"] != nil {
				t.Fatalf("request line %+v, want info with no client_gone mark", req[0])
			}
		})
	}
}

// TestClientGoneNeedsTheRequestsOwnContextToHaveEnded: ClientGone is true only for an error that wraps
// context.Canceled while the request's context is cancelled.
func TestClientGoneNeedsTheRequestsOwnContextToHaveEnded(t *testing.T) {
	live := httptest.NewRequest("GET", "/", nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	gone := httptest.NewRequest("GET", "/", nil).WithContext(ctx)
	timed, stop := context.WithTimeout(context.Background(), 0)
	defer stop()
	late := httptest.NewRequest("GET", "/", nil).WithContext(timed)
	for name, tc := range map[string]struct {
		r    *http.Request
		err  error
		want bool
	}{
		"cancelled, wrapped":         {gone, fmt.Errorf("session lookup: %w", context.Canceled), true},
		"cancelled, bare":            {gone, context.Canceled, true},
		"context live":               {live, context.Canceled, false},
		"another error, gone":        {gone, errors.New("disk"), false},
		"deadline is not the client": {late, context.DeadlineExceeded, false},
		"no error":                   {gone, nil, false},
	} {
		if got := ClientGone(tc.r, tc.err); got != tc.want {
			t.Errorf("%s: ClientGone = %v, want %v", name, got, tc.want)
		}
	}
}
