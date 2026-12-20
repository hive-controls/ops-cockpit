package nodes

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// # The size budget
//
// One budget bounds every response and every push. A push body is capped at
// cockpitapi.NodePushMaxBodyBytes, 96 KiB (98,304 bytes): the contract's
// number for the largest push a client may send and every conforming server
// must accept (it is below the whole-request cap, cockpitapi.MaxRequestBytes,
// so this route applies its own). The server stores at most maxNodes
// machines (32). A node is served from a push, so it is at most maxNodeBytes:
// the body cap plus nodeEnvelope for what the server adds (the two server
// times and their keys); the node the server would serve is measured and a
// push over that is refused, whatever the body looked like. A list answer is
// therefore at most maxListBytes, derived from those: a little over 3 MiB,
// well under the 4 MiB the kit's client reads.
//
// Machines that only made contact are not stored and are not in this budget:
// each is up to 181 bytes of a list (measured at the longest machine id), one
// per active token, and tokens are issued only by the operator.
const (
	maxNodes = 32
	// nodeEnvelope is the room a served node has over the push it came from.
	nodeEnvelope = 512
	maxNodeBytes = cockpitapi.NodePushMaxBodyBytes + nodeEnvelope
	// listEnvelope is {"nodes":[ ]} and the encoder's newline, rounded up.
	listEnvelope = 16
	maxListBytes = maxNodes*(maxNodeBytes+1) + listEnvelope // 1: the comma between nodes
)

// Per-field bounds that still add something next to the budget.
const (
	// maxChecks bounds a doctor check list, and with it the summary counts.
	maxChecks = 256
	// maxNameRunes bounds a repository slug and an overlay name (the kit's
	// own cap is 100).
	maxNameRunes = 128
	// maxURLBytes bounds the update check's release URL.
	maxURLBytes = 512
)

// The one document and summary version this server understands. Another
// version is refused rather than stored half-understood.
const (
	supportedInventoryVersion = 1
	supportedDoctorSchema     = 1
)

// # The privacy boundary: every string field has a closed shape
//
// The pushed form carries no absolute local path and no free text (ADR-0007
// Decision 6), and the server holds the line whatever a client sends: every
// string of the contract's push types is in the table below, with the shape
// it must have, and a value outside its shape refuses the whole push (400),
// naming the field and never the value. Nothing but a repository slug or an
// overlay name is free-form, and those refuse everything that could carry a
// path or hide text. A test walks the contract types and fails when a string
// field is missing from the table, so a field added to the contract cannot
// be stored unchecked. inventory.machine_id is the one string not here: the
// token's binding decides it (auth.BindMachine, auth.ValidMachineID).
//
// The shapes come from what the shipped kit sends (ops-kit internal/daemon
// inventory and internal/doctor), with room for a development build:
//
//	field                                   shape
//	label                                   the kit's label: 1-40 of A-Z a-z 0-9 . _ -, not "." or ".."
//	inventory.opskit_version                version token (v0.1.0, dev, v0.1.0-rc1-4-g283bfbd-dirty)
//	inventory.commit                        "none" (the kit's default) or 4-64 lower-case hex (git's short or full hash)
//	inventory.os, inventory.arch            lower-case token (linux, windows, amd64, arm64)
//	inventory.collected_at                  RFC 3339 timestamp
//	inventory.update_check.checked_at       RFC 3339 timestamp
//	inventory.update_check.current_version  version token
//	inventory.update_check.latest_version   version token
//	inventory.update_check.release_url      https://<releaseHosts>/<token segments>, no port, query, fragment or credentials
//	inventory.overlays[].name               name (below)
//	inventory.overlays[].head_commit        lower-case hex, 4-64
//	inventory.repos[].slug                  name (below)
//	inventory.repos[].projection            lower-case token (local, committed, claude)
//	inventory.repos[].updated_at            RFC 3339 timestamp
//	doctor.generated_at                     RFC 3339 timestamp
//	doctor.checks[].id                      lower-case id (cockpit.node_push, harness.claude)
//	doctor.checks[].status                  pass, warn, fail or skip (the contract's DoctorStatus*)
//	doctor.checks[].mechanism               absent, present-inert, armed or live (the contract's Mechanism*), or empty
//
// A name is 1-128 characters, valid UTF-8, with no control or format
// character (Unicode categories Cc and Cf: U+202E, U+2066, U+200B...), no
// replacement character, none of "/", "\" or ":", and is not "." or "..".
// Timestamps are rewritten to UTC.

