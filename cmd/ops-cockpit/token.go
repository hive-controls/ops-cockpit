package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"text/tabwriter"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

const tokenUsage = `Usage:
  ops-cockpit token issue --machine-id <id> [--data-dir <dir>] [--token-pepper-file <file>]
  ops-cockpit token list [--json] [--data-dir <dir>] [--token-pepper-file <file>]
  ops-cockpit token revoke <token-id> [--data-dir <dir>]
  ops-cockpit token revoke --all [--data-dir <dir>]

Per-machine tokens (machine tier, bound to one machine_id). The commands open
the data directory's database directly and may run while the server runs:
an issued or revoked token is in effect for the server's next request. Run
them as the same OS user as the server, with the same data directory.
issue creates the database when there is none; list and revoke open an
existing database only and fail, creating nothing, when the data directory
has none. issue prints the token once, on stdout, and nothing else there; it needs the
same token pepper as serve. list and revoke need no pepper; list never
prints a token. revoke --all revokes every token and releases the recorded
pepper: the recovery when the pepper is lost.`

// runToken dispatches the token subcommands. Exit status: 0 done, 1 failed,
// 2 usage.
func runToken(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, tokenUsage)
		return 2
	}
	verb, rest := args[0], args[1:]
	fs := flag.NewFlagSet("token "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, tokenUsage) }
	loadStore := config.BindStoreFlags(fs, getenv)
	var machineID string
	var asJSON, all bool
	switch verb {
	case "issue":
		fs.StringVar(&machineID, "machine-id", "", "the machine the token is bound to")
	case "list":
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "revoke":
		fs.BoolVar(&all, "all", false, "revoke every token and release the recorded token pepper")
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, tokenUsage)
		return 0
	default:
		fmt.Fprintf(stderr, "ops-cockpit token: unknown command %q\n%s\n", verb, tokenUsage)
		return 2
	}
	// Flags may follow the positional token id of revoke.
	var positional []string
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
	settings, err := loadStore()
	if uerr := config.UnsetTokenEnv(); uerr != nil {
		fmt.Fprintf(stderr, "ops-cockpit token: %v\n", uerr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit token %s: %v\n", verb, err)
		return 2
	}
	switch {
	case verb == "issue" && (machineID == "" || len(positional) > 0):
		fmt.Fprintln(stderr, "ops-cockpit token issue: give --machine-id and nothing else")
		return 2
	case verb == "issue" && !auth.ValidMachineID(machineID):
		fmt.Fprintf(stderr, "ops-cockpit token issue: machine_id %q is not valid\n", machineID)
		return 2
	case verb == "list" && len(positional) > 0:
		fmt.Fprintln(stderr, "ops-cockpit token list: takes no arguments")
		return 2
	case verb == "revoke" && all && len(positional) != 0:
		fmt.Fprintln(stderr, "ops-cockpit token revoke: --all takes no token id")
		return 2
	case verb == "revoke" && !all && len(positional) != 1:
		fmt.Fprintln(stderr, "ops-cockpit token revoke: give exactly one token id (see token list), or --all")
		return 2
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, w := range settings.Warnings {
		log.Warn(w)
	}
	// issue starts the database when there is none (the first token may come
	// before the first serve); list and revoke only read or change what is
	// there, so a mistyped --data-dir is an error and no file is created.
	var db *store.DB
	if verb == "issue" {
		db, err = app.OpenStore(ctx, settings.DataDir, log)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit token %s: %v\n", verb, err)
			return 1
		}
	} else {
		var ok bool
		if db, ok = openExisting(ctx, "token "+verb, settings.DataDir, log, stderr); !ok {
			return 1
		}
	}
	defer db.Close()
	store := session.NewTokenStore(db)

	switch verb {
	case "issue":
		tokens, err := session.OpenTokens(ctx, db, settings.DataDir, settings.TokenPepper, settings.PepperSource)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit token issue: %v\n", err)
			return 1
		}
		rec, token, err := tokens.Issue(ctx, machineID)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit token issue: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, token)
		fmt.Fprintf(stderr, "issued %s for machine %s. Store the token now under that machine's secret ref; it is not shown again.\n", rec.ID, rec.MachineID)
	case "list":
		list, err := store.List(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit token list: %v\n", err)
			return 1
		}
		if asJSON {
			if list == nil {
				list = []session.MachineToken{}
			}
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(list)
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tMACHINE_ID\tCREATED\tLAST_USED\tREVOKED")
		for _, t := range list {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.ID, t.MachineID, stamp(t.CreatedAt), stamp(t.LastUsedAt), stamp(t.RevokedAt))
		}
		_ = tw.Flush()
	case "revoke":
		if all {
			n, err := store.RevokeAll(ctx)
			if err != nil {
				fmt.Fprintf(stderr, "ops-cockpit token revoke --all: %v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "revoked %d token(s) and released the recorded token pepper; the next serve or token issue adopts the supplied pepper or generates a new one. Issue new tokens for every machine.\n", n)
			return 0
		}
		before, err := store.List(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit token revoke: %v\n", err)
			return 1
		}
		rec, err := store.Revoke(ctx, positional[0])
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit token revoke: %v\n", err)
			return 1
		}
		already := false
		for _, b := range before {
			already = already || (b.ID == rec.ID && b.Revoked())
		}
		if already {
			fmt.Fprintf(stdout, "%s (machine %s) was already revoked at %s\n", rec.ID, rec.MachineID, stamp(rec.RevokedAt))
		} else {
			fmt.Fprintf(stdout, "revoked %s (machine %s); the server refuses it from its next request\n", rec.ID, rec.MachineID)
		}
	}
	return 0
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
}
