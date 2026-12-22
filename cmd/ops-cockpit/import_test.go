package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-cockpit/internal/retention"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Every fixture here is invented: machine ids, projects and text.

const importMachine = "m-import-01"

func importCmd(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), append([]string{"import"}, args...), noenv, &out, &errb)
	return code, out.String(), errb.String()
}

// freshDB makes an empty database in a new data directory.
func freshDB(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	db, err := app.OpenStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	return dir
}

// exportBytes is a valid export file of rows, each marshalled as it is.
func exportBytes(t *testing.T, kind string, rows []any) []byte {
	t.Helper()
	var body bytes.Buffer
	for _, r := range rows {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		body.Write(b)
		body.WriteByte('\n')
	}
	return withHeader(t, kind, len(rows), body.Bytes())
}

// withHeader puts a correct header (count n, the checksum of body) in front
// of body.
func withHeader(t *testing.T, kind string, n int, body []byte) []byte {
	t.Helper()
	sum := sha256.Sum256(body)
	h, err := json.Marshal(importHeader{Format: importFormat, Version: importVersion, Kind: kind, Count: n, SHA256: hex.EncodeToString(sum[:])})
	if err != nil {
		t.Fatal(err)
	}
	return append(append(h, '\n'), body...)
}

func writeFile(t *testing.T, data []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "export.jsonl")
	if err := os.WriteFile(name, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func memRow(n int) cockpitapi.MemoryPushEntry {
	id := fmt.Sprintf("imp:entry-%04d", n)
	return cockpitapi.MemoryPushEntry{
		ID: id, OriginID: id, ContentHash: fmt.Sprintf("hash-%04d", n), MachineID: importMachine, MachineLabel: "bench-label",
		Summary: fmt.Sprintf("Invented summary number %d", n), Narrative: "An invented narrative for a test.",
		Body: fmt.Sprintf("Invented body %d about kettles and lanterns.", n), Repo: "sample-repo",
		TopType: "memory", Subtype: "decision", Action: "decision", Tags: []string{"sample", "invented"},
		CreatedAt: "2021-03-04T05:06:07Z",
	}
}

func busRow(n int) cockpitapi.BusEnvelope {
	return cockpitapi.BusEnvelope{
		ID: fmt.Sprintf("imp-msg-%04d", n), FromProject: "sender", ToProject: "arena", MachineID: importMachine,
		FromAgent: "agent-a", Kind: "note", Subject: fmt.Sprintf("Invented subject %d", n),
		Body: "An invented message body.", CreatedAt: "2021-03-04T05:06:07Z", Status: "unread",
	}
}

// snapshot is every column of every row of table, in order: two equal
// snapshots mean the table did not change.
func snapshot(t *testing.T, dir, table string) string {
	t.Helper()
	db, err := app.OpenExistingStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT * FROM ` + table + ` ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	var out strings.Builder
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "%v\n", vals)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func count(t *testing.T, dir, table string) int {
	t.Helper()
	return strings.Count(snapshot(t, dir, table), "\n")
}

func execSQL(t *testing.T, dir, q string, args ...any) {
	t.Helper()
	db, err := app.OpenExistingStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Unguarded().Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// TestImportMemoryDryRunApplyRepeatVerify: a dry run writes nothing; --apply
// inserts every row; a second --apply changes nothing at all (the table is
// identical, every row unchanged); --verify passes, and fails, naming the
// field and the line, once one stored row is changed.
func TestImportMemoryDryRunApplyRepeatVerify(t *testing.T) {
	dir := freshDB(t)
	file := writeFile(t, exportBytes(t, kindMemory, []any{memRow(1), memRow(2), memRow(3)}))

	code, out, errOut := importCmd(t, file, "--data-dir", dir)
	if code != 0 || !strings.Contains(out, "3 memory rows") || !strings.Contains(out, "Dry run, nothing was written. An import would make: 3 inserted, 0 unchanged, 0 rejected.") {
		t.Fatalf("dry run: %d\n%s\n%s", code, out, errOut)
	}
	if n := count(t, dir, "memory_entries"); n != 0 {
		t.Fatalf("the dry run stored %d entries", n)
	}
	if code, out, errOut = importCmd(t, file, "--data-dir", dir, "--apply"); code != 0 || !strings.Contains(out, "Imported: 3 inserted, 0 unchanged, 0 rejected.") {
		t.Fatalf("apply: %d\n%s\n%s", code, out, errOut)
	}
	before := snapshot(t, dir, "memory_entries") + snapshot(t, dir, "memory_fts")
	if strings.Count(before, "\n") != 6 {
		t.Fatalf("want 3 entries and 3 index rows:\n%s", before)
	}
	if code, out, _ = importCmd(t, file, "--data-dir", dir, "--apply"); code != 0 || !strings.Contains(out, "Imported: 0 inserted, 3 unchanged, 0 rejected.") {
		t.Fatalf("second apply: %d\n%s", code, out)
	}
	if after := snapshot(t, dir, "memory_entries") + snapshot(t, dir, "memory_fts"); after != before {
		t.Fatalf("the second apply changed the tables:\nbefore\n%s\nafter\n%s", before, after)
	}
	if code, out, _ = importCmd(t, file, "--data-dir", dir, "--verify"); code != 0 || !strings.Contains(out, "Verified: 3 rows match the database, 0 do not.") {
		t.Fatalf("verify: %d\n%s", code, out)
	}
	execSQL(t, dir, `UPDATE memory_entries SET body = 'changed by the test' WHERE id = ?`, memRow(2).ID)
	code, out, _ = importCmd(t, file, "--data-dir", dir, "--verify")
	if code != 1 || !strings.Contains(out, "2 rows match the database, 1 do not") || !strings.Contains(out, "differs in body (lines 3)") {
		t.Fatalf("verify after a change: %d\n%s", code, out)
	}
	if strings.Contains(out, "changed by the test") || strings.Contains(out, "kettles") {
		t.Fatalf("verify printed row content:\n%s", out)
	}
	execSQL(t, dir, `DELETE FROM memory_entries WHERE id = ?`, memRow(3).ID)
	if code, out, _ = importCmd(t, file, "--data-dir", dir, "--verify"); code != 1 || !strings.Contains(out, "no stored entry has this id (lines 4)") {
		t.Fatalf("verify after a delete: %d\n%s", code, out)
	}
}

// TestImportBusDryRunApplyRepeatVerify: the same for the bus, and an open
// message arrives unread, unclaimed and not read, with its own created_at
// and the import's received_at.
func TestImportBusDryRunApplyRepeatVerify(t *testing.T) {
	dir := freshDB(t)
	claimed := busRow(2)
	claimed.Status, claimed.ClaimedBy, claimed.ClaimedAt, claimed.LeaseUntil, claimed.ReadAt, claimed.Attempts =
		"in_progress", "agent-b", "2021-03-04T06:00:00Z", "2021-03-04T07:00:00Z", "2021-03-04T06:00:00Z", 2
	file := writeFile(t, exportBytes(t, kindBus, []any{busRow(1), claimed}))

	if code, out, errOut := importCmd(t, file, "--data-dir", dir); code != 0 || !strings.Contains(out, "An import would make: 2 inserted") {
		t.Fatalf("dry run: %d\n%s\n%s", code, out, errOut)
	}
	if n := count(t, dir, "bus_messages"); n != 0 {
		t.Fatalf("the dry run stored %d messages", n)
	}
	start := time.Now().UTC().Truncate(time.Second)
	if code, out, errOut := importCmd(t, file, "--data-dir", dir, "--apply"); code != 0 || !strings.Contains(out, "Imported: 2 inserted, 0 unchanged, 0 rejected.") {
		t.Fatalf("apply: %d\n%s\n%s", code, out, errOut)
	}
	db, err := app.OpenExistingStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var status, claimedBy, created, received string
	var readAt, leaseUntil any
	var attempts int
	if err := db.QueryRow(`SELECT status, claimed_by, read_at, lease_until, attempts, created_at, received_at FROM bus_messages WHERE id = ?`, claimed.ID).
		Scan(&status, &claimedBy, &readAt, &leaseUntil, &attempts, &created, &received); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	rec, _ := time.Parse(time.RFC3339, received)
	if status != "unread" || claimedBy != "" || readAt != nil || leaseUntil != nil || attempts != 0 || created != "2021-03-04T05:06:07Z" || rec.Before(start) {
		t.Fatalf("stored: status %q claimed_by %q read_at %v lease %v attempts %d created %q received %q", status, claimedBy, readAt, leaseUntil, attempts, created, received)
	}
	before := snapshot(t, dir, "bus_messages")
	if code, out, _ := importCmd(t, file, "--data-dir", dir, "--apply"); code != 0 || !strings.Contains(out, "Imported: 0 inserted, 2 unchanged, 0 rejected.") {
		t.Fatalf("second apply: %d\n%s", code, out)
	}
	if after := snapshot(t, dir, "bus_messages"); after != before {
		t.Fatalf("the second apply changed the table:\n%s\n%s", before, after)
	}
	if code, out, _ := importCmd(t, file, "--data-dir", dir, "--verify"); code != 0 || !strings.Contains(out, "2 rows match") {
		t.Fatalf("verify: %d\n%s", code, out)
	}
	execSQL(t, dir, `UPDATE bus_messages SET subject = 'changed', to_agent = 'someone' WHERE id = ?`, busRow(1).ID)
	if code, out, _ := importCmd(t, file, "--data-dir", dir, "--verify"); code != 1 || !strings.Contains(out, "the stored message differs in subject, to_agent (lines 2)") {
		t.Fatalf("verify after a change: %d\n%s", code, out)
	}
}

// TestImportRefusesTheWholeFile: each broken file is refused before anything
// is written, also with --apply, and the reason never repeats file content.
func TestImportRefusesTheWholeFile(t *testing.T) {
	good, _ := json.Marshal(memRow(1))
	good2, _ := json.Marshal(memRow(2))
	body := append(append(append([]byte{}, good...), '\n'), append(good2, '\n')...)
	sum := sha256.Sum256(body)
	header := func(format string, version int, kind string, n int, hash string) []byte {
		b, _ := json.Marshal(importHeader{Format: format, Version: version, Kind: kind, Count: n, SHA256: hash})
		return append(b, '\n')
	}
	okHash := hex.EncodeToString(sum[:])
	withRow := func(row string) []byte {
		// A valid first row, then row, under a correct header.
		b := append(append(append([]byte{}, good...), '\n'), row...)
		return withHeader(t, kindMemory, 2, append(b, '\n'))
	}
	for _, c := range []struct {
		name string
		data []byte
		want string
	}{
		{"unknown format", append(header("other-format", 1, kindMemory, 2, okHash), body...), "format is not"},
		{"unknown version", append(header(importFormat, 2, kindMemory, 2, okHash), body...), "version 2 is not one"},
		{"unknown kind", append(header(importFormat, 1, "rooms", 2, okHash), body...), "kind must be"},
		{"count too high", append(header(importFormat, 1, kindMemory, 3, okHash), body...), "says 3 rows and the file has 2"},
		{"count too low", append(header(importFormat, 1, kindMemory, 1, okHash), body...), "says 1 rows and the file has 2"},
		{"wrong checksum", append(header(importFormat, 1, kindMemory, 2, strings.Repeat("0", 64)), body...), "checksum does not match"},
		{"uppercase checksum", append(header(importFormat, 1, kindMemory, 2, strings.ToUpper(okHash)), body...), "checksum does not match"},
		{"header not an object", append([]byte("[1,2]\n"), body...), "line 1 is not the header"},
		{"header unknown field", append([]byte(`{"format":"ops-cockpit-import","version":1,"kind":"memory","count":2,"sha256":"`+okHash+`","extra":1}`+"\n"), body...), "line 1 is not the header"},
		{"header missing field", append([]byte(`{"format":"ops-cockpit-import","version":1,"kind":"memory","count":2}`+"\n"), body...), "field sha256 is missing"},
		{"header count a string", append([]byte(`{"format":"ops-cockpit-import","version":1,"kind":"memory","count":"2","sha256":"`+okHash+`"}`+"\n"), body...), "line 1 is not the header"},
		{"empty file", nil, "line 1 is not the header"},
		{"unknown field in a row", withRow(`{"id":"imp:x","machine_id":"m-1","summary":"s","surplus":"x"}`), "line 3: a field the format does not have"},
		{"field in another case", withRow(`{"id":"imp:x","machine_id":"m-1","Summary":"s"}`), "line 3: a field the format does not have"},
		{"field twice", withRow(`{"id":"imp:x","machine_id":"m-1","summary":"s","summary":"t"}`), "line 3: field summary appears twice"},
		{"field of the wrong type", withRow(`{"id":"imp:x","machine_id":"m-1","summary":"s","tags":"one"}`), "line 3: field tags has the wrong type"},
		{"an array", withRow(`["imp:x"]`), "line 3: not one JSON object"},
		{"a string", withRow(`"imp:x"`), "line 3: not one JSON object"},
		{"an empty line", withRow(``), "line 3: not one JSON object"},
		{"two objects on a line", withRow(`{"id":"imp:x"} {"id":"imp:y"}`), "line 3: not one JSON object: data after the object"},
		{"cut off", withRow(`{"id":"imp:x","summary":"s`), "line 3: not one JSON object"},
		{"not JSON", withRow(`id=imp:x`), "line 3: not one JSON object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := freshDB(t)
			file := writeFile(t, c.data)
			for _, mode := range [][]string{nil, {"--apply"}, {"--verify"}} {
				code, out, errOut := importCmd(t, append([]string{file, "--data-dir", dir}, mode...)...)
				if code != 1 || !strings.Contains(errOut, "the file is refused, nothing was written") || !strings.Contains(errOut, c.want) {
					t.Fatalf("%v: %d\nout: %s\nerr: %s\nwant %q", mode, code, out, errOut, c.want)
				}
				if strings.Contains(errOut, "surplus") || strings.Contains(errOut, "Summary") || strings.Contains(errOut, "kettles") {
					t.Fatalf("the refusal repeats file content: %s", errOut)
				}
			}
			if n := count(t, dir, "memory_entries"); n != 0 {
				t.Fatalf("a refused file stored %d entries", n)
			}
		})
	}
}

// TestImportRejectsMemoryRowsByReason: every rule a memory row can break
// rejects that row alone, with its reason and line; the good rows are stored
// and the command exits 1. Nothing is cut to fit.
func TestImportRejectsMemoryRowsByReason(t *testing.T) {
	dir := freshDB(t)
	// A stored entry that the file's row 13 conflicts with.
	if code, out, errOut := importCmd(t, writeFile(t, exportBytes(t, kindMemory, []any{memRow(90)})), "--data-dir", dir, "--apply"); code != 0 {
		t.Fatalf("seed: %d %s %s", code, out, errOut)
	}
	mut := func(n int, f func(*cockpitapi.MemoryPushEntry)) cockpitapi.MemoryPushEntry {
		e := memRow(n)
		f(&e)
		return e
	}
	rows := []struct {
		row    cockpitapi.MemoryPushEntry
		reason string // "" for a row that is stored
	}{
		{memRow(1), ""},
		{mut(2, func(e *cockpitapi.MemoryPushEntry) { e.ID = "has space" }), "id is missing or invalid"},
		{mut(3, func(e *cockpitapi.MemoryPushEntry) { e.ID = "search" }), `the id "search" is reserved`},
		{mut(4, func(e *cockpitapi.MemoryPushEntry) { e.MachineID = "" }), "machine_id is missing or not valid"},
		{mut(5, func(e *cockpitapi.MemoryPushEntry) { e.MachineID = "bad machine" }), "machine_id is missing or not valid"},
		{mut(6, func(e *cockpitapi.MemoryPushEntry) {
			e.Body = strings.Repeat("b", cockpitapi.MemoryMaxBodyBytes+1)
		}), fmt.Sprintf("field body is over %d bytes", cockpitapi.MemoryMaxBodyBytes)},
		{mut(7, func(e *cockpitapi.MemoryPushEntry) {
			e.Tags = make([]string, cockpitapi.MemoryMaxTags+1)
			for i := range e.Tags {
				e.Tags[i] = "t"
			}
		}), fmt.Sprintf("tags are over %d entries", cockpitapi.MemoryMaxTags)},
		{mut(8, func(e *cockpitapi.MemoryPushEntry) {
			e.Tags = []string{strings.Repeat("t", cockpitapi.MemoryMaxTagBytes+1)}
		}), "a tag is over"},
		{mut(9, func(e *cockpitapi.MemoryPushEntry) { e.Summary = "nul\x00here" }), "field summary contains a NUL character"},
		{mut(10, func(e *cockpitapi.MemoryPushEntry) { e.Summary, e.Narrative, e.Body = " ", "", "\n" }), "the entry has no content"},
		{memRow(11), ""},
		{mut(11, func(e *cockpitapi.MemoryPushEntry) { e.Body = "other" }), duplicateReason},
		{mut(90, func(e *cockpitapi.MemoryPushEntry) { e.Body = "another body" }), "conflict: an entry with this id is stored with other content"},
		{mut(14, func(e *cockpitapi.MemoryPushEntry) { e.CreatedAt = strings.Repeat("9", 65) }), "field created_at is over 64 bytes"},
		{memRow(90), ""}, // also a duplicate of line 14: rejected as one
	}
	var in []any
	for _, r := range rows {
		in = append(in, r.row)
	}
	rows[len(rows)-1].reason = duplicateReason
	file := writeFile(t, exportBytes(t, kindMemory, in))
	before := snapshot(t, dir, "memory_entries")
	for _, mode := range []string{"", "--apply"} {
		args := []string{file, "--data-dir", dir}
		if mode != "" {
			args = append(args, mode)
		}
		code, out, errOut := importCmd(t, args...)
		if code != 1 || !strings.Contains(out, "2 inserted, 0 unchanged, 13 rejected.") {
			t.Fatalf("%q: %d\n%s\n%s", mode, code, out, errOut)
		}
		for i, r := range rows {
			if r.reason == "" {
				continue
			}
			line := fmt.Sprint(i + 2)
			found := false
			for _, l := range strings.Split(out, "\n") {
				if strings.Contains(l, r.reason) && (strings.Contains(l, "lines "+line+")") || strings.Contains(l, "lines "+line+",") || strings.Contains(l, ", "+line+",") || strings.Contains(l, ", "+line+")")) {
					found = true
				}
			}
			if !found {
				t.Errorf("%q: line %s is not rejected with %q:\n%s", mode, line, r.reason, out)
			}
		}
		if strings.Contains(out, "kettles") || strings.Contains(out, "another body") || strings.Contains(out, "bbbb") {
			t.Fatalf("the output repeats row content:\n%s", out)
		}
		if mode == "" {
			if after := snapshot(t, dir, "memory_entries"); after != before {
				t.Fatal("the dry run changed the table")
			}
		}
	}
	if n := count(t, dir, "memory_entries"); n != 3 {
		t.Fatalf("stored %d entries, want the seed and the two good rows", n)
	}
	// The conflicting row did not overwrite the stored entry.
	if code, out, _ := importCmd(t, writeFile(t, exportBytes(t, kindMemory, []any{memRow(90)})), "--data-dir", dir, "--verify"); code != 0 {
		t.Fatalf("the stored entry changed: %s", out)
	}
}

// TestImportRejectsBusRowsByReason: the same for the bus.
func TestImportRejectsBusRowsByReason(t *testing.T) {
	dir := freshDB(t)
	if code, out, errOut := importCmd(t, writeFile(t, exportBytes(t, kindBus, []any{busRow(90)})), "--data-dir", dir, "--apply"); code != 0 {
		t.Fatalf("seed: %d %s %s", code, out, errOut)
	}
	mut := func(n int, f func(*cockpitapi.BusEnvelope)) cockpitapi.BusEnvelope {
		e := busRow(n)
		f(&e)
		return e
	}
	rows := []struct {
		row    cockpitapi.BusEnvelope
		reason string
	}{
		{busRow(1), ""},
		{mut(2, func(e *cockpitapi.BusEnvelope) {
			e.Status, e.ClaimedBy, e.CompletedAt = "done", "agent-b", "2021-03-05T00:00:00Z"
		}), notOpen},
		{mut(3, func(e *cockpitapi.BusEnvelope) {
			e.Status, e.ClaimedBy, e.CompletedAt = "failed", "agent-b", "2021-03-05T00:00:00Z"
		}), notOpen},
		{mut(4, func(e *cockpitapi.BusEnvelope) { e.Status = "" }), notOpen},
		{mut(5, func(e *cockpitapi.BusEnvelope) { e.Status = "archived" }), notOpen},
		{mut(6, func(e *cockpitapi.BusEnvelope) { e.MachineID = "" }), "machine_id is missing or not valid"},
		{mut(7, func(e *cockpitapi.BusEnvelope) { e.ID = "has space" }), "id is required and must match the identifier rule"},
		{mut(8, func(e *cockpitapi.BusEnvelope) { e.ToProject = "" }), "to_project is required"},
		{mut(9, func(e *cockpitapi.BusEnvelope) { e.FromAgent = "two words" }), "from_agent must match the identifier rule"},
		{mut(10, func(e *cockpitapi.BusEnvelope) { e.Subject = " " }), "subject is required"},
		{mut(11, func(e *cockpitapi.BusEnvelope) { e.Body = strings.Repeat("b", cockpitapi.BusMaxBodyBytes+1) }), fmt.Sprintf("body is over %d bytes", cockpitapi.BusMaxBodyBytes)},
		{mut(12, func(e *cockpitapi.BusEnvelope) { e.Kind = "bell\x07" }), "kind must be plain text"},
		{mut(13, func(e *cockpitapi.BusEnvelope) { e.CreatedAt = "yesterday" }), "created_at must be an RFC 3339 time"},
		{mut(14, func(e *cockpitapi.BusEnvelope) { e.FromSession = "tab\there" }), "from_session must be plain text"},
		{mut(90, func(e *cockpitapi.BusEnvelope) { e.Body = "another body" }), "conflict: a message with this id is stored with other content"},
		{mut(1, func(e *cockpitapi.BusEnvelope) { e.Body = "another body" }), duplicateReason},
		{busRow(16), ""},
	}
	var in []any
	for _, r := range rows {
		in = append(in, r.row)
	}
	file := writeFile(t, exportBytes(t, kindBus, in))
	code, out, errOut := importCmd(t, file, "--data-dir", dir, "--apply")
	if code != 1 || !strings.Contains(out, "Imported: 2 inserted, 0 unchanged, 15 rejected.") {
		t.Fatalf("%d\n%s\n%s", code, out, errOut)
	}
	for i, r := range rows {
		if r.reason == "" {
			continue
		}
		line := fmt.Sprint(i + 2)
		ok := false
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(l, r.reason) && (strings.Contains(l, " "+line+")") || strings.Contains(l, " "+line+",")) {
				ok = true
			}
		}
		if !ok {
			t.Errorf("line %s is not rejected with %q:\n%s", line, r.reason, out)
		}
	}
	if strings.Contains(out, "another body") || strings.Contains(out, "bbbb") {
		t.Fatalf("the output repeats row content:\n%s", out)
	}
	if n := count(t, dir, "bus_messages"); n != 3 {
		t.Fatalf("stored %d messages, want 3", n)
	}
}

