package memory

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/hive-controls/ops-cockpit/internal/httpapi"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// # Ranking
//
// The query's words must all match (AND, OR, NOT and NEAR, which the kit's
// local search also drops, are not words). An entry whose summary (the kit's
// title) contains every word ranks ahead of every entry where it does not;
// within each of the two groups the score below orders. The title group comes
// from its own index query, limited to the page size, because BM25 measures a
// row's whole length, so a title match on a long entry would otherwise fall
// outside the candidates; the other group is the best 1,000 matches overall.
//
//	relevance = -bm25(memory_fts, 10, 4, 1, 3)        weights: summary, narrative, body, tags
//	age       = now - min(created_at, time of receipt)  a pushed date in the future counts as received
//	recency   = 1 / (1 + age_days / 30)               1 when new, 0.5 at 30 days, toward 0
//	score     = relevance * (0.8 + 0.2 * recency)
//
// Relevance decides and recency adjusts: age takes at most a fifth off a
// score, so between equal matches the newer wins and no entry is buried for
// being old (it is the kit's own local decay in a narrower band). A title hit
// is scored from the title query alone. Hits are ordered by group, score,
// newer, then id; the score returned is that number, so it never increases
// within a group. Scores are relative: the same query over a larger corpus
// changes them, and tiny corpora give tiny numbers (FTS5 floors idf).
const (
	weightSummary   = 10.0
	weightNarrative = 4.0
	weightBody      = 1.0
	weightTags      = 3.0
	recencyScaleMS  = 30 * 24 * 3600 * 1000.0
	recencyFloor    = 0.8
	// candidateLimit is how many matches, best by BM25, recency may reorder.
	candidateLimit = 1000
)

// searchSQL is built once. Its placeholders, in order: the title expression,
// the repo (when filtered), the page limit (the title group's bound), the
// whole expression, the repo again, now (ms) and the page limit.
func searchSQL(withRepo bool) string {
	// The repo filter needs the entry row inside the candidate queries; without
	// it the candidates come from the index alone, which is what makes this fast.
	join, where := "", ""
	if withRepo {
		join, where = "JOIN memory_entries r ON r.seq = memory_fts.rowid ", "AND r.repo = ? "
	}
	age := "MIN(e.created_ms, e.received_ms)"
	score := fmt.Sprintf("m.rel * (%g + %g / (1.0 + MAX(0.0, ? - %s) / %.1f))", recencyFloor, 1-recencyFloor, age, recencyScaleMS)
	pick := func(name, limit string) string {
		// Equal BM25 is common (entries from one template): among them the most
		// recently received make the candidate set (seq grows with receipt).
		return fmt.Sprintf("%s AS (SELECT memory_fts.rowid AS seq, -bm25(memory_fts, %g, %g, %g, %g) AS rel "+
			"FROM memory_fts %sWHERE memory_fts MATCH ? %s"+
			"ORDER BY rel DESC, memory_fts.rowid DESC LIMIT %s)",
			name, weightSummary, weightNarrative, weightBody, weightTags, join, where, limit)
	}
	return "WITH " + pick("title", "?") + ", " + pick("cand", fmt.Sprint(candidateLimit)) + ", " +
		"m AS (SELECT seq, rel, 1 AS grp FROM title UNION ALL SELECT seq, rel, 0 FROM cand WHERE seq NOT IN (SELECT seq FROM title)) " +
		"SELECT " + columns + ", " + score + " AS score, m.grp FROM m JOIN memory_entries e ON e.seq = m.seq " +
		"ORDER BY m.grp DESC, score DESC, " + age + " DESC, e.id ASC LIMIT ?"
}

var (
	searchSQLAll  = searchSQL(false)
	searchSQLRepo = searchSQL(true)
)

// operatorWords are the words the kit's local search drops from a query
// (internal/store sanitizeFTSQuery); matching is case-sensitive, as there.
var operatorWords = map[string]bool{"AND": true, "OR": true, "NOT": true, "NEAR": true}

// errQuery is a query the server refuses (400).
type errQuery string

func (e errQuery) Error() string { return string(e) }

