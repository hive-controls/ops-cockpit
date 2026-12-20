// Package httpapi holds the HTTP primitives every handler uses: the Router
// (where each route declares the tier it requires), the one error shape, JSON
// writing, and the cross-cutting middleware chain.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// WriteJSON writes v as a JSON response with the given status.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError writes the one error shape used by every non-2xx response,
// cockpitapi.ErrorBody. msg and hint are shown to callers: never put a
// credential, a request body or an internal error string in them.
func WriteError(w http.ResponseWriter, status int, msg, hint string) {
	if msg == "" { // contract 1.4: a refusal always carries a non-empty "error"
		msg = http.StatusText(status)
	}
	h := w.Header()
	h.Del("Content-Length")
	h.Set("Cache-Control", "no-store")
	WriteJSON(w, status, cockpitapi.ErrorBody{Error: msg, Hint: hint})
}

// BusyRetryAfterSeconds is the Retry-After of a busy database, the same
// number for every route (a write waits at most store.WriteTimeout, 1.5 s, for
// the gate and the lock, so a retry two seconds later finds it free unless the
// server is overloaded).
const BusyRetryAfterSeconds = 2

// WriteUnavailable writes the one 503 answer: status 503, a Retry-After of
// retryAfterSeconds (whole seconds, at least 1) and the cockpitapi.ErrorBody
// shape. Every route that tells a client to come back later uses it, so the
// status, the header and the body shape are the same everywhere; the kit's
// client retries a 503 after that delay and never treats it as a refusal.
func WriteUnavailable(w http.ResponseWriter, retryAfterSeconds int, msg, hint string) {
	w.Header().Set("Retry-After", strconv.Itoa(max(retryAfterSeconds, 1)))
	WriteError(w, http.StatusServiceUnavailable, msg, hint)
}

// WriteBusy answers a database write or read that found the database busy,
// timed out or exceeded its budget: 503, Retry-After BusyRetryAfterSeconds.
// What counts as busy is the caller's to decide (store.IsBusy, a deadline);
// the answer says nothing of what failed, the server's log has it.
func WriteBusy(w http.ResponseWriter) {
	WriteUnavailable(w, BusyRetryAfterSeconds, "the server's database is busy", "try again in a moment")
}

// IsBusy reports whether err means the database could not be had in time: the
// write budget ended (store.ErrWriteBudget), the request's context ended while
// the request waited for the database (the server is shutting down, or the
// client went away), or SQLite reported its lock busy (store.IsBusy). It is
// the one rule of which database failures a client is told to retry.
func IsBusy(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || store.IsBusy(err)
}

// ClientGone reports whether err is only the request's own context having been
// cancelled: the client went away (or the server is shutting down) while the
// request was being served. It is not a failure of the server or its database,
// so it is not logged as one. An error that merely wraps context.Canceled while
// the request's context is still live is not this: it is a failure like any other.
func ClientGone(r *http.Request, err error) bool {
	return errors.Is(err, context.Canceled) && errors.Is(r.Context().Err(), context.Canceled)
}

// WriteDatabaseError answers a request whose database work failed, the same
// way for every lane: a busy database (IsBusy) is 503 with Retry-After
// (WriteBusy); any other failure is a 500 that says nothing of what failed and
// is logged as an error. A busy database that was out of time (the write
// budget, a deadline, SQLite's lock) is logged as a warning; a request whose
// own context ended before the database answered (the client went away, the
// server is shutting down) is not the database's fault and is logged at debug.
// op names the request for the log ("bus: claim"); the log has the cause, the
// client never does.
func WriteDatabaseError(w http.ResponseWriter, log *slog.Logger, op string, err error) {
	if log == nil {
		log = slog.Default()
	}
	if IsBusy(err) {
		if errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) && !store.IsBusy(err) {
			log.Debug(op+": the request ended before the database answered; answered 503", "err", err)
		} else {
			log.Warn(op+": the database was busy; answered 503", "err", err)
		}
		WriteBusy(w)
		return
	}
	log.Error(op+": database error", "err", err)
	WriteError(w, http.StatusInternalServerError, "internal server error", "")
}
