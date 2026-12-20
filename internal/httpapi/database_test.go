package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

type codedError struct{ code int }

func (e codedError) Error() string { return "sqlite result" }
func (e codedError) Code() int     { return e.code }

// TestWriteDatabaseErrorIsTheOneRuleOfEveryLane: whichever lane's database
// work failed, the client is told the same thing. A busy database (SQLITE_BUSY
// 5 or SQLITE_LOCKED 6, with or without extended codes, wrapped or not), a
// spent write budget, and a context that ended while the request waited (the
// server shutting down, the client gone) are the one 503: status, Retry-After
// and ErrorBody. Any other database failure is a 500 that says nothing of what
// failed and carries no Retry-After.
func TestWriteDatabaseErrorIsTheOneRuleOfEveryLane(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"busy": {codedError{5}, 503}, "locked": {codedError{6}, 503}, "busy, extended": {codedError{5 | 1<<8}, 503},
		"locked, wrapped":       {fmt.Errorf("tx: %w", codedError{6}), 503},
		"write budget":          {store.ErrWriteBudget, 503},
		"write budget, wrapped": {fmt.Errorf("push: %w", store.ErrWriteBudget), 503},
		"deadline":              {context.DeadlineExceeded, 503},
		"shutdown or gone":      {context.Canceled, 503},
		"constraint":            {codedError{19}, 500}, "plain": {errors.New("disk"), 500},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			WriteDatabaseError(w, log, "test", tc.err)
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d (%s)", w.Code, tc.want, w.Body.String())
			}
			var eb cockpitapi.ErrorBody
			if err := json.Unmarshal(w.Body.Bytes(), &eb); err != nil {
				t.Fatal(err)
			}
			if tc.want == 503 {
				if eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" || w.Header().Get("Retry-After") != "2" {
					t.Fatalf("503 answer %+v Retry-After %q", eb, w.Header().Get("Retry-After"))
				}
			} else if eb.Error != "internal server error" || eb.Hint != "" || w.Header().Get("Retry-After") != "" {
				t.Fatalf("500 answer %+v Retry-After %q", eb, w.Header().Get("Retry-After"))
			}
			if IsBusy(tc.err) != (tc.want == 503) {
				t.Fatalf("IsBusy(%v) disagrees with the answer", tc.err)
			}
		})
	}
}

// levelLog records the level of every record it is given.
type levelLog struct {
	mu     sync.Mutex
	levels []slog.Level
	msgs   []string
}

func (l *levelLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *levelLog) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.levels, l.msgs = append(l.levels, r.Level), append(l.msgs, r.Message)
	return nil
}
func (l *levelLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *levelLog) WithGroup(string) slog.Handler      { return l }

// TestAContextThatEndedIsNotLoggedAsABusyDatabase: a request whose own context
// ended before the database answered (the client went away, as when a browser
// aborts a search; the server shutting down) still gets the 503, but the log
// says that, at debug, and not "the database was busy" at warning. A database
// that was out of time (the write budget, a deadline, SQLite's lock) is still
// a warning, and any other failure an error.
func TestAContextThatEndedIsNotLoggedAsABusyDatabase(t *testing.T) {
	for name, tc := range map[string]struct {
		err    error
		level  slog.Level
		phrase string
	}{
		"client gone or shutdown": {fmt.Errorf("search: %w", context.Canceled), slog.LevelDebug, "request ended before the database answered"},
		"budget spent":            {store.ErrWriteBudget, slog.LevelWarn, "the database was busy"},
		"deadline":                {context.DeadlineExceeded, slog.LevelWarn, "the database was busy"},
		"sqlite busy":             {codedError{5}, slog.LevelWarn, "the database was busy"},
		"other":                   {errors.New("disk"), slog.LevelError, "database error"},
	} {
		t.Run(name, func(t *testing.T) {
			var l levelLog
			w := httptest.NewRecorder()
			WriteDatabaseError(w, slog.New(&l), "test", tc.err)
			wantStatus := 503
			if tc.level == slog.LevelError {
				wantStatus = 500
			}
			if w.Code != wantStatus {
				t.Fatalf("status %d, want %d", w.Code, wantStatus)
			}
			if len(l.levels) != 1 || l.levels[0] != tc.level || !strings.Contains(l.msgs[0], tc.phrase) {
				t.Fatalf("logged %v %q, want one %v record containing %q", l.levels, l.msgs, tc.level, tc.phrase)
			}
		})
	}
}

// TestTheWriteBudgetEndsBeforeTheRetryAfterItAdvertises: the 503 tells a client
// to come back after BusyRetryAfterSeconds on the promise that a write has by
// then been answered one way or the other, so the budget must be shorter.
func TestTheWriteBudgetEndsBeforeTheRetryAfterItAdvertises(t *testing.T) {
	if store.WriteTimeout >= BusyRetryAfterSeconds*time.Second {
		t.Fatalf("store.WriteTimeout %v is not shorter than the Retry-After of %d s", store.WriteTimeout, BusyRetryAfterSeconds)
	}
}

// TestAnErrorBodyAlwaysSaysSomething: contract 1.4 says every refusal has a
// non-empty "error"; a caller that passes none gets the status text, so the
// rule holds whatever a lane's message is.
func TestAnErrorBodyAlwaysSaysSomething(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, 409, "", "")
	var eb cockpitapi.ErrorBody
	if err := json.Unmarshal(w.Body.Bytes(), &eb); err != nil || eb.Error != "Conflict" {
		t.Fatalf("body %q (%v), want error \"Conflict\"", w.Body.String(), err)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("Content-Type %q", ct)
	}
}