const notOpen = "status must be unread or in_progress"

// TestImportUsage: the usage errors, a missing database (nothing created)
// and a missing file.
func TestImportUsage(t *testing.T) {
	dir := freshDB(t)
	file := writeFile(t, exportBytes(t, kindBus, []any{busRow(1)}))
	if code, _, errOut := importCmd(t, file, "--data-dir", dir, "--apply", "--verify"); code != 2 || !strings.Contains(errOut, "together") {
		t.Fatalf("--apply --verify: %d %s", code, errOut)
	}
	if code, _, _ := importCmd(t, "--data-dir", dir); code != 2 {
		t.Fatalf("no file: %d", code)
	}
	if code, _, _ := importCmd(t, file, file, "--data-dir", dir); code != 2 {
		t.Fatalf("two files: %d", code)
	}
	if code, out, _ := importCmd(t, "help"); code != 0 || !strings.Contains(out, "ops-cockpit import <file>") {
		t.Fatalf("help: %d %s", code, out)
	}
	empty := t.TempDir()
	if code, _, errOut := importCmd(t, file, "--data-dir", empty, "--apply"); code != 1 || !strings.Contains(errOut, "no database") {
		t.Fatalf("no database: %d %s", code, errOut)
	}
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatalf("import created %d files in an empty data directory", len(entries))
	}
	if code, _, errOut := importCmd(t, filepath.Join(empty, "missing.jsonl"), "--data-dir", dir); code != 1 || !strings.Contains(errOut, "read the export file") {
		t.Fatalf("missing file: %d %s", code, errOut)
	}
}

