// Package nodes is the node inventory lane: the push a machine's daemon makes
// of its inventory and doctor summary, and the fleet nodes the board and
// `opskit fleet nodes` read (ADR-0007 Decision 6; cockpitapi contract 1.4).
// The lane works only inside this package: handlers and store queries here,
// routes and capabilities in Feature(), tables in this package's own
// migrations (nodes_inventory), and it reads other lanes only through
// feature.Deps (the Publisher and Contacts).
//
// # Routes
//
//	POST /v1/fleet/nodes            machine tier (and admin); body cockpitapi.NodePushRequest
//	  204  accepted, the first push, a changed one or an identical re-push; no body
//	  400  not one JSON object of the contract's shape or not valid UTF-8, a
//	       string outside its shape (validate.go), an unusable inventory, a
//	       malformed or missing machine_id (an unbound machine token or admin
//	       names the machine in inventory.machine_id)
//	  401  no or invalid credential        403  the body names another machine
//	       than the token's, or the tier is too low (read, human session)
//	  409  a new machine and the server already stores maxNodes machines
//	  413  the body, or the node the server would serve from it, is over its budget
//	  503  the database is busy or failing (bounded wait); Retry-After
//	GET /v1/fleet/nodes             read tier or a human session; {"nodes":[Node]}
//	GET /v1/fleet/nodes/{machine_id} read tier or a human session; one Node
//	  404  no such machine
//
// Every error body is cockpitapi.ErrorBody. The kit's daemon reads 2xx as
// acknowledged, 401 and 403 as a refused credential, 404 as "not served" (so
// the push never answers 404), 408/429/5xx as retry later (the 503's
// Retry-After is honoured) and any other 4xx as a refused document, which it
// does not retry until the document changes or the hour is up.
//
// # What is stored
//
// The body is decoded into the contract types and re-encoded: only what those
// types carry is kept, so a field the contract does not declare (a local
// path, a message) is dropped on the way in and never stored. Unknown JSON
// fields are accepted and ignored (the contract grows additively). Every
// string the types carry must have a closed shape (the table in validate.go),
// so no free text or path can be stored in any of them; a body that is not
// valid UTF-8 is refused rather than stored with replacement characters.
// The machine id is whatever auth.BindMachine returns, never the body's.
//
// # Size budget
//
// A push body is at most 96 KiB (98,304 bytes, the contract's largest push),
// the server stores at most 32 machines, and a list answer is therefore a
// little over 3 MiB, under the kit client's 4 MiB read (validate.go has the
// numbers and why). Machines that only made contact are not stored: they are
// bounded by the number of active tokens, which only the operator issues, not
// by this budget. The list is not paged and has no summary form; that is a
// contract change recorded for the next contract version.
//
// # Reads
//
// Nodes are ordered by machine_id, byte-wise. A node is every machine that
// has a stored push, plus every machine that has used a per-machine token it
// still holds unrevoked but has never pushed (such a node has only machine_id
// and last_seen: the contract allows a node without an inventory). A machine
// whose tokens are all revoked is listed only while it has a stored push.
// The server reports timestamps only and never decides "stale" or "healthy":
// readers compare inventory_received_at with 2 x
// cockpitapi.InventoryMaxPushInterval.
//
// # last_seen
//
// last_seen is the later of the machine's latest authenticated contact of any
// kind and its latest accepted push (inventory_received_at). The contact
// comes from feature.Deps.Contacts (the sessions lane's use records of the
// machine's per-machine tokens, a revoked token's included, memory first, then
// the database); the shared machine token, the admin token and human sessions
// name no machine, so only their pushes (which name one) count, through the
// push time. It is shown as "last contact" and is never health.
//
// # Wake event
//
// A push that changed the stored document (label, inventory or doctor
// summary) publishes cockpitapi.StreamEventFleetNodes with the machine id and
// nothing else. A byte-identical re-push refreshes inventory_received_at and
// does not publish: it can only follow a retry (a real heartbeat differs, since
// collected_at moves), and the age the board shows is derived from the time it
// last fetched.
//
// # Operator command
//
// There is no route to delete a machine. `ops-cockpit nodes forget
// <machine_id>` (Forget) removes a stored inventory on the server host, to
// free one of the maxNodes slots.
//
// # Known gaps
//
// A machine pushed with a per-machine token competes for the same maxNodes
// slots as any other: an unbound or admin token can fill them, and the
// operator frees one with Forget.
package nodes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Feature describes the node inventory and fleet nodes feature.
func Feature() feature.Feature { return newFeature(time.Now) }