// rule is the shape of one field. norm returns the value to store (a
// timestamp is rewritten) and whether it is acceptable; desc says what is
// accepted, for the hint, and is never the value.
type rule struct {
	optional bool // an empty value is accepted
	desc     string
	norm     func(string) (string, bool)
}

// shape is the table of the privacy boundary. A key is the field's JSON path,
// "[]" standing for an array element.
var shape = map[string]rule{
	"label":                                  labelRule(),
	"inventory.opskit_version":               pattern(true, "a version such as v0.1.0 or dev", versionToken),
	"inventory.commit":                       pattern(true, `none, or 4 to 64 lower-case hex digits`, `^(none|[0-9a-f]{4,64})$`),
	"inventory.os":                           pattern(false, "lower-case letters and digits, such as linux", lowerToken),
	"inventory.arch":                         pattern(false, "lower-case letters and digits, such as amd64", lowerToken),
	"inventory.collected_at":                 timestamp(false),
	"inventory.update_check.checked_at":      timestamp(false),
	"inventory.update_check.current_version": pattern(true, "a version such as v0.1.0", versionToken),
	"inventory.update_check.latest_version":  pattern(true, "a version such as v0.2.0", versionToken),
	"inventory.update_check.release_url":     releaseURL(true),
	"inventory.overlays[].name":              nameRule(false),
	"inventory.overlays[].head_commit":       pattern(true, "4 to 64 lower-case hex digits", `^[0-9a-f]{4,64}$`),
	"inventory.repos[].slug":                 nameRule(false),
	"inventory.repos[].projection":           pattern(true, "lower-case letters, digits, _ and - (up to 32)", `^[a-z][a-z0-9_-]{0,31}$`),
	"inventory.repos[].updated_at":           timestamp(true),
	"doctor.generated_at":                    timestamp(false),
	"doctor.checks[].id":                     pattern(false, "lower-case letters, digits and . _ - (up to 64), such as cockpit.node_push", `^[a-z0-9][a-z0-9._-]{0,63}$`),
	"doctor.checks[].status": oneOf(false, cockpitapi.DoctorStatusPass, cockpitapi.DoctorStatusWarn,
		cockpitapi.DoctorStatusFail, cockpitapi.DoctorStatusSkip),
	"doctor.checks[].mechanism": oneOf(true, cockpitapi.MechanismAbsent, cockpitapi.MechanismPresentInert,
		cockpitapi.MechanismArmed, cockpitapi.MechanismLive),
}

const (
	// versionToken: v0.1.0, 0.1.0, dev, v0.1.0-rc1-4-g283bfbd-dirty, 1.2.3+build.5
	versionToken = `^[A-Za-z0-9][A-Za-z0-9._+~-]{0,63}$`
	lowerToken   = `^[a-z0-9][a-z0-9_]{0,31}$`
)

func pattern(optional bool, desc, expr string) rule {
	re := regexp.MustCompile(expr)
	return rule{optional: optional, desc: desc, norm: func(s string) (string, bool) { return s, re.MatchString(s) }}
}

func oneOf(optional bool, values ...string) rule {
	return rule{optional: optional, desc: "one of " + strings.Join(values, ", "), norm: func(s string) (string, bool) {
		for _, v := range values {
			if s == v {
				return s, true
			}
		}
		return s, false
	}}
}

func timestamp(optional bool) rule {
	return rule{optional: optional, desc: "an RFC 3339 timestamp", norm: func(s string) (string, bool) {
		if len(s) > 64 {
			return s, false
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return s, false
		}
		return t.UTC().Format(time.RFC3339Nano), true
	}}
}

