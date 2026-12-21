package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"text/tabwriter"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
)

const webPushUsage = `Usage:
  ops-cockpit web-push list [--json] [--data-dir <dir>]
  ops-cockpit web-push forget <id> [--data-dir <dir>]
  ops-cockpit web-push forget --all [--data-dir <dir>]

list shows the browsers subscribed to web push: each device's id, its push
service's host, when it was added, its state (present-inert, armed or live)
and the last failure. It never shows the endpoint's path or the browser's
keys. forget removes one device, or every one with --all: a lost phone gets
no more notifications. The browser keeps its own subscription until it is
turned off there; the server just stops sending to it. The commands open the
data directory's database directly and may run while the server runs; run
them as the same OS user as the server, with the same data directory (they
open an existing database and never create one).`

// runWebPush dispatches the web-push subcommands. Exit status: 0 done, 1
// failed, 2 usage.
func runWebPush(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, webPushUsage)
		return 2
	}
	verb, rest := args[0], args[1:]
	fs := flag.NewFlagSet("web-push "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, webPushUsage) }
	var asJSON, all bool
	switch verb {
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, webPushUsage)
		return 0
	case "list":
		fs.BoolVar(&asJSON, "json", false, "print JSON")
	case "forget":
		fs.BoolVar(&all, "all", false, "forget every device")
	default:
		fmt.Fprintf(stderr, "ops-cockpit web-push: unknown command %q\n%s\n", verb, webPushUsage)
		return 2
	}
	loadStore := config.BindStoreFlags(fs, getenv)
	// Flags may follow the positional id.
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
		fmt.Fprintf(stderr, "ops-cockpit web-push: %v\n", uerr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit web-push %s: %v\n", verb, err)
		return 2
	}
	switch {
	case verb == "list" && len(positional) > 0:
		fmt.Fprintln(stderr, "ops-cockpit web-push list: takes no arguments")
		return 2
	case verb == "forget" && all && len(positional) != 0:
		fmt.Fprintln(stderr, "ops-cockpit web-push forget: --all takes no id")
		return 2
	case verb == "forget" && !all && len(positional) != 1:
		fmt.Fprintln(stderr, "ops-cockpit web-push forget: give exactly one device id (see web-push list), or --all")
		return 2
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, w := range settings.Warnings {
		log.Warn(w)
	}
	db, ok := openExisting(ctx, "web-push "+verb, settings.DataDir, log, stderr)
	if !ok {
		return 1
	}
	defer db.Close()

	if verb == "list" {
		list, err := webpush.List(ctx, db)
		if err != nil {
			fmt.Fprintf(stderr, "ops-cockpit web-push list: %v\n", err)
			return 1
		}
		if asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(list)
			return 0
		}
		tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tHOST\tADDED\tSTATE\tLAST_STATUS\tLAST_FAILURE")
		for _, d := range list {
			status, failure := "-", d.LastFailure
			if d.LastStatus != 0 {
				status = strconv.Itoa(d.LastStatus)
			}
			if failure == "" {
				failure = "-"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", d.ID, d.Host, d.CreatedAt, d.State, status, failure)
		}
		_ = tw.Flush()
		return 0
	}

	id := ""
	if !all {
		id = positional[0]
	}
	n, err := webpush.Forget(ctx, db, id, all)
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit web-push forget: %v\n", err)
		return 1
	}
	switch {
	case all:
		fmt.Fprintf(stdout, "forgot %d devices\n", n)
	case n == 0:
		fmt.Fprintf(stdout, "no device %q\n", id)
	default:
		fmt.Fprintf(stdout, "forgot device %s\n", id)
	}
	return 0
}