func newFeature(now func() time.Time) feature.Feature {
	return feature.Feature{
		Name:         "nodes",
		Capabilities: func() []string { return []string{cockpitapi.CapabilityFleetNodes} },
		Register: func(rt *httpapi.Router, d feature.Deps) {
			h := &handler{db: d.DB, pub: d.Publisher, contacts: d.Contacts, log: d.Logger, now: now}
			if h.log == nil {
				h.log = slog.Default()
			}
			rt.HandleFunc("POST "+cockpitapi.RouteFleetNodes, auth.RequireMachine, h.push)
			rt.HandleFunc("GET "+cockpitapi.RouteFleetNodes, auth.RequireRead, h.list)
			rt.HandleFunc("GET "+cockpitapi.RouteFleetNodes+"/{machine_id}", auth.RequireRead, h.one)
		},
		Migrations: migrationsFS(),
	}
}

type handler struct {
	db       *store.DB
	pub      feature.Publisher
	contacts feature.Contacts
	log      *slog.Logger
	now      func() time.Time
}

// push implements POST /v1/fleet/nodes.
func (h *handler) push(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req cockpitapi.NodePushRequest
	if !httpapi.ReadJSON(w, r, httpapi.JSONBody{
		Max:       cockpitapi.NodePushMaxBodyBytes, // the contract's largest push; the chain's cap is larger
		ValidUTF8: true,                            // a replacement character must never be stored
		Hint:      `send one JSON object {"label":"...","inventory":{...},"doctor":{...}}`,
	}, &req) {
		return
	}

	p, _ := httpapi.PrincipalFrom(r.Context())
	id, err := auth.BindMachine(p, req.Inventory.MachineID)
	if err != nil {
		bindingRefused(w, err)
		return
	}
	req.Inventory.MachineID = id
	if ref := normalize(&req); ref != nil {
		httpapi.WriteError(w, http.StatusBadRequest, ref.msg, ref.hint)
		return
	}
	stored, size, err := encode(id, &req, h.now())
	if err != nil {
		h.log.Error("nodes: encode a validated push", "err", err)
		httpapi.WriteError(w, http.StatusInternalServerError, "internal server error", "")
		return
	}
	if size > maxNodeBytes {
		tooLarge(w, "this machine's document would be "+strconv.Itoa(size)+" bytes as served")
		return
	}

	changed, err := put(r.Context(), h.db, stored)
	switch {
	case errors.Is(err, errTooManyNodes):
		httpapi.WriteError(w, http.StatusConflict, "this server stores no more machines",
			"it keeps at most "+strconv.Itoa(maxNodes)+" machines; the operator frees a slot with: ops-cockpit nodes forget <machine_id>")
		return
	case err != nil:
		httpapi.WriteDatabaseError(w, h.log, "nodes: push", err)
		return
	}
	if changed && h.pub != nil {
		h.pub.Publish(cockpitapi.StreamEventFleetNodes, id) // the type and the id, never content
	}
	w.WriteHeader(http.StatusNoContent)
}

// bindingRefused answers a BindMachine error with a fixed message that names
// the rule and repeats neither the body's machine id nor the token's.
func bindingRefused(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, auth.ErrMachineMismatch):
		httpapi.WriteError(w, http.StatusForbidden, "this token may write only its own machine",
			"send the machine id the token was issued for, or leave inventory.machine_id out")
	case errors.Is(err, auth.ErrMachineWriteForbidden):
		httpapi.WriteError(w, http.StatusForbidden, "this credential may not write machine data", "")
	case errors.Is(err, auth.ErrMachineIDInvalid):
		httpapi.WriteError(w, http.StatusBadRequest, "inventory.machine_id is missing or not valid",
			"name the machine in inventory.machine_id: "+auth.MachineIDRule)
	default:
		httpapi.WriteError(w, http.StatusInternalServerError, "internal server error", "")
	}
}

func tooLarge(w http.ResponseWriter, what string) {
	httpapi.WriteError(w, http.StatusRequestEntityTooLarge, "node document too large",
		what+"; the limit for one machine is "+strconv.Itoa(maxNodeBytes)+" bytes")
}

