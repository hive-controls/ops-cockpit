package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/retention"
)

const pruneUsage = `Usage:
  ops-cockpit prune [--dry-run | --yes] [--data-dir <dir>]
                    [--retain-bus-days N] [--retain-memory-days N] [--retain-rooms-days N]

prune removes old data by the retention ages, in one pass, as the running
server does on its own timer, but only with --yes. Without --yes, or with
--dry-run, it removes nothing and prints, per kind, how many rows and how many
bytes of text a pass would remove, the oldest and newest date among them, and
what is older but kept because it is still live. It also prints the ages the
running server recorded at its start and its last pass.

A pass removes nothing when this host's clock is behind a pass already
recorded, or behind a time the server already stored: the clock ran back and
cannot count ages. prune then says so (and --yes exits 1).

The ages are the server's settings, with the same flags and variables
(OPS_COCKPIT_RETAIN_BUS_DAYS and so on), so a service's environment file gives
both the same ages. A kind with no age (0, the default) is kept for ever. An
age is at least 7 days.

  bus     a finished (done or failed) bus message, by when it finished
  memory  a memory entry, by when the server last stored a change to it
  rooms   a closed room with everything in it, by when it closed

The command opens the data directory's database directly and may run while
the server runs (same OS user, same data directory; it opens an existing
database and never creates one). Make a backup first (ops-cockpit backup).
The database file does not shrink: freed space is reused for new rows.
docs/deployment.md ("Retention") says how to shrink it.`

// runPrune is ops-cockpit prune. Exit status: 0 done, 1 failed, 2 usage.
func runPrune(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, pruneUsage) }
	dryRun := fs.Bool("dry-run", false, "count what a pass would remove, and remove nothing")
	yes := fs.Bool("yes", false, "remove what a pass removes (without it prune only counts)")
	loadStore := config.BindStoreFlags(fs, getenv)
	loadAges := config.BindRetentionFlags(fs, getenv)
	err := fs.Parse(args)
	if uerr := config.UnsetTokenEnv(); uerr != nil {
		fmt.Fprintf(stderr, "ops-cockpit prune: %v\n", uerr)
		return 1
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "ops-cockpit prune: unexpected arguments: %s\n", strings.Join(fs.Args(), " "))
		return 2
	}
	if *dryRun && *yes {
		fmt.Fprintln(stderr, "ops-cockpit prune: --dry-run and --yes together: give one")
		return 2
	}
	settings, err := loadStore()
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit prune: %v\n", err)
		return 2
	}
	ages, err := loadAges()
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit prune: %v\n", err)
		return 2
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, w := range settings.Warnings {
		log.Warn(w)
	}
	db, ok := openExisting(ctx, "prune", settings.DataDir, log, stderr)
	if !ok {
		return 1
	}
	defer db.Close()

	kinds := app.RetentionKinds()
	state, err := retention.ReadState(ctx, db)
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit prune: read the recorded state: %v\n", err)
		return 1
	}
	printServerState(stdout, kinds, state)

	now := time.Now()
	at := retention.At{Cut: now}
	if !ages.On() {
		fmt.Fprintln(stdout, "\nEvery kind is off for this command (no --retain-*-days and no OPS_COCKPIT_RETAIN_*_DAYS): nothing to look at, nothing removed.")
		return 0
	}
	if !*yes {
		results, err := retention.Survey(ctx, db, kinds, ages, at)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit prune: %v\n", err)
			return 1
		}
		if why := skipped(results); why != "" {
			fmt.Fprintf(stdout, "\nA pass at %s would skip and remove nothing: %s. Keep time sync on; once the clock is past that time, a pass runs again.\n", stampText(now), why)
		} else {
			fmt.Fprintf(stdout, "\nA pass at %s with these ages would remove:\n", stampText(now))
			printResults(stdout, kinds, results, true)
		}
		if *dryRun {
			fmt.Fprintln(stdout, "Dry run: nothing was removed.")
		} else {
			fmt.Fprintln(stdout, "Nothing was removed: run again with --yes to remove it.")
		}
		return 0
	}
	results, err := retention.Pass(ctx, db, kinds, ages, at, retention.ByCommand)
	if why := skipped(results); why != "" {
		fmt.Fprintf(stdout, "\nSkipped, nothing was removed: %s. Keep time sync on; once the clock is past that time, a pass runs again.\n", why)
		return 1
	}
	fmt.Fprintf(stdout, "\nRemoved, in a pass at %s:\n", stampText(now))
	printResults(stdout, kinds, results, false)
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit prune: the pass did not finish every kind (what is listed was removed): %v\n", err)
		return 1
	}
	return 0
}