// releaseHosts are the hosts a release URL may have. It mirrors the kit's
// update check (ops-kit internal/daemon/updatecheck.go, daemonReleaseHTMLHosts):
// the kit sends nothing else, so the server accepts nothing else.
var releaseHosts = []string{"github.com", "api.github.com"}

var pathSegment = regexp.MustCompile(`^[A-Za-z0-9._+~-]+$`)

// releaseURL accepts https://<one of releaseHosts>/<segment>[/<segment>...]
// and nothing else: no port, query, fragment, credentials or escape, and
// every segment a token (letters, digits and . _ - + ~) other than "." and
// "..". The URL is checked as the text it is, not parsed, so there is no
// second reading of it.
func releaseURL(optional bool) rule {
	return rule{optional: optional, desc: "https://github.com/<path of letters, digits and . _ - + ~> (up to 512 bytes)", norm: func(s string) (string, bool) {
		rest, ok := strings.CutPrefix(s, "https://")
		if !ok || len(s) > maxURLBytes {
			return s, false
		}
		parts := strings.Split(rest, "/")
		if len(parts) < 2 || !slices.Contains(releaseHosts, parts[0]) {
			return s, false
		}
		for _, seg := range parts[1:] {
			if !pathSegment.MatchString(seg) || seg == "." || seg == ".." {
				return s, false
			}
		}
		return s, true
	}}
}

func labelRule() rule {
	label := pattern(true, "1 to 40 of A-Z a-z 0-9 . _ -, and not . or ..", `^[A-Za-z0-9._-]{1,40}$`)
	return rule{optional: true, desc: label.desc, norm: func(s string) (string, bool) {
		_, ok := label.norm(s)
		return s, ok && s != "." && s != ".."
	}}
}

func nameRule(optional bool) rule {
	return rule{optional: optional, desc: `1 to 128 characters without "/", "\" or ":", control or format characters (except U+200C and U+200D), and not "." or ".."`,
		norm: func(s string) (string, bool) {
			ok := s != "." && s != ".." && utf8.ValidString(s) && utf8.RuneCountInString(s) <= maxNameRunes &&
				!strings.ContainsAny(s, `/\:`) && !strings.ContainsRune(s, utf8.RuneError) && !hasHiddenText(s)
			return s, ok
		}}
}

// The name rule, for a kit author to copy. A repository slug or an overlay
// name is refused when it:
//   - is empty, or "." or "..", or longer than 128 characters;
//   - is not valid UTF-8, or contains U+FFFD (the replacement character);
//   - contains "/", "\" or ":" (a path separator or a drive colon);
//   - contains a control character (Unicode category Cc);
//   - contains a format character (category Cf) other than U+200C (zero width
//     non-joiner, ordinary Persian and other spelling) and U+200D (zero width
//     joiner, which builds emoji sequences). So bidirectional controls
//     (U+202A-U+202E, U+2066-U+2069), the zero width space U+200B, the word
//     joiner U+2060, the byte order mark U+FEFF, the soft hyphen U+00AD and
//     the tag characters (U+E0000-U+E007F) stay refused.
//
// A kit that applies the same rule can skip one such name and push the rest,
// rather than lose the whole push to a 400.
func hasHiddenText(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || (unicode.Is(unicode.Cf, r) && r != '\u200c' && r != '\u200d') {
			return true
		}
	}
	return false
}

// refusal is a push refused for its content (400). A message names the
// field, never the value it held.
type refusal struct {
	msg  string
	hint string
}

func bad(format string, args ...any) *refusal {
	return &refusal{msg: fmt.Sprintf(format, args...)}
}

func (r *refusal) with(hint string) *refusal { r.hint = hint; return r }

// check applies the table's rule for field to v and returns the value to
// store. i is the array index for a field with "[]", otherwise ignored.
func check(field string, i int, v string) (string, *refusal) {
	r, ok := shape[field]
	if !ok {
		panic("nodes: no shape for " + field) // a code error; the coverage test keeps the table whole
	}
	shown := strings.Replace(field, "[]", fmt.Sprintf("[%d]", i), 1)
	if v == "" {
		if r.optional {
			return "", nil
		}
		return "", bad("%s is required", shown).with("expected " + r.desc)
	}
	out, ok := r.norm(v)
	if !ok {
		return "", bad("%s is not valid", shown).with("expected " + r.desc)
	}
	return out, nil
}