// TestImportStopsBetweenWholeBatches: a run that stops in the middle leaves
// whole batches only, and a second run finishes the rest.
func TestImportStopsBetweenWholeBatches(t *testing.T) {
	dir := freshDB(t)
	var in []any
	for i := 0; i < 1200; i++ {
		in = append(in, memRow(i))
	}
	file := writeFile(t, exportBytes(t, kindMemory, in))
	restore := beforeImportBatch
	beforeImportBatch = func(n int) error {
		if n == 2 {
			return errors.New("an injected failure of the third batch")
		}
		return nil
	}
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"import", file, "--data-dir", dir, "--apply"}, noenv, &out, &errb)
	beforeImportBatch = restore
	var inserted, unchanged, rejected int
	if _, err := fmt.Sscanf(out.String()[strings.Index(out.String(), "Imported: "):], "Imported: %d inserted, %d unchanged, %d rejected.", &inserted, &unchanged, &rejected); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if code != 1 || inserted < importFirstBatch || inserted >= 1200 || !strings.Contains(errb.String(), fmt.Sprintf("%d rows not done", 1200-inserted)) || !strings.Contains(errb.String(), "injected failure") {
		t.Fatalf("%d\n%s\n%s", code, out.String(), errb.String())
	}
	if n := count(t, dir, "memory_entries"); n != inserted {
		t.Fatalf("stored %d entries, want the %d of the two whole batches", n, inserted)
	}
	want := fmt.Sprintf("Imported: %d inserted, %d unchanged, 0 rejected.", 1200-inserted, inserted)
	if code, out, errOut := importCmd(t, file, "--data-dir", dir, "--apply"); code != 0 || !strings.Contains(out, want) {
		t.Fatalf("second run: %d\n%s\n%s", code, out, errOut)
	}
}

