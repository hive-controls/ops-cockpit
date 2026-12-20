// Package feature holds the lines every feature lane shares, written once:
// the dependencies a feature receives (Deps), the description it hands to
// the server (Feature), and the wake-event Publisher.
//
// A lane edits only its own package. It fills in its Feature() (routes,
// capabilities, migrations) and never edits the wiring, the server, the
// meta handler or another lane's package. What two lanes need of each other
// is a line here (Publisher, Contacts, Labels, Keys): the providing lane implements
// it, internal/app wires it into Deps, and the consuming lane reads it from
// Deps without importing the provider.
package feature

import (
	"context"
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
}