// encode builds the stored row from a validated push, and measures the node
// the server would serve from it (with the longest times it would carry).
func encode(id string, req *cockpitapi.NodePushRequest, at time.Time) (row, int, error) {
	inv, err := json.Marshal(req.Inventory)
	if err != nil {
		return row{}, 0, err
	}
	out := row{machineID: id, label: req.Label, inventory: string(inv), receivedAt: at.UTC().Truncate(time.Millisecond)}
	if req.Doctor != nil {
		doc, err := json.Marshal(req.Doctor)
		if err != nil {
			return row{}, 0, err
		}
		out.doctor = sql.NullString{String: string(doc), Valid: true}
	}
	node, err := toNode(out, time.Time{})
	if err != nil {
		return row{}, 0, err
	}
	served, err := json.Marshal(node)
	return out, len(served), err
}

// list implements GET /v1/fleet/nodes.
func (h *handler) list(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rows, err := list(r.Context(), h.db)
	if err != nil {
		h.readFailed(w, "list", err)
		return
	}
	contacts, err := h.lastContacts(r.Context())
	if err != nil {
		h.readFailed(w, "contacts", err)
		return
	}
	nodes := make([]cockpitapi.Node, 0, len(rows))
	stored := make(map[string]bool, len(rows))
	for _, rw := range rows {
		n, err := toNode(rw, contacts[rw.machineID].At)
		if err != nil {
			h.readFailed(w, "decode", err)
			return
		}
		nodes = append(nodes, n)
		stored[rw.machineID] = true
	}
	for id, c := range contacts { // machines that hold a live token, have made contact and never pushed
		if !stored[id] && c.Active {
			nodes = append(nodes, cockpitapi.Node{MachineID: id, LastSeen: stamp3339(c.At)})
		}
	}
	// Every node, stored or contact-only, in one order: byte-wise by machine_id.
	slices.SortFunc(nodes, func(a, b cockpitapi.Node) int { return strings.Compare(a.MachineID, b.MachineID) })
	httpapi.WriteJSON(w, http.StatusOK, cockpitapi.NodeListResponse{Nodes: nodes})
}

// one implements GET /v1/fleet/nodes/{machine_id}.
func (h *handler) one(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("machine_id")
	if !auth.ValidMachineID(id) {
		notFound(w)
		return
	}
	rw, ok, err := get(r.Context(), h.db, id)
	if err != nil {
		h.readFailed(w, "get", err)
		return
	}
	contacts, err := h.lastContacts(r.Context())
	if err != nil {
		h.readFailed(w, "contacts", err)
		return
	}
	c := contacts[id]
	if !ok && !c.Active {
		notFound(w)
		return
	}
	if !ok {
		httpapi.WriteJSON(w, http.StatusOK, cockpitapi.Node{MachineID: id, LastSeen: stamp3339(c.At)})
		return
	}
	n, err := toNode(rw, c.At)
	if err != nil {
		h.readFailed(w, "decode", err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, n)
}

func notFound(w http.ResponseWriter) {
	httpapi.WriteError(w, http.StatusNotFound, "no such machine", "")
}

// readFailed answers a read whose database work failed, with the answer every
// lane gives (httpapi.WriteDatabaseError): 503 with Retry-After when the
// database was busy or the request's context ended, else 500.
func (h *handler) readFailed(w http.ResponseWriter, op string, err error) {
	httpapi.WriteDatabaseError(w, h.log, "nodes: "+op, err)
}

func (h *handler) lastContacts(ctx context.Context) (map[string]feature.Contact, error) {
	if h.contacts == nil {
		return nil, nil
	}
	return h.contacts.LastContacts(ctx)
}

// toNode builds the wire Node of a stored row; contact is the machine's
// latest authenticated contact, zero when none is known. last_seen is the
// later of it and the push.
func toNode(rw row, contact time.Time) (cockpitapi.Node, error) {
	n := cockpitapi.Node{
		MachineID:           rw.machineID,
		Label:               rw.label,
		LastSeen:            stamp3339(laterOf(contact, rw.receivedAt)),
		InventoryReceivedAt: stamp3339(rw.receivedAt),
	}
	var inv cockpitapi.NodeInventory
	if err := json.Unmarshal([]byte(rw.inventory), &inv); err != nil {
		return cockpitapi.Node{}, err
	}
	n.Inventory = &inv
	if rw.doctor.Valid {
		var doc cockpitapi.DoctorSummary
		if err := json.Unmarshal([]byte(rw.doctor.String), &doc); err != nil {
			return cockpitapi.Node{}, err
		}
		n.Doctor = &doc
	}
	return n, nil
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// stamp3339 formats a server time as RFC 3339 in UTC, to the second.
func stamp3339(t time.Time) string { return t.UTC().Format(time.RFC3339) }