// TestBatchesAreSizedByTime: a batch is sized to take about the target at
// the last batch's pace, grows at most twofold, and stays within 1 and the
// most rows.
func TestBatchesAreSizedByTime(t *testing.T) {
	for _, c := range []struct {
		n    int
		took time.Duration
		want int
	}{
		{50, importBatchTarget / 10, 100},  // fast: doubles
		{400, importBatchTarget / 10, 500}, // never over the most
		{500, 2 * importBatchTarget, 250},  // slow: halves
		{500, importBatchTarget, 500},      // on target: stays
		{1, 10 * importBatchTarget, 1},     // never under one
		{50, 0, 100},                       // no time measured: doubles
	} {
		if got := nextBatchRows(c.n, c.took); got != c.want {
			t.Errorf("nextBatchRows(%d, %v) = %d, want %d", c.n, c.took, got, c.want)
		}
	}
}

// TestImportedRowsSurviveRetention: with retention on, an entry and a
// message that were created long ago survive a pass, because retention
// counts from the import; and a creation time in the future does not trip
// the clock guard, which reads only the server's own times.
func TestImportedRowsSurviveRetention(t *testing.T) {
	dir := freshDB(t)
	old, future := memRow(1), memRow(2)
	old.CreatedAt, future.CreatedAt = "2001-01-01T00:00:00Z", "2999-01-01T00:00:00Z"
	oldMsg, futureMsg := busRow(1), busRow(2)
	oldMsg.CreatedAt, futureMsg.CreatedAt = "2001-01-01T00:00:00Z", "2999-01-01T00:00:00Z"
	for _, f := range [][]byte{exportBytes(t, kindMemory, []any{old, future}), exportBytes(t, kindBus, []any{oldMsg, futureMsg})} {
		if code, out, errOut := importCmd(t, writeFile(t, f), "--data-dir", dir, "--apply"); code != 0 {
			t.Fatalf("import: %d %s %s", code, out, errOut)
		}
	}
	db, err := app.OpenExistingStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ages := config.Retention{"bus": 7, "memory": 7}
	results, err := retention.Pass(context.Background(), db, app.RetentionKinds(), ages, retention.At{Cut: time.Now()}, retention.ByCommand)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Skipped != "" || r.Err != nil || r.Tally.Rows != 0 {
			t.Fatalf("%s: skipped %q err %v removed %d", r.Kind, r.Skipped, r.Err, r.Tally.Rows)
		}
	}
	var entries, messages int
	_ = db.QueryRow(`SELECT COUNT(*) FROM memory_entries`).Scan(&entries)
	_ = db.QueryRow(`SELECT COUNT(*) FROM bus_messages`).Scan(&messages)
	if entries != 2 || messages != 2 {
		t.Fatalf("after a pass: %d entries, %d messages", entries, messages)
	}
	// The same entry stored with its old date as the server's time is gone
	// after a pass: the test can tell.
	if _, err := db.Unguarded().Exec(`UPDATE memory_entries SET updated_ms = ? WHERE id = ?`, time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(), old.ID); err != nil {
		t.Fatal(err)
	}
	results, err = retention.Pass(context.Background(), db, app.RetentionKinds(), ages, retention.At{Cut: time.Now()}, retention.ByCommand)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Kind == "memory" && r.Tally.Rows != 1 {
			t.Fatalf("the control: memory removed %d, want 1", r.Tally.Rows)
		}
	}
}

