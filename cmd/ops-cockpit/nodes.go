package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/nodes"
	"github.com/hive-controls/ops-cockpit/internal/session"
)

const nodesUsage = `Usage:
  ops-cockpit nodes forget <machine_id> [--data-dir <dir>]

forget removes the stored inventory of one machine, to free one of the
machine slots the server keeps (it stores at most 32). The command opens
the data directory's database directly and may run while the server runs;
run it as the same OS user as the server, with the same data directory
(it opens an existing database and never creates one).
It does not touch tokens: a machine that still holds an active token
reappears on its next push, so revoke its token first
(ops-cockpit token revoke <token-id>). A machine that holds an active token
and has used it stays listed as a node without an inventory.`

// runNodes dispatches the nodes subcommands. Exit status: 0 done, 1 failed,
// 2 usage.
func runNodes(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, nodesUsage)
		return 2
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "help", "-h", "--help":
		fmt.Fprintln(stdout, nodesUsage)
		return 0
	case "forget":
	default:
		fmt.Fprintf(stderr, "ops-cockpit nodes: unknown command %q\n%s\n", verb, nodesUsage)
		return 2
	}
	fs := flag.NewFlagSet("nodes "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, nodesUsage) }
	loadStore := config.BindStoreFlags(fs, getenv)
	// Flags may follow the positional machine id.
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
		fmt.Fprintf(stderr, "ops-cockpit nodes: %v\n", uerr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit nodes %s: %v\n", verb, err)
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "ops-cockpit nodes forget: give exactly one machine_id")
		return 2
	}
	machineID := positional[0]
	if !auth.ValidMachineID(machineID) {
		fmt.Fprintf(stderr, "ops-cockpit nodes forget: machine_id %q is not valid\n", machineID)
		return 2
	}

	log := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	for _, w := range settings.Warnings {
		log.Warn(w)
	}
	// Open only a database that exists: a mistyped --data-dir must not create
	// an empty one and report "no stored inventory".
	db, ok := openExisting(ctx, "nodes forget", settings.DataDir, log, stderr)
	if !ok {
		return 1
	}
	defer db.Close()
	removed, err := nodes.Forget(ctx, db, machineID)
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit nodes forget: %v\n", err)
		return 1
	}
	if !removed {
		fmt.Fprintf(stdout, "no stored inventory for machine %s\n", machineID)
	} else {
		fmt.Fprintf(stdout, "forgot the stored inventory of machine %s\n", machineID)
	}
	// Say so when the machine will simply come back.
	if list, err := session.NewTokenStore(db).List(ctx); err == nil {
		for _, t := range list {
			if t.MachineID == machineID && !t.Revoked() {
				fmt.Fprintf(stderr, "note: machine %s still holds the active token %s: it reappears on its next push, and is listed meanwhile if it has used the token. Revoke it first (ops-cockpit token revoke %s).\n", machineID, t.ID, t.ID)
				break
			}
		}
	}
	return 0
}