// normalize validates req, whose inventory machine id the caller has bound,
// and rewrites its timestamps to UTC. On success req holds exactly the
// fields of the contract types and nothing else: that is all the decoder
// kept, and every string in it has passed the table.
func normalize(req *cockpitapi.NodePushRequest) *refusal {
	var r *refusal
	str := func(field string, i int, p *string) bool {
		*p, r = check(field, i, *p)
		return r == nil
	}
	if !str("label", 0, &req.Label) {
		return r
	}
	inv := &req.Inventory
	if inv.Version != supportedInventoryVersion {
		return bad("inventory.version is %d; this server understands version %d", inv.Version, supportedInventoryVersion).
			with(fmt.Sprintf("this server does not understand inventory version %d: upgrade the Cockpit server, or the kit if it is the older, so both speak the same version", inv.Version))
	}
	for _, f := range []struct {
		field string
		p     *string
	}{
		{"inventory.opskit_version", &inv.OpskitVersion}, {"inventory.commit", &inv.Commit},
		{"inventory.os", &inv.OS}, {"inventory.arch", &inv.Arch}, {"inventory.collected_at", &inv.CollectedAt},
	} {
		if !str(f.field, 0, f.p) {
			return r
		}
	}
	if uc := inv.UpdateCheck; uc != nil {
		for _, f := range []struct {
			field string
			p     *string
		}{
			{"inventory.update_check.checked_at", &uc.CheckedAt}, {"inventory.update_check.current_version", &uc.CurrentVersion},
			{"inventory.update_check.latest_version", &uc.LatestVersion}, {"inventory.update_check.release_url", &uc.ReleaseURL},
		} {
			if !str(f.field, 0, f.p) {
				return r
			}
		}
	}
	for i := range inv.Overlays {
		o := &inv.Overlays[i]
		if !str("inventory.overlays[].name", i, &o.Name) || !str("inventory.overlays[].head_commit", i, &o.HeadCommit) {
			return r
		}
	}
	for i := range inv.Repos {
		rp := &inv.Repos[i]
		if !str("inventory.repos[].slug", i, &rp.Slug) || !str("inventory.repos[].projection", i, &rp.Projection) ||
			!str("inventory.repos[].updated_at", i, &rp.UpdatedAt) {
			return r
		}
	}
	if d := req.Doctor; d != nil {
		return normalizeDoctor(d)
	}
	return nil
}

func normalizeDoctor(d *cockpitapi.DoctorSummary) *refusal {
	if d.SchemaVersion != supportedDoctorSchema {
		return bad("doctor.schema_version is %d; this server understands version %d", d.SchemaVersion, supportedDoctorSchema).
			with(fmt.Sprintf("this server does not understand doctor schema %d: upgrade the Cockpit server, or the kit if it is the older", d.SchemaVersion))
	}
	var r *refusal
	if d.GeneratedAt, r = check("doctor.generated_at", 0, d.GeneratedAt); r != nil {
		return r
	}
	c := d.Summary
	for _, f := range []struct {
		field string
		n     int
	}{{"total", c.Total}, {"pass", c.Pass}, {"warn", c.Warn}, {"fail", c.Fail}, {"skip", c.Skip}} {
		if f.n < 0 || f.n > maxChecks {
			return bad("doctor.summary.%s is out of range (0 to %d)", f.field, maxChecks)
		}
	}
	if len(d.Checks) > maxChecks {
		return bad("doctor.checks has %d entries; the limit is %d", len(d.Checks), maxChecks)
	}
	for i := range d.Checks {
		ck := &d.Checks[i]
		if ck.ID, r = check("doctor.checks[].id", i, ck.ID); r != nil {
			return r
		}
		if ck.Status, r = check("doctor.checks[].status", i, ck.Status); r != nil {
			return r
		}
		if ck.Mechanism, r = check("doctor.checks[].mechanism", i, ck.Mechanism); r != nil {
			return r
		}
	}
	return nil
}
