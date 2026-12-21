// Package memory is the fleet memory lane (ADR-0007 Decision 3): machines push curated memory entries; any machine, or a signed-in
// browser, searches them and reads one. It owns the memory_* tables and three
// routes. Every wire shape is the cockpitapi contract's (MemoryPushEntry,
// FleetMemoryHit, MemoryEntry, FleetMemorySearchResponse, ErrorBody).
//
//	POST /v1/memory            machine tier   one entry per request; the reply has no body
//	  200  stored: the entry was replaced, or nothing differed (unchanged)
//	  201  stored: a new entry
//	  400  not one JSON array holding exactly one entry (zero or several elements, an object, trailing
//	       data), a field of the wrong type, an invalid or reserved id, a missing or malformed machine_id,
//	       no content (summary, narrative and body all blank), a NUL character in any field
//	  401  missing or invalid credential
//	  403  a token that is not a machine or admin token; a machine-bound token whose machine_id differs
//	  409  the id is already held by another machine and the push differs from what is stored
//	  413  the body, or one field, is over its bound
//	  503  the database is busy (bounded wait); Retry-After
//	GET  /v1/memory/search     read tier      ?q=<text>&limit=<n>&repo=<exact repo>
//	  200  {"results":[...]}, best first; an empty list when nothing matches. A hit whose narrative
//	       or body was shortened to keep the answer small has "truncated": true; GET /v1/memory/{id}
//	       has the whole text. A hit that is whole never has the key.
//	  400  q missing or blank, too long, or has too many words; repo too long; limit not an integer
//	  401, 403 as above
//	  503  no search slot within 250 ms (4 run at once, one caller holds at most 2; Retry-After), the
//	       database is busy, or the search timed out (2 s)
//	GET  /v1/memory/{id}       read tier      exact id
//	  200  one cockpitapi.MemoryEntry (never shortened, so it has no "truncated")
//	  404  no such id (including any id that cannot be one, such as "search", which is the search route)
//
// Every non-2xx body is cockpitapi.ErrorBody and never repeats pushed text.
// Content is data: it is stored and returned as JSON, never interpreted, and
// the content type is always application/json.
//
// # What an entry is
//
// The kit's PushMemory sends the local entry's title as "summary" and its
// summary as "narrative", its kind as both "subtype" and "action", and its
// project as "repo" (internal/cockpit/client.go, PushMemory). The server keeps
// those names: it stores summary, narrative, body, action, kind (the pushed
// subtype), top_type, repo, tags, content_hash, origin_id, machine_id,
// machine_label and created_at, and answers with the contract's fields. The
// contract's "title" is derived: it is the pushed summary, because the shipped
// client pushes the entry's title there. scope, runtime and thread_id are
// accepted, bounded and not stored: no step-3 route returns or filters on them.
// content_hash is the pusher's opaque data: stored and returned, it decides
// nothing. machine_label is accepted, bounded and stored, and not served: the
// label of a hit or an entry is the node registry's (see "Machine labels"),
// so there is one source for it. updated_ms is written for audit and read by
// nothing. The contract's
// superseded_by is never set (a push does not carry it), so it is neither
// stored nor filtered.
//
// # Writes
//
// An id names one entry. The first machine to push an id owns it. The server
// keeps its own digest over every stored field (the kit's content_hash covers
// only title, summary and body, so it cannot tell that tags or the repo
// changed). A push whose digest equals the stored one is a no-op: it changes
// nothing, not even a timestamp. Any other push from the owner replaces the
// entry; from any other machine it is 409, so one machine can never rewrite
// another's history. The machine_id is decided by auth.BindMachine. The check
// and the write are one transaction (the store opens transactions
// IMMEDIATE), so two racing pushes cannot both win. ops-cockpit import
// stores entries of an export file through the same checks and insert, and
// never changes a stored entry (Import, import.go, which states the rule).
//
// # Machine labels
//
// The label a hit or an entry carries is the machine's label in the node
// registry (the nodes lane: the label of the machine's latest inventory push),
// read through feature.Deps.Labels, the one line between the two lanes; this
// package neither imports the nodes package nor derives a label of its own. A
// machine the registry holds no label for (never pushed an inventory, or
// pushed none with a label), or a server wired without a registry, shows no
// label: the key is left out. The label the pusher put in machine_label does
// not decide it.
//
// # Search
//
// The index is SQLite FTS5 over summary, narrative, body and tags
// (unicode61, diacritics folded, no stemming), weighted 10, 4, 1, 3. The query
// is text, never FTS syntax: it is cut into words (runs of letters, digits,
// combining marks and "_", the kit's own rule), each word becomes one quoted
// phrase, and all phrases must match, so quotes, operators, column filters,
// "*", parentheses and every other symbol are separators. See search.go for
// the formula.
//
// # Retention
//
// Off by default: entries are never deleted. With --retain-memory-days N
// (internal/config), an entry is deleted N days after updated_ms, the time the
// server last stored a change to it, by the server's hourly pass or
// ops-cockpit prune (internal/retention). retention.go is the exact rule, and
// says what a push of a deleted entry does.
package memory

