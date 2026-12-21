package memory

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

type handler struct {
	db            *store.DB
	labels        feature.Labels // nil: no label is known
	log           *slog.Logger
	now           func() time.Time
	lim           *limiter
	searchTimeout time.Duration
	answerBudget  int
	work          func(context.Context)
}

func newHandler(d feature.Deps, now func() time.Time, t tuning) *handler {
	log := d.Logger
	if log == nil {
		log = slog.Default()
	}
	if t.answerBudget <= 0 {
		t.answerBudget = maxSearchResponseBytes
	}
	return &handler{db: d.DB, labels: d.Labels, log: log, now: now, lim: newLimiter(t), searchTimeout: t.searchTimeout, answerBudget: t.answerBudget, work: t.work}
}

// entryIDPattern is the kit's identifier rule for a local entry (internal/formats
// SafeID): the id is a path segment and a CLI argument there.
var entryIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:@+~-]{1,128}$`)

// searchID is the path the search route owns; no entry may have it as its id.
const searchID = "search"

// validEntryID reports whether id may name an entry.
func validEntryID(id string) bool {
	return entryIDPattern.MatchString(id) && id != "." && id != ".." && !strings.HasPrefix(id, "-") && id != searchID
}

func (h *handler) push(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	var entries []cockpitapi.MemoryPushEntry
	if !httpapi.ReadJSON(w, r, httpapi.JSONBody{
		Hint: "send a JSON array holding exactly one memory entry (cockpitapi.MemoryPushEntry)",
	}, &entries) {
		return
	}
	if len(entries) != 1 {
		httpapi.WriteError(w, http.StatusBadRequest, "send exactly one entry per request",
			fmt.Sprintf("the body held %d entries; the kit sends a one-element array", len(entries)))
		return
	}
	p, _ := httpapi.PrincipalFrom(r.Context())
	pe := entries[0]
	machine, err := auth.BindMachine(p, pe.MachineID)
	if err != nil {
		// A fixed message that names the rule, never the pushed value (the
		// auth package's error text carries it).
		httpapi.WriteError(w, auth.BindingStatus(err), bindingMessage(err, pe.MachineID == ""), "")
		return
	}
	e, status, msg := h.validate(pe)
	if status != 0 {
		httpapi.WriteError(w, status, msg, "")
		return
	}
	e.MachineID = machine

	res, err := upsert(r.Context(), h.db, e, h.now())
	switch {
	case err == nil:
	case errors.Is(err, errOwnedElsewhere):
		httpapi.WriteError(w, http.StatusConflict, "this entry id belongs to another machine",
			"an entry id is owned by the machine that first pushed it; push this content under a new id")
		return
	default:
		httpapi.WriteDatabaseError(w, h.log, "memory: push", err)
		return
	}
	// The contract defines no reply body (the kit does not read one): 201 for a
	// new entry, 200 otherwise, with an empty body.
	status = http.StatusOK
	if res == created {
		status = http.StatusCreated
	}
	w.WriteHeader(status)
}

// bindingMessage is the response text for a BindMachine error: fixed, and
// free of both the claimed machine_id and the token's.
func bindingMessage(err error, empty bool) string {
	switch {
	case errors.Is(err, auth.ErrMachineMismatch):
		return "machine_id does not match this token's machine"
	case errors.Is(err, auth.ErrMachineIDInvalid) && empty:
		return "machine_id is required: this credential is not bound to a machine"
	case errors.Is(err, auth.ErrMachineIDInvalid):
		return "machine_id is not valid: " + auth.MachineIDRule
	case errors.Is(err, auth.ErrMachineWriteForbidden):
		return "this credential may not write machine data"
	default:
		return "machine_id was refused"
	}
}

// field is one bounded string of a push.
type field struct {
	name string
	val  string
	max  int
}

// validate checks a pushed entry and builds the row to store (without its
// machine_id). A non-zero status is the refusal.
func (h *handler) validate(pe cockpitapi.MemoryPushEntry) (e row, status int, msg string) {
	return validateEntry(pe, h.now)
}

// validateEntry is validate for any writer of entries (the push route and
// Import): now is the time of receipt, read only when created_at does not
// parse. msg names the rule and never the entry's content.
func validateEntry(pe cockpitapi.MemoryPushEntry, now func() time.Time) (e row, status int, msg string) {
	if !validEntryID(pe.ID) {
		if pe.ID == searchID {
			return e, http.StatusBadRequest, `the id "search" is reserved: GET /v1/memory/search is the search route`
		}
		return e, http.StatusBadRequest, "id is missing or invalid: 1 to 128 of A-Z a-z 0-9 . _ : @ + ~ -, not starting with -, and not \".\", \"..\" or \"search\""
	}
	fields := []field{
		{"id", pe.ID, maxIDBytes}, {"origin_id", pe.OriginID, maxIDBytes}, {"content_hash", pe.ContentHash, maxHashBytes},
		{"summary", pe.Summary, cockpitapi.MemoryMaxSummaryBytes}, {"narrative", pe.Narrative, cockpitapi.MemoryMaxNarrativeBytes}, {"body", pe.Body, cockpitapi.MemoryMaxBodyBytes},
		{"repo", pe.Repo, cockpitapi.MemoryMaxRepoBytes}, {"machine_label", pe.MachineLabel, maxLabelBytes},
		{"subtype", pe.Subtype, maxKindBytes}, {"action", pe.Action, maxKindBytes}, {"top_type", pe.TopType, maxKindBytes},
		{"created_at", pe.CreatedAt, maxCreatedAtBytes},
		{"scope", pe.Scope, cockpitapi.MemoryMaxOtherBytes}, {"runtime", pe.Runtime, cockpitapi.MemoryMaxOtherBytes}, {"thread_id", pe.ThreadID, cockpitapi.MemoryMaxOtherBytes},
	}
	for _, f := range fields {
		if len(f.val) > f.max {
			return e, http.StatusRequestEntityTooLarge, fmt.Sprintf("field %s is over %d bytes", f.name, f.max)
		}
		if strings.IndexByte(f.val, 0) >= 0 {
			return e, http.StatusBadRequest, fmt.Sprintf("field %s contains a NUL character", f.name)
		}
	}
	if len(pe.Tags) > cockpitapi.MemoryMaxTags {
		return e, http.StatusRequestEntityTooLarge, fmt.Sprintf("tags are over %d entries", cockpitapi.MemoryMaxTags)
	}
	var tags []string
	for _, t := range pe.Tags {
		if len(t) > cockpitapi.MemoryMaxTagBytes {
			return e, http.StatusRequestEntityTooLarge, fmt.Sprintf("a tag is over %d bytes", cockpitapi.MemoryMaxTagBytes)
		}
		if strings.IndexByte(t, 0) >= 0 {
			return e, http.StatusBadRequest, "a tag contains a NUL character"
		}
		if strings.TrimSpace(t) != "" {
			tags = append(tags, t)
		}
	}
	if strings.TrimSpace(pe.Summary) == "" && strings.TrimSpace(pe.Narrative) == "" && strings.TrimSpace(pe.Body) == "" {
		return e, http.StatusBadRequest, "the entry has no content: summary, narrative and body are all empty"
	}
	createdAt, createdMS := createdTime(pe.CreatedAt, now)
	return row{CreatedRaw: strings.TrimSpace(pe.CreatedAt),
		ID: pe.ID, OriginID: pe.OriginID, ContentHash: pe.ContentHash, Repo: strings.TrimSpace(pe.Repo),
		Summary: pe.Summary, Narrative: pe.Narrative, Body: pe.Body,
		TopType: pe.TopType, Action: pe.Action, Kind: pe.Subtype,
		MachineLabel: pe.MachineLabel, Tags: tags, CreatedAt: createdAt, CreatedMS: createdMS,
	}, 0, ""
}

// timestampLayouts are the kit's (internal/store parseTimestamp).
var timestampLayouts = []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02T15:04:05"}

// createdTime returns the stored created_at text and its millisecond value. A
// parsable pushed time is kept as sent; a missing or unparsable one becomes
// the time of receipt, so every entry has a time to rank by. An entry from
// the future ranks as new, never newer (see the search score's age clamp).
func createdTime(raw string, now func() time.Time) (string, int64) {
	s := strings.TrimSpace(raw)
	if s != "" && utf8.ValidString(s) {
		for _, layout := range timestampLayouts {
			if t, err := time.Parse(layout, s); err == nil {
				return s, t.UnixMilli()
			}
		}
	}
	t := now().UTC()
	return t.Format(time.RFC3339Nano), t.UnixMilli()
}