// queryWords turns the user's text into words, never syntax. A word is a run of letters, digits, combining marks and "_" (the
// kit's rule for its own local search); every other character, including a
// quote, "*", ":", "-", "^", parentheses, control characters and emoji,
// separates words. The uppercase words AND, OR, NOT and NEAR are dropped, as
// the kit's local search drops them, so one query means the same locally and
// on the fleet. A word with no letter or digit (just "_" or marks) is dropped.
// No word left means the search has nothing to match and answers an empty list.
func queryWords(q string) ([]string, error) {
	if len(q) > maxQueryBytes {
		return nil, errQuery(fmt.Sprintf("q is over %d bytes", maxQueryBytes))
	}
	var words []string
	seen := map[string]bool{}
	var cur strings.Builder
	hasAlnum := false
	flush := func() {
		if cur.Len() > 0 && hasAlnum {
			w := cur.String()
			if !seen[w] && !operatorWords[w] {
				seen[w] = true
				words = append(words, w)
			}
		}
		cur.Reset()
		hasAlnum = false
	}
	for _, r := range q {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur.WriteRune(r)
			hasAlnum = true
		case r == '_' || unicode.IsMark(r):
			cur.WriteRune(r)
		default: // includes utf8.RuneError for invalid bytes
			flush()
		}
	}
	flush()
	if len(words) > maxQueryTerms {
		return nil, errQuery(fmt.Sprintf("q has more than %d distinct words", maxQueryTerms))
	}
	return words, nil
}

// matchExpr is the whole-entry FTS5 expression for the words of q: each word a
// quoted phrase, ANDed. ok is false when no word is left.
func matchExpr(q string) (expr string, ok bool, err error) {
	words, err := queryWords(q)
	if err != nil || len(words) == 0 {
		return "", false, err
	}
	return quoted(words, ""), true, nil
}

// titleExpr is the expression for an entry whose summary holds every word.
// The only syntax in it is the constant column name and quotes around words
// that contain neither quotes nor anything but letters, digits, marks and "_".
func titleExpr(words []string) string { return quoted(words, "summary : ") }

func quoted(words []string, prefix string) string {
	var sb strings.Builder
	for i, w := range words {
		if i > 0 {
			sb.WriteByte(' ')
		}
		sb.WriteString(prefix)
		sb.WriteByte('"')
		sb.WriteString(w) // no '"' can be in w: it is a separator in queryWords
		sb.WriteByte('"')
	}
	return sb.String()
}

func (h *handler) search(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	qv := r.URL.Query()
	q := qv.Get(cockpitapi.QuerySearch)
	if strings.TrimSpace(q) == "" {
		httpapi.WriteError(w, http.StatusBadRequest, "q is required", "send the words to search for as ?q=...")
		return
	}
	limit := defaultLimit
	if s := strings.TrimSpace(qv.Get(cockpitapi.QueryLimit)); s != "" {
		n, err := strconv.Atoi(s)
		if errors.Is(err, strconv.ErrRange) {
			n, err = maxLimit, nil
		}
		if err != nil {
			httpapi.WriteError(w, http.StatusBadRequest, "limit is not an integer", "send limit as a whole number")
			return
		}
		switch {
		case n <= 0:
			limit = defaultLimit
		case n > maxLimit:
			limit = maxLimit
		default:
			limit = n
		}
	}
	repo := strings.TrimSpace(qv.Get(cockpitapi.QueryRepo))
	if len(repo) > cockpitapi.MemoryMaxRepoBytes {
		httpapi.WriteError(w, http.StatusBadRequest, "repo is too long", fmt.Sprintf("a repo is at most %d bytes", cockpitapi.MemoryMaxRepoBytes))
		return
	}

	words, err := queryWords(q)
	var qe errQuery
	if errors.As(err, &qe) {
		httpapi.WriteError(w, http.StatusBadRequest, string(qe), "search with fewer, shorter words")
		return
	}
	if len(words) == 0 {
		writeResults(w, nil)
		return
	}
	// A search is CPU work in proportion to the matching rows: only so many run
	// at once, one caller holds at most its share, and a search waits for a slot
	// briefly, inside its own time budget, before it is refused.
	ctx, cancel := context.WithTimeout(r.Context(), h.searchTimeout)
	defer cancel()
	release, err := h.lim.acquire(ctx, callerKey(r))
	if errors.Is(err, errBusy) {
		h.log.Warn("memory: too many searches at once; answered 503")
		httpapi.WriteUnavailable(w, searchRetryAfter, "too many searches at once", "try again in a moment")
		return
	}
	if err != nil {
		httpapi.WriteDatabaseError(w, h.log, "memory: search", err)
		return
	}
	defer release()
	if h.work != nil {
		h.work(ctx)
	}
	hits, err := h.query(ctx, words, repo, limit)
	if err != nil {
		httpapi.WriteDatabaseError(w, h.log, "memory: search", err)
		return
	}
	writeResults(w, hits)
}

// query runs the search and returns the serialized hits, best first, within
// the response budget. Each hit carries its machine's label from the node
// registry.
func (h *handler) query(ctx context.Context, words []string, repo string, limit int) ([]json.RawMessage, error) {
	hits, err := h.scan(ctx, words, repo, limit)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(hits))
	for _, ht := range hits {
		ids = append(ids, ht.MachineID)
	}
	labels, err := h.machineLabels(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]json.RawMessage, 0, len(hits))
	for _, ht := range hits {
		ht.MachineLabel = labels[ht.MachineID]
		b, err := json.Marshal(ht)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, nil
}

