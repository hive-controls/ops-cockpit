// Package feature holds the lines every feature lane shares, written once:
// the dependencies a feature receives (Deps), the description it hands to
// the server (Feature), and the wake-event Publisher.
//
// A lane edits only its own package. It fills in its Feature() (routes,
// capabilities, migrations) and never edits the wiring, the server, the
// meta handler or another lane's package. What two lanes need of each other
// is a line here (Publisher, Contacts, Labels, Keys, MachineTokens, Notifier): the providing lane implements
// it, internal/app wires it into Deps, and the consuming lane reads it from
// Deps without importing the provider.
package feature

import (
	"context"
	"database/sql"
	"io/fs"
	"log/slog"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

// Publisher sends a typed wake event: eventType is a cockpitapi.StreamEvent*
// constant and id the changed resource's id (or empty). It never carries
// content (ADR-0007 Decision 5). Publish must not block on slow consumers.
type Publisher interface {
	Publish(eventType, id string)
}

// NopPublisher discards events.
type NopPublisher struct{}

// Publish implements Publisher.
func (NopPublisher) Publish(string, string) {}

// Contact is what Contacts knows of one machine.
type Contact struct {
	// At is the server time of the machine's latest authenticated request
	// with any of its per-machine tokens, revoked ones included: the contact
	// happened.
	At time.Time
	// Active is true while the machine holds at least one per-machine token
	// that is not revoked. (Tokens have no expiry today; when they gain one,
	// an expired token is not active.) A feature lists a machine that has
	// never pushed only while Active.
	Active bool
}

// Contacts reads when each machine last made an authenticated contact. The
// sessions lane implements it from the use records of its per-machine
// tokens; a feature that shows "last contact" reads it and never reads the
// sessions tables.
type Contacts interface {
	// LastContacts returns a Contact for every machine that holds a
	// per-machine token which has been used. It covers machine-bound tokens
	// only: the shared machine token, the admin token and human sessions
	// name no machine. It only reads: memory first, then the database, so a
	// use not yet flushed is included. The map is the caller's to keep.
	LastContacts(ctx context.Context) (map[string]Contact, error)
}

// Labels is the one source of machine labels: the display name of a machine
// as the node registry holds it (the label of the machine's latest inventory
// push). The nodes lane implements it; a feature that shows a machine's label
// (the memory lane's hits and entries) reads it here and never derives a
// label of its own or imports the nodes package.
type Labels interface {
	// MachineLabels returns the label of each of the given machine ids that
	// the registry holds one for. A machine with no stored push, or whose push
	// named no label, is absent from the map (the caller shows no label). It
	// only reads. The map is the caller's to keep.
	MachineLabels(ctx context.Context, ids []string) (map[string]string, error)
}

// Keys gives a lane a server key of its own for one purpose, derived from the
// session key, so that what it makes from that key (the rooms lane's invite
// codes) needs no secret in the database and no key file of its own. The
// sessions lane implements it; a lane reads it here and never reads the
// session key.
type Keys interface {
	// DeriveKey returns 32 bytes for purpose, a fixed label of the caller
	// such as "rooms invite code": HMAC-SHA256 of the session key over a
	// label that no other use of that key signs. The same purpose gives the
	// same key while the session key stays the same; a new session key (a
	// restore without the key file) gives a new one.
	DeriveKey(purpose string) []byte
}

// MachineTokens says whether a machine id holds a per-machine token. The
// sessions lane implements it; the approvals lane reads it to decide whether
// the admin token may upload for a machine id (contract 1.9, RouteApprovals
// step 3), and never reads the sessions tables.
type MachineTokens interface {
	// HoldsMachineToken reports whether the server has ever issued a
	// per-machine token bound to exactly machineID (compared byte for byte):
	// revoked, never-used and active tokens all count, because the server
	// never deletes a token's record and has no way to remove a machine's
	// tokens. It only reads.
	HoldsMachineToken(ctx context.Context, machineID string) (bool, error)
}

// Notifier is told that a request a machine uploaded waits for the owner.
// The web push lane implements it; the approvals lane calls it and never
// imports that lane.
type Notifier interface {
	// ApprovalWaiting is called once for each new request a machine (not
	// the admin token) uploaded that is stored pending, after it is stored,
	// with its id, its machine id and the end of its pending life by the
	// server's clock. It is never called for a retry of an upload, an answer,
	// a status report or an expiry. It returns at once and never blocks the
	// upload.
	ApprovalWaiting(requestID, machineID string, lifeEnd time.Time)
}

// Deps are built once at start-up and given to every feature's Register.
type Deps struct {
	DB       *store.DB
	Verifier auth.Verifier
	Logger   *slog.Logger
	Config   config.Config
	// BaseContext is cancelled when shutdown begins; long-lived handlers
	// (streams) and background work end when it is done. Request contexts
	// derive from it.
	BaseContext context.Context
	Publisher   Publisher
	// Contacts is nil when no sessions lane is wired (a test); a feature
	// treats nil as "no contact is known".
	Contacts Contacts
	// Labels is nil when no nodes lane is wired (a test); a feature treats
	// nil as "no label is known".
	Labels Labels
	// Keys is nil when no sessions lane is wired (a test); a feature that
	// needs a key then makes one that lasts until the server stops.
	Keys Keys
	// MachineTokens is nil when no sessions lane is wired (a test); a
	// feature then cannot tell whether an id holds a token and must treat
	// every id as holding one.
	MachineTokens MachineTokens
	// Notifier is nil when web push is off (or in a test): no one is told.
	Notifier Notifier
}

// Feature describes one feature to the server.
type Feature struct {
	// Name is the feature's id and its migration owner; it matches
	// ^[a-z][a-z0-9_]*$ and is unique.
	Name string
	// Capabilities returns the cockpitapi.Capability* strings this feature
	// serves. Advertise a capability only in the change that serves it.
	Capabilities func() []string
	// Register mounts the feature's routes, each with its tier.
	Register func(*httpapi.Router, Deps)
	// Migrations holds NNNN_name.sql files at its root, numbered from 0001
	// within this feature; nil when the feature has no tables.
	Migrations fs.FS
	// Retention is what this feature's tables age out, nil when nothing does.
	// The lane writes the rule on its own tables; internal/retention runs it
	// (the server's timer and ops-cockpit prune) only for a kind the operator
	// gave an age.
	Retention *Retention
}

// Querier reads. *store.DB and *sql.Tx are both one.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Retention is one kind of data that ages out: the rule of which rows are
// old and no longer live, written by the lane that owns them.
type Retention struct {
	// Kind is the setting's name (internal/config: --retain-<kind>-days).
	Kind string
	// Unit names what Tally.Rows counts, for the operator ("finished
	// messages", "entries", "closed rooms").
	Unit string
	// Kept names what Tally.Kept counts ("open messages"); "" for a kind that
	// never keeps an old row.
	Kept string
	// Survey counts, reading only, what Prune would remove with this cutoff,
	// and in Tally.Kept what is older than the cutoff but kept because it is
	// still live.
	Survey func(ctx context.Context, q Querier, cutoff time.Time) (Tally, error)
	// Prune removes, in tx, at most limit rows of what Survey counts, oldest
	// first, and returns what it removed. A Tally with no rows removed means
	// nothing is left to remove.
	Prune func(ctx context.Context, tx *sql.Tx, cutoff time.Time, limit int) (Tally, error)
	// Latest returns the newest time the server itself wrote in the kind's
	// tables, read cheaply (from an index or a small table); zero for none. A
	// pass whose clock is behind it does not run (internal/retention).
	Latest func(ctx context.Context, q Querier) (time.Time, error)
}

// Tally is what one kind removes, or would remove.
type Tally struct {
	// Rows counts the units the kind ages out (messages, entries, rooms).
	Rows int64
	// Inside counts the rows removed with them (a room's messages, turns,
	// members and so on); 0 for a kind whose unit is one row.
	Inside int64
	// Bytes is the size of the stored text in them (bodies, subjects,
	// summaries, briefs), not counting indexes or the rest of the row.
	Bytes int64
	// Oldest and Newest are the ages of the oldest and newest unit, by the
	// time the rule compares; zero when Rows is 0.
	Oldest, Newest time.Time
	// Kept counts units older than the cutoff that stay because they are
	// still live (Survey only).
	Kept int64
}

// Empty reports that the tally removed nothing.
func (t Tally) Empty() bool { return t.Rows == 0 && t.Inside == 0 }

// Add adds o to t; Oldest and Newest widen to cover both.
func (t *Tally) Add(o Tally) {
	t.Rows += o.Rows
	t.Inside += o.Inside
	t.Bytes += o.Bytes
	t.Kept += o.Kept
	if !o.Oldest.IsZero() && (t.Oldest.IsZero() || o.Oldest.Before(t.Oldest)) {
		t.Oldest = o.Oldest
	}
	if !o.Newest.IsZero() && (t.Newest.IsZero() || o.Newest.After(t.Newest)) {
		t.Newest = o.Newest
	}
}

// ImportOutcome is what ops-cockpit import did, or would do, with one row of
// an export file.
type ImportOutcome string

// The outcomes of one imported row.
const (
	// ImportInserted: the row was stored (or, in a dry run, would be).
	ImportInserted ImportOutcome = "inserted"
	// ImportUnchanged: a row with this id is stored already with the same
	// content; nothing was written.
	ImportUnchanged ImportOutcome = "unchanged"
	// ImportRejected: the row was not stored; Reason says why.
	ImportRejected ImportOutcome = "rejected"
)

// ImportResult is the outcome of one imported row. A lane that imports rows
// (memory.Import, bus.Import) returns one per row, in order.
type ImportResult struct {
	Outcome ImportOutcome
	// Reason names the rule a rejected row broke, in fixed text: it never
	// holds the row's content. "" unless Outcome is ImportRejected.
	Reason string
}

// VerifyResult is what ops-cockpit import --verify found for one row: the
// stored row against the file's. Problem is "" when they agree; otherwise it
// says what differs, in fixed text naming fields and never their values.
type VerifyResult struct {
	Problem string
}