// skipped is why the clock guard skipped a pass, or "".
func skipped(results []retention.Result) string {
	for _, r := range results {
		if r.Skipped != "" {
			return r.Skipped
		}
	}
	return ""
}

func stampText(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func printServerState(w io.Writer, kinds []feature.Retention, state map[string]retention.State) {
	var setAt time.Time
	var ages, passes []string
	var passAt time.Time
	for _, k := range kinds {
		s, ok := state[k.Kind]
		if !ok {
			continue
		}
		if !s.SetAt.IsZero() {
			setAt = s.SetAt
			ages = append(ages, k.Kind+" "+daysText(s.Days))
		}
		if !s.PassAt.IsZero() && s.PassDays > 0 {
			passAt = s.PassAt
			passes = append(passes, fmt.Sprintf("%s %d %s by %s", k.Kind, s.Removed.Rows, k.Unit, s.PassBy))
		}
	}
	if setAt.IsZero() {
		fmt.Fprintln(w, "The server has not recorded its retention settings: no server of this version has started on this database.")
	} else {
		fmt.Fprintf(w, "The server's retention, recorded when it last started (%s): %s.\n", setAt.Format(time.RFC3339), strings.Join(ages, ", "))
	}
	if passAt.IsZero() {
		fmt.Fprintln(w, "No pass has run yet.")
	} else {
		fmt.Fprintf(w, "The last pass (%s) removed: %s.\n", passAt.Format(time.RFC3339), strings.Join(passes, ", "))
	}
	for _, k := range kinds {
		if s := state[k.Kind]; s.Problem != "" {
			fmt.Fprintf(w, "A later pass (%s, by %s) did not finish %s: %s.\n", s.TriedAt.Format(time.RFC3339), s.TriedBy, k.Kind, s.Problem)
		}
	}
}

func printResults(w io.Writer, kinds []feature.Retention, results []retention.Result, survey bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if survey {
		fmt.Fprintln(tw, "kind\tage\tremoves\ttext\toldest\tnewest\tkept, still live")
	} else {
		fmt.Fprintln(tw, "kind\tage\tremoved\ttext\toldest\tnewest")
	}
	for i, r := range results {
		if r.Days == 0 {
			fmt.Fprintf(tw, "%s\toff\t-\t\t\t\n", r.Kind)
			continue
		}
		t := r.Tally
		what := fmt.Sprintf("%d %s", t.Rows, r.Unit)
		if r.Err != nil {
			what += " (then it stopped)"
		}
		if t.Inside > 0 {
			what += fmt.Sprintf(" (and %d rows in them)", t.Inside)
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", r.Kind, daysText(r.Days), what, sizeText(t.Bytes), dateText(t.Oldest), dateText(t.Newest))
		if survey {
			kept := "-"
			if k := kinds[i].Kept; k != "" {
				kept = fmt.Sprintf("%d %s", t.Kept, k)
			}
			line += "\t" + kept
		}
		fmt.Fprintln(tw, line)
	}
	_ = tw.Flush()
}

func daysText(d int) string {
	switch d {
	case 0:
		return "off"
	case 1:
		return "1 day"
	}
	return fmt.Sprintf("%d days", d)
}

func dateText(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}

func sizeText(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