// scan runs the search query and returns the hits, best first, with their
// text already shortened (and copied, so the full text of an entry is not kept
// alive by the hit) and stops at the answer budget, as the answer is built:
// an entry's whole body is read for one row at a time and never held for all
// of them. The budget counts a hit as encoded without its machine label, which
// adds under a hundred bytes (a label is at most 40 characters).
// The rows are closed before it returns.
func (h *handler) scan(ctx context.Context, words []string, repo string, limit int) ([]cockpitapi.FleetMemoryHit, error) {
	now := h.now().UnixMilli()
	title, expr := titleExpr(words), quoted(words, "")
	var rows *sql.Rows
	var err error
	if repo != "" {
		rows, err = h.db.QueryContext(ctx, searchSQLRepo, title, repo, limit, expr, repo, now, limit)
	} else {
		rows, err = h.db.QueryContext(ctx, searchSQLAll, title, limit, expr, now, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cockpitapi.FleetMemoryHit
	size := 0
	for rows.Next() {
		var score float64
		var group int
		r, err := scanRow(rows, &score, &group)
		if err != nil {
			return nil, err
		}
		ht := hit(r, score)
		b, err := json.Marshal(ht)
		if err != nil {
			return nil, err
		}
		if len(out) > 0 && size+len(b) > h.answerBudget {
			break
		}
		size += len(b) + 1
		out = append(out, ht)
	}
	return out, rows.Err()
}

// machineLabels returns the registry's label of each machine id (see
// feature.Labels); with no registry wired it knows none.
func (h *handler) machineLabels(ctx context.Context, ids []string) (map[string]string, error) {
	if h.labels == nil || len(ids) == 0 {
		return nil, nil
	}
	return h.labels.MachineLabels(ctx, ids)
}

func writeResults(w http.ResponseWriter, hits []json.RawMessage) {
	var buf bytes.Buffer
	buf.WriteString(`{"results":[`)
	for i, b := range hits {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.Write(b)
	}
	buf.WriteString("]}\n")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.Bytes())
}

// hit is the contract's search hit for r, without its machine label (the
// registry's; query adds it). The narrative and body are shortened (the whole
// entry is at GET /v1/memory/{id}), and the hit says so: Truncated is set
// exactly when text was cut, never otherwise.
func hit(r row, score float64) cockpitapi.FleetMemoryHit {
	e := entryOf(r)
	narrative, cutN := clip(e.Narrative, maxHitNarrativeBytes)
	body, cutB := clip(e.Body, maxHitBodyBytes)
	return cockpitapi.FleetMemoryHit{
		ID: e.ID, OriginID: e.OriginID, ContentHash: e.ContentHash, Title: e.Title, Repo: e.Repo, Project: e.Project,
		Summary: e.Summary, Narrative: narrative, Body: body,
		TopType: e.TopType, Action: e.Action, MachineID: e.MachineID,
		CreatedAt: e.CreatedAt, Kind: e.Kind, Tags: e.Tags, Score: score,
		Truncated: cutN || cutB,
	}
}

// entryOf is the contract's entry for r, without its machine label. Title is
// the pushed summary (the kit's entry title).
func entryOf(r row) cockpitapi.MemoryEntry {
	return cockpitapi.MemoryEntry{
		ID: r.ID, OriginID: r.OriginID, ContentHash: r.ContentHash, Title: r.Summary, Repo: r.Repo,
		Summary: r.Summary, Narrative: r.Narrative, Body: r.Body, TopType: r.TopType, Action: r.Action,
		MachineID: r.MachineID,
		CreatedAt: r.CreatedAt, Kind: r.Kind, Tags: r.Tags,
	}
}

// clip shortens s to at most max bytes, at a character boundary, and reports
// whether it cut anything. A cut text is a copy: a slice of s would keep the
// whole of s alive for as long as the hit is held.
func clip(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return strings.Clone(s[:max]), true
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	id := r.PathValue("id")
	if !validEntryID(id) {
		httpapi.WriteError(w, http.StatusNotFound, "no such memory entry", "")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), readTimeout)
	defer cancel()
	e, err := getByID(ctx, h.db, id)
	if errors.Is(err, sql.ErrNoRows) {
		httpapi.WriteError(w, http.StatusNotFound, "no such memory entry", "ids are exact; there is no prefix match")
		return
	}
	if err != nil {
		httpapi.WriteDatabaseError(w, h.log, "memory: get", err)
		return
	}
	entry := entryOf(e)
	labels, err := h.machineLabels(ctx, []string{e.MachineID})
	if err != nil {
		httpapi.WriteDatabaseError(w, h.log, "memory: get", err)
		return
	}
	entry.MachineLabel = labels[e.MachineID]
	httpapi.WriteJSON(w, http.StatusOK, entry)
}