import (
	"context"
	"net/http"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Bounds on one pushed entry, counted on the decoded text. The sizes of the
// entry's text fields and tags are the contract's (cockpitapi limits.go,
// contract 1.3: the largest value a client may send and every conforming
// server must accept); this package imports them and holds no copy. Only what
// the contract does not size is local.
const (
	maxIDBytes        = 128
	maxHashBytes      = 128
	maxLabelBytes     = 128
	maxKindBytes      = 64 // kind, action, top_type
	maxCreatedAtBytes = 64

	// maxQueryBytes and maxQueryTerms bound the search text.
	maxQueryBytes = 2048
	maxQueryTerms = 32
	// defaultLimit and maxLimit bound the hits of one search; the kit's own
	// local search uses the same numbers.
	defaultLimit = 10
	maxLimit     = 100

	// Hit text is shortened so a search answer stays far below the kit
	// client's 4 MiB response cap: the full text is at GET /v1/memory/{id}.
	// A hit that was shortened carries "truncated": true.
	maxHitNarrativeBytes = 2 << 10
	maxHitBodyBytes      = 8 << 10
	// maxSearchResponseBytes caps the whole search answer; hits that would
	// pass it are left out (fewer than limit come back).
	maxSearchResponseBytes = 3 << 20
)

// There is no body cap of this lane's own: the whole request is bound once, by
// the middleware chain, at cockpitapi.MaxRequestBytes (1 MiB). An entry that
// is within every field bound is smaller than that even when JSON escapes
// every byte of it (a control character is six bytes on the wire), so the
// field bounds below are the only size rule of a push.

// Timing. A write has no timeout of its own: it is a request of the database's
// write gate and draws on store.WriteTimeout (store.Writes.Do).
const (
	readTimeout        = 5 * time.Second // reading one entry
	defaultSearchTime  = 2 * time.Second
	defaultMaxSearches = 4 // searches running at once; more answer 503
	defaultPerCaller   = 2 // of those, at most this many for one caller
	defaultSlotWait    = 250 * time.Millisecond
	searchRetryAfter   = 1 // seconds; the busy-database answer is httpapi.WriteBusy
)

// tuning holds what tests change; Feature uses the defaults.
type tuning struct {
	searchTimeout time.Duration
	maxSearches   int
	perCaller     int
	slotWait      time.Duration
	// work, when set, runs inside a search's slot (tests make searches slow).
	work func(context.Context)
	// answerBudget is the most a search answer holds (maxSearchResponseBytes;
	// tests lower it).
	answerBudget int
}

func defaultTuning() tuning {
	return tuning{searchTimeout: defaultSearchTime, maxSearches: defaultMaxSearches, perCaller: defaultPerCaller, slotWait: defaultSlotWait,
		answerBudget: maxSearchResponseBytes}
}

// Feature describes the memory feature.
func Feature() feature.Feature { return newFeature(time.Now, defaultTuning()) }

func newFeature(now func() time.Time, t tuning) feature.Feature {
	return feature.Feature{
		Name: "memory",
		Capabilities: func() []string {
			return []string{cockpitapi.CapabilityMemory, cockpitapi.CapabilityMemorySearchFTS}
		},
		Register: func(rt *httpapi.Router, d feature.Deps) {
			h := newHandler(d, now, t)
			rt.HandleFunc("POST "+cockpitapi.RouteMemory, auth.RequireMachine, h.push)
			rt.HandleFunc("GET "+cockpitapi.RouteMemorySearch, auth.RequireRead, h.search)
			rt.HandleFunc("GET "+cockpitapi.RouteMemory+"/{id}", auth.RequireRead, h.get)
		},
		Migrations: migrationsFS(),
		Retention:  retention(),
	}
}

func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }
