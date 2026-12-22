package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/bus"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/memory"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

const importUsage = `Usage:
  ops-cockpit import <file> [--data-dir <dir>] [--apply | --verify]

import reads an export file (JSON Lines, one kind of row per file: memory
entries or bus messages; docs/reference.md, "Import", has the format) into
the data directory's database.

Without --apply it writes nothing: it reads the whole file, checks every row
as the real write would (each batch is written and rolled back), and prints
what an import would do: how many rows it would insert, how many are stored
already with the same content (unchanged), and how many it would reject, by
reason. With --apply it writes. With --verify it writes nothing and compares
every row of the file with the database, field by field.

The whole file is refused, and nothing is written, when its first line is not
a header this version knows, when the row count or the checksum is wrong, when
a line is not one JSON object, or when a row has a field the format does not
have. A row that breaks a rule of the server (a limit, the id rule, a
conflict with a stored row of the same id) is rejected and counted; the other
rows go on. An import never changes a row that is stored already, and a
second run of the same file inserts nothing.

Rows are written in batches of at most 500, one transaction each, each sized
to hold the database's write lock for about a quarter of a second, with a
short pause after each so a running server's writes go first. A server write
waits for a batch only so long: on a slow disk a few may be answered "busy,
try again" (503 with Retry-After), and a machine sends those again, so
nothing is lost. The command
opens the database directly and may run while the server runs (same OS user,
same data directory; it opens an existing database and never creates one). If
it stops in the middle, every batch it wrote is whole: run it again to finish.
Make a backup first (ops-cockpit backup).

It prints ids, line numbers, counts and reasons, never row content.

Exit status: 0 every row was inserted or unchanged (or, with --verify,
matches); 1 a row was rejected, the file was refused, a row differs or is
missing (--verify), or the import failed; 2 usage.`

// Batches. A batch is one write transaction of the command's own write gate,
// with the same budget as a request's write (store.WriteTimeout). While it
// runs it holds SQLite's write lock, and a running server's writes wait for
// it on their own budget of the same length, so a batch must be short in
// time, not only in rows: on a slow host 500 rows hold the lock for longer
// than that budget. So the first batch is small, each next one is sized from
// the time the last took to take about importBatchTarget (never more than
// importBatchRows rows), and after each batch the command pauses for longer
// than SQLite's busy wait backs off (100 ms), so a server write that waits
// for the lock gets it before the next batch.
const (
	// importBatchRows is the most rows one batch writes.
	importBatchRows = 500
	// importFirstBatch is the rows of the first batch.
	importFirstBatch = 50
	// importBatchTarget is how long a batch should hold the write lock.
	importBatchTarget = 250 * time.Millisecond
	// importBatchPause is the pause after each batch.
	importBatchPause = 150 * time.Millisecond
	// importBatchBytes is the most row text (the file's bytes) one batch
	// writes; a batch always holds at least one row.
	importBatchBytes = 2 << 20
	importBusyTries  = 5
	importBusyWait   = 200 * time.Millisecond
	// importListLines is the most line numbers printed for one reason.
	importListLines = 20
)

// The file format, version 1.
const (
	importFormat  = "ops-cockpit-import"
	importVersion = 1
	kindMemory    = "memory"
	kindBus       = "bus"
)

// importHeader is the first line of an export file.
type importHeader struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	Kind    string `json:"kind"`
	Count   int    `json:"count"`
	SHA256  string `json:"sha256"`
}

// fileRefusal is why a whole file is refused.
type fileRefusal struct{ msg string }

func (r *fileRefusal) Error() string { return r.msg }

func refuseFile(format string, a ...any) error { return &fileRefusal{fmt.Sprintf(format, a...)} }

// importFile is a file that passed every whole-file check.
type importFile struct {
	kind    string
	lines   []int // the file's line number of each row
	sizes   []int // the bytes of each row's line
	memory  []cockpitapi.MemoryPushEntry
	bus     []cockpitapi.BusEnvelope
	ids     []string // each row's id, as the file has it
	rowsLen int
}

// parseImportFile checks a whole export file and decodes its rows. Every
// error it returns is a *fileRefusal.
func parseImportFile(data []byte) (*importFile, error) {
	first, rest, _ := bytes.Cut(data, []byte("\n"))
	var h importHeader
	if err := decodeStrict(first, &h, true); err != nil {
		return nil, refuseFile("line 1 is not the header of an export file: %v", err)
	}
	if h.Format != importFormat {
		return nil, refuseFile("line 1: format is not %q: this is not an export file this command reads", importFormat)
	}
	if h.Version != importVersion {
		return nil, refuseFile("line 1: version %d is not one this version of ops-cockpit reads (it reads version %d)", h.Version, importVersion)
	}
	if h.Kind != kindMemory && h.Kind != kindBus {
		return nil, refuseFile("line 1: kind must be %q or %q", kindMemory, kindBus)
	}
	if h.Count < 0 {
		return nil, refuseFile("line 1: count is negative")
	}
	sum := sha256.Sum256(rest)
	if h.SHA256 != hex.EncodeToString(sum[:]) {
		return nil, refuseFile("the checksum does not match: sha256 in line 1 is not the SHA-256 (lowercase hex) of the bytes after line 1; the file is damaged or incomplete")
	}
	var lines [][]byte
	if len(rest) > 0 {
		lines = bytes.Split(bytes.TrimSuffix(rest, []byte("\n")), []byte("\n"))
	}
	if len(lines) != h.Count {
		return nil, refuseFile("line 1 says %d rows and the file has %d", h.Count, len(lines))
	}
	f := &importFile{kind: h.Kind, rowsLen: len(lines)}
	for i, line := range lines {
		n := i + 2
		var id string
		switch h.Kind {
		case kindMemory:
			var e cockpitapi.MemoryPushEntry
			if err := decodeStrict(line, &e, false); err != nil {
				return nil, refuseFile("line %d: %v", n, err)
			}
			f.memory, id = append(f.memory, e), e.ID
		case kindBus:
			var e cockpitapi.BusEnvelope
			if err := decodeStrict(line, &e, false); err != nil {
				return nil, refuseFile("line %d: %v", n, err)
			}
			f.bus, id = append(f.bus, e), e.ID
		}
		f.lines, f.sizes, f.ids = append(f.lines, n), append(f.sizes, len(line)), append(f.ids, id)
	}
	return f, nil
}

// decodeStrict decodes one line that must be exactly one JSON object whose
// keys are all fields of v, each at most once, spelled exactly (encoding/json
// alone would match a key in any case). With all, every field must be there.
func decodeStrict(line []byte, v any, all bool) error {
	known := jsonFields(v)
	dec := json.NewDecoder(bytes.NewReader(line))
	tok, err := dec.Token()
	if d, ok := tok.(json.Delim); err != nil || !ok || d != '{' {
		return errors.New("not one JSON object")
	}
	seen := map[string]bool{}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return errors.New("not one JSON object")
		}
		key, _ := tok.(string)
		if !known[key] {
			// A key is the file's text: name the rule, not the key.
			return errors.New("a field the format does not have")
		}
		if seen[key] {
			return fmt.Errorf("field %s appears twice", key)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return errors.New("not one JSON object")
		}
	}
	if _, err := dec.Token(); err != nil {
		return errors.New("not one JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("not one JSON object: data after the object")
	}
	if all {
		for k := range known {
			if !seen[k] {
				return fmt.Errorf("field %s is missing", k)
			}
		}
	}
	if err := json.Unmarshal(line, v); err != nil {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) && te.Field != "" {
			return fmt.Errorf("field %s has the wrong type", te.Field)
		}
		return errors.New("a field has the wrong type")
	}
	return nil
}

// jsonFields is the set of JSON keys of the struct v points to.
func jsonFields(v any) map[string]bool {
	t := reflect.TypeOf(v).Elem()
	out := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if name != "" && name != "-" {
			out[name] = true
		}
	}
	return out
}

// runImport is ops-cockpit import. Exit status: 0 done, 1 failed or a row
// rejected, 2 usage.
func runImport(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, importUsage) }
	apply := fs.Bool("apply", false, "write the rows (without it import only checks and counts)")
	verify := fs.Bool("verify", false, "compare every row of the file with the database, and write nothing")
	loadStore := config.BindStoreFlags(fs, getenv)
	// Flags may follow the positional file.
	var positional []string
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			_ = config.UnsetTokenEnv()
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(positional) == 1 && positional[0] == "help" {
		fmt.Fprintln(stdout, importUsage)
		return 0
	}
	settings, err := loadStore()
	if uerr := config.UnsetTokenEnv(); uerr != nil {
		fmt.Fprintf(stderr, "ops-cockpit import: %v\n", uerr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit import: %v\n", err)
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "ops-cockpit import: give exactly one export file")
		return 2
	}
	if *apply && *verify {
		fmt.Fprintln(stderr, "ops-cockpit import: --apply and --verify together: give one")
		return 2
	}
	name := positional[0]

	data, err := os.ReadFile(name)
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit import: read the export file: %v\n", err)
		return 1
	}
	f, err := parseImportFile(data)
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit import: the file is refused, nothing was written: %v\n", err)
		return 1
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, w := range settings.Warnings {
		log.Warn(w)
	}
	db, ok := openExisting(ctx, "import", settings.DataDir, log, stderr)
	if !ok {
		return 1
	}
	defer db.Close()

	fmt.Fprintf(stdout, "Export file %s: %d %s rows; the count and the checksum match.\n", name, f.rowsLen, f.kind)
	if *verify {
		return verifyFile(ctx, db, f, stdout, stderr)
	}
	return importRows(ctx, db, f, *apply, stdout, stderr)
}

// duplicateReason is the rejection of a row whose id an earlier row of the
// same file has: an export file names each row once.
const duplicateReason = "the id is on an earlier line of the file"

// duplicates marks, for each row, whether an earlier row has its id.
func (f *importFile) duplicates() []bool {
	out := make([]bool, f.rowsLen)
	seen := map[string]bool{}
	for i, id := range f.ids {
		if id == "" {
			continue // no id: the lane rejects the row for that
		}
		out[i] = seen[id]
		seen[id] = true
	}
	return out
}

// importRows imports, or with apply false checks, every row in batches.
func importRows(ctx context.Context, db *store.DB, f *importFile, apply bool, stdout, stderr io.Writer) int {
	results := make([]feature.ImportResult, f.rowsLen)
	dup := f.duplicates()
	var todo []int // the rows to send to the lane, in file order
	for i := range results {
		if dup[i] {
			results[i] = feature.ImportResult{Outcome: feature.ImportRejected, Reason: duplicateReason}
			continue
		}
		todo = append(todo, i)
	}
	done := map[int]bool{} // rows whose batch finished
	var failure error
	batches, rows := 0, importFirstBatch
	for start := 0; start < len(todo) && failure == nil; {
		if batches > 0 {
			select {
			case <-ctx.Done():
				failure = ctx.Err()
				continue
			case <-time.After(importBatchPause):
			}
		}
		end, size := start, 0
		for end < len(todo) && end-start < rows && (end == start || size+f.sizes[todo[end]] <= importBatchBytes) {
			size += f.sizes[todo[end]]
			end++
		}
		batch := todo[start:end]
		err := beforeImportBatch(batches)
		batches++
		began := time.Now()
		var got []feature.ImportResult
		if err == nil {
			got, err = importBatch(ctx, db, f, batch, apply)
		}
		if err != nil {
			failure = err
			break
		}
		for j, i := range batch {
			results[i] = got[j]
			done[i] = true
		}
		start = end
		rows = nextBatchRows(len(batch), time.Since(began))
	}
	for i := range results {
		if dup[i] {
			done[i] = true
		}
	}

	var inserted, unchanged, rejected int
	byReason := map[string][]int{}
	for i, r := range results {
		if !done[i] {
			continue
		}
		switch r.Outcome {
		case feature.ImportInserted:
			inserted++
		case feature.ImportUnchanged:
			unchanged++
		case feature.ImportRejected:
			rejected++
			byReason[r.Reason] = append(byReason[r.Reason], f.lines[i])
		}
	}
	verb := "Imported"
	if !apply {
		verb = "Dry run, nothing was written. An import would make"
	}
	fmt.Fprintf(stdout, "%s: %d inserted, %d unchanged, %d rejected.\n", verb, inserted, unchanged, rejected)
	printByReason(stdout, "Rejected", byReason)
	if failure != nil {
		left := f.rowsLen - len(done)
		if apply {
			fmt.Fprintf(stderr, "ops-cockpit import: stopped with %d rows not done; every batch written is whole, so run the same command again to finish (rows stored already count as unchanged): %v\n", left, failure)
		} else {
			fmt.Fprintf(stderr, "ops-cockpit import: the check stopped with %d rows not looked at: %v\n", left, failure)
		}
		return 1
	}
	if !apply {
		fmt.Fprintln(stdout, "Run again with --apply to write.")
	}
	if rejected > 0 {
		return 1
	}
	return 0
}

// nextBatchRows sizes the next batch from the last one, n rows that took
// took: about importBatchTarget at the same pace, at most twice n, between
// 1 and importBatchRows rows.
func nextBatchRows(n int, took time.Duration) int {
	next := 2 * n
	if took > 0 {
		next = min(next, int(int64(n)*int64(importBatchTarget)/int64(took)))
	}
	return max(1, min(importBatchRows, next))
}

// beforeImportBatch is called with each batch's number (from 0) before the
// batch is sent; an error it returns fails that batch as a database error
// would. A test stops an import in the middle with it.
var beforeImportBatch = func(int) error { return nil }

// importBatch sends one batch to its lane, retrying a busy database a few
// times (a running server may hold the write lock).
func importBatch(ctx context.Context, db *store.DB, f *importFile, batch []int, apply bool) ([]feature.ImportResult, error) {
	var err error
	for try := 0; try < importBusyTries; try++ {
		var got []feature.ImportResult
		now := time.Now()
		switch f.kind {
		case kindMemory:
			rows := make([]cockpitapi.MemoryPushEntry, len(batch))
			for j, i := range batch {
				rows[j] = f.memory[i]
			}
			got, err = memory.Import(ctx, db, rows, now, apply)
		case kindBus:
			rows := make([]cockpitapi.BusEnvelope, len(batch))
			for j, i := range batch {
				rows[j] = f.bus[i]
			}
			got, err = bus.Import(ctx, db, rows, now, apply)
		}
		if err == nil {
			return got, nil
		}
		if !(store.IsBusy(err) || errors.Is(err, store.ErrWriteBudget)) || ctx.Err() != nil {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(importBusyWait):
		}
	}
	return nil, err
}

// verifyFile compares every row with the database.
func verifyFile(ctx context.Context, db *store.DB, f *importFile, stdout, stderr io.Writer) int {
	var got []feature.VerifyResult
	var err error
	switch f.kind {
	case kindMemory:
		got, err = memory.Verify(ctx, db, f.memory)
	case kindBus:
		got, err = bus.Verify(ctx, db, f.bus)
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit import --verify: %v\n", err)
		return 1
	}
	dup := f.duplicates()
	byProblem := map[string][]int{}
	bad := 0
	for i, r := range got {
		problem := r.Problem
		if dup[i] {
			problem = "the import rejects this row: " + duplicateReason
		}
		if problem != "" {
			bad++
			byProblem[problem] = append(byProblem[problem], f.lines[i])
		}
	}
	fmt.Fprintf(stdout, "Verified: %d rows match the database, %d do not.\n", f.rowsLen-bad, bad)
	printByReason(stdout, "Not matching", byProblem)
	if bad > 0 {
		return 1
	}
	return 0
}

// printByReason prints each reason with its count and its first line
// numbers, the largest group first.
func printByReason(w io.Writer, title string, by map[string][]int) {
	if len(by) == 0 {
		return
	}
	reasons := make([]string, 0, len(by))
	for r := range by {
		reasons = append(reasons, r)
	}
	sort.Slice(reasons, func(a, b int) bool {
		if len(by[reasons[a]]) != len(by[reasons[b]]) {
			return len(by[reasons[a]]) > len(by[reasons[b]])
		}
		return reasons[a] < reasons[b]
	})
	fmt.Fprintf(w, "%s, by reason:\n", title)
	for _, r := range reasons {
		lines := by[r]
		shown := lines
		if len(shown) > importListLines {
			shown = shown[:importListLines]
		}
		nums := make([]string, len(shown))
		for i, n := range shown {
			nums[i] = fmt.Sprint(n)
		}
		more := ""
		if len(lines) > len(shown) {
			more = fmt.Sprintf(" and %d more", len(lines)-len(shown))
		}
		fmt.Fprintf(w, "  %d  %s (lines %s%s)\n", len(lines), r, strings.Join(nums, ", "), more)
	}
}