// server is a real ops-cockpit server on a loopback port, for the tests that
// need the routes. Its tokens are made at run time.
type server struct {
	t             *testing.T
	base          string
	read, machine string
	cancel        context.CancelFunc
	ended         chan struct{}
	err           error
	client        *http.Client
	stopOnce      sync.Once
}

func randomToken(t *testing.T) string {
	t.Helper()
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func startServer(t *testing.T, dir string) *server {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	s := &server{t: t, base: "http://" + addr, read: randomToken(t), machine: randomToken(t), ended: make(chan struct{}),
		client: &http.Client{Timeout: 10 * time.Second}}
	cfg := config.Config{
		Listen: addr, DataDir: dir, Mode: cockpitapi.MetaModeFleet, PublicOrigin: s.base,
		ReadToken: config.Secret(s.read), MachineToken: config.Secret(s.machine),
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime,
		Sources: map[string]string{"READ_TOKEN": config.SourceEnvironment, "MACHINE_TOKEN": config.SourceEnvironment},
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	go func() {
		s.err = app.Run(ctx, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), "test")
		close(s.ended)
	}()
	t.Cleanup(s.stop)
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-s.ended:
			t.Fatalf("the server stopped: %v", s.err)
		default:
		}
		if resp, err := s.client.Get(s.base + "/healthz"); err == nil {
			resp.Body.Close()
			return s
		}
		if time.Now().After(deadline) {
			t.Fatal("the server did not start")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s *server) stop() {
	s.stopOnce.Do(func() {
		s.cancel()
		select {
		case <-s.ended:
		case <-time.After(15 * time.Second):
			s.t.Error("the server did not stop")
		}
	})
}

// call makes one request and returns the status and body; it reports a
// transport error as status 0 so it may run off the test goroutine.
func (s *server) call(method, path, bearer string, body any) (int, string) {
	code, _, b := s.callHeader(method, path, bearer, body)
	return code, b
}

// callHeader is call that also returns the response's headers (nil with
// status 0).
func (s *server) callHeader(method, path, bearer string, body any) (int, http.Header, string) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err.Error()
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, s.base+path, rd)
	if err != nil {
		return 0, nil, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// TestImportedRowsAreServedLikeAnyOther: with the server running, an
// imported entry is found by the search route by a phrase of its body and a
// rejected row's phrase is not found; an imported message is listed, read,
// claimed and completed through the routes like any other.
func TestImportedRowsAreServedLikeAnyOther(t *testing.T) {
	dir := freshDB(t)
	s := startServer(t, dir)
	good, rejected := memRow(1), memRow(2)
	good.Body = "The quorlix vantabend phrase lives here."
	rejected.Body = "The plimsorrow gadabout phrase lives here."
	rejected.MachineID = ""
	msg := busRow(1)
	for _, f := range [][]byte{exportBytes(t, kindMemory, []any{good, rejected}), exportBytes(t, kindBus, []any{msg})} {
		if code, out, errOut := importCmd(t, writeFile(t, f), "--data-dir", dir, "--apply"); code > 1 || strings.Contains(errOut, "stopped") {
			t.Fatalf("import: %d %s %s", code, out, errOut)
		}
	}
	search := func(q string) string {
		code, body := s.call("GET", cockpitapi.RouteMemorySearch+"?q="+url.QueryEscape(q), s.read, nil)
		if code != 200 {
			t.Fatalf("search %q: %d %s", q, code, body)
		}
		return body
	}
	if body := search("quorlix vantabend"); !strings.Contains(body, good.ID) {
		t.Fatalf("the imported entry is not found: %s", body)
	}
	if body := search("plimsorrow"); strings.Contains(body, rejected.ID) || strings.Contains(body, "plimsorrow") {
		t.Fatalf("the rejected row is found: %s", body)
	}
	if code, body := s.call("GET", cockpitapi.RouteMemory+"/"+url.PathEscape(good.ID), s.read, nil); code != 200 || !strings.Contains(body, "quorlix") {
		t.Fatalf("read: %d %s", code, body)
	}
	if code, body := s.call("GET", cockpitapi.RouteBusMessages+"?to_project=arena", s.read, nil); code != 200 || !strings.Contains(body, msg.ID) {
		t.Fatalf("list: %d %s", code, body)
	}
	if code, body := s.call("POST", cockpitapi.RouteBusRead, s.machine, cockpitapi.BusReadRequest{IDs: []string{msg.ID}}); code != 200 {
		t.Fatalf("read: %d %s", code, body)
	}
	if code, body := s.call("POST", cockpitapi.RouteBusClaim, s.machine, cockpitapi.BusClaimRequest{ID: msg.ID, Agent: "agent-c"}); code != 200 || !strings.Contains(body, `"claimed":1`) {
		t.Fatalf("claim: %d %s", code, body)
	}
	if code, body := s.call("POST", cockpitapi.RouteBusComplete, s.machine, cockpitapi.BusCompleteRequest{ID: msg.ID, Agent: "agent-c", Outcome: "done"}); code != 200 {
		t.Fatalf("complete: %d %s", code, body)
	}
	if code, body := s.call("GET", cockpitapi.RouteBusMessages+"?to_project=arena&include_read=true", s.read, nil); code != 200 || !strings.Contains(body, `"status":"done"`) {
		t.Fatalf("after complete: %d %s", code, body)
	}
}

// TestImportBesideARunningServer: 2,000 rows of each kind are imported while
// two machines push and send to the running server. The import holds the
// database's write lock in short batches, and a server write waits for it
// only for its own budget, so on a slow host a request can be told to retry:
// the contract's busy answer (503 with Retry-After), which writes nothing. The
// test holds the server to what a machine relies on: every answer is 2xx or
// that busy answer; a request told to retry is sent again after Retry-After,
// the way the kit does, and then succeeds; every row a machine sent is
// stored, and so is every imported row; and only a few requests are told to
// retry.
func TestImportBesideARunningServer(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 4,000 rows")
	}
	dir := freshDB(t)
	s := startServer(t, dir)
	var mem, msgs []any
	for i := 0; i < 2000; i++ {
		e := memRow(i)
		e.Body = strings.Repeat("Invented filler text for size. ", 30) + fmt.Sprint(i)
		mem = append(mem, e)
		msgs = append(msgs, busRow(i))
	}
	memFile, busFile := writeFile(t, exportBytes(t, kindMemory, mem)), writeFile(t, exportBytes(t, kindBus, msgs))

	// liveTries bounds the sends of one live row: the first and its retries.
	const liveTries = 5
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var sent, toldToRetry, storedOnRetry, gaveUp atomic.Int64
	var wrong, firstGaveUp atomic.Value // the first answer that is neither 2xx nor the busy answer; the first row never stored
	var mu sync.Mutex
	acked := map[string]map[string]bool{"memory_entries": {}, "bus_messages": {}} // table -> ids answered 2xx
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				if wrong.Load() != nil {
					return
				}
				id := fmt.Sprintf("live-%d-%d", w, n)
				route, table, body := cockpitapi.RouteMemory, "memory_entries", any([]cockpitapi.MemoryPushEntry{{ID: id, MachineID: "m-live", Summary: "live push"}})
				if n%2 == 1 {
					route, table, body = cockpitapi.RouteBusMessages, "bus_messages", []cockpitapi.BusEnvelope{{ID: id, ToProject: "arena", MachineID: "m-live", Subject: "live send"}}
				}
				sent.Add(1)
				for try := 1; ; try++ {
					code, h, resp := s.callHeader("POST", route, s.machine, body)
					if code/100 == 2 {
						if try > 1 {
							storedOnRetry.Add(1)
						}
						mu.Lock()
						acked[table][id] = true
						mu.Unlock()
						break
					}
					if err := busyAnswer(code, h, resp); err != nil {
						wrong.CompareAndSwap(nil, fmt.Sprintf("%s %s, send %d: %v", route, id, try, err))
						return
					}
					if try == 1 {
						toldToRetry.Add(1)
					}
					if try == liveTries {
						gaveUp.Add(1)
						firstGaveUp.CompareAndSwap(nil, id)
						break
					}
					time.Sleep(time.Duration(httpapi.BusyRetryAfterSeconds) * time.Second) // what busyAnswer checked Retry-After against
				}
			}
		}(w)
	}
	batches := 0
	restore := beforeImportBatch
	beforeImportBatch = func(int) error { batches++; return nil }
	defer func() { beforeImportBatch = restore }()
	began := time.Now()
	for _, f := range []string{memFile, busFile} {
		if code, out, errOut := importCmd(t, f, "--data-dir", dir, "--apply"); code != 0 || !strings.Contains(out, "Imported: 2000 inserted, 0 unchanged, 0 rejected.") {
			close(stop)
			wg.Wait()
			t.Fatalf("import: %d\n%s\n%s", code, out, errOut)
		}
	}
	took := time.Since(began)
	close(stop)
	wg.Wait()
	t.Logf("imported 4,000 rows in %v (%d batches) beside %d live requests; %d were told to retry (503), %d of them stored on a retry",
		took.Round(time.Millisecond), batches, sent.Load(), toldToRetry.Load(), storedOnRetry.Load())
	if w := wrong.Load(); w != nil {
		t.Fatalf("a live request got an answer other than 2xx or the busy answer: %v", w)
	}
	if sent.Load() == 0 {
		t.Fatal("no request ran during the import")
	}
	// At most 5% of the live requests may be told to retry. The worst seen on
	// a slow CI runner was 2.5% (14 of 555); a fast host sees none. The bound
	// catches an import that starves the server's writes: batches that hold
	// the lock too long, or no room for the server between them.
	if n, all := toldToRetry.Load(), sent.Load(); n*20 > all {
		t.Fatalf("%d of %d live requests (more than 5%%) were told to retry during the import", n, all)
	}
	if n := gaveUp.Load(); n > 0 {
		t.Fatalf("%d live rows were told to retry %d times and never stored; the first: %v", n, liveTries, firstGaveUp.Load())
	}

	// Every live row answered 2xx is stored, and no other live row is.
	db, err := app.OpenExistingStore(context.Background(), dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for table, want := range acked {
		rows, err := db.Query(`SELECT id FROM ` + table + ` WHERE id LIKE 'live-%'`)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			got[id] = true
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		for id := range want {
			if !got[id] {
				t.Fatalf("%s: live row %s was answered 2xx but is not stored (%d answered, %d stored)", table, id, len(want), len(got))
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: %d live rows stored, %d answered 2xx", table, len(got), len(want))
		}
	}
	if code, out, _ := importCmd(t, memFile, "--data-dir", dir, "--verify"); code != 0 {
		t.Fatalf("verify memory: %s", out)
	}
	if code, out, _ := importCmd(t, busFile, "--data-dir", dir, "--verify"); code != 0 {
		t.Fatalf("verify bus: %s", out)
	}
}

// busyAnswer reports why an answer is not the server's one busy answer: 503,
// Retry-After httpapi.BusyRetryAfterSeconds, and the shared error and hint.
func busyAnswer(code int, h http.Header, body string) error {
	var eb cockpitapi.ErrorBody
	_ = json.Unmarshal([]byte(body), &eb)
	if code != http.StatusServiceUnavailable || h.Get("Retry-After") != strconv.Itoa(httpapi.BusyRetryAfterSeconds) ||
		eb.Error != "the server's database is busy" || eb.Hint != "try again in a moment" {
		return fmt.Errorf("%d, Retry-After %q, body %s", code, h.Get("Retry-After"), body)
	}
	return nil
}

// TestTheDocumentedExampleImports: the example file in docs/reference.md
// ("Import") is a valid export file whose rows all import.
func TestTheDocumentedExampleImports(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, ok := strings.Cut(string(doc), "```jsonl\n")
	example, _, ok2 := strings.Cut(after, "```")
	if !ok || !ok2 {
		t.Fatal("docs/reference.md has no jsonl example")
	}
	dir := freshDB(t)
	code, out, errOut := importCmd(t, writeFile(t, []byte(strings.ReplaceAll(example, "\r\n", "\n"))), "--data-dir", dir, "--apply")
	if code != 0 || !strings.Contains(out, "Imported: 2 inserted, 0 unchanged, 0 rejected.") {
		t.Fatalf("%d\n%s\n%s", code, out, errOut)
	}
}
