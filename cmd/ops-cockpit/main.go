// Command ops-cockpit is the Cockpit control-plane server for ops-kit fleets:
// one binary serving the HTTP API and the embedded web app.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/hive-controls/ops-cockpit/internal/app"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// Set at build time with -ldflags "-X main.version=...".
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printHelp(stderr)
		return 2
	}
	switch args[0] {
	case "serve":
		return runServe(ctx, args[1:], getenv, stderr)
	case "token":
		return runToken(ctx, args[1:], getenv, stdout, stderr)
	case "nodes":
		return runNodes(ctx, args[1:], getenv, stdout, stderr)
	case "web-push":
		return runWebPush(ctx, args[1:], getenv, stdout, stderr)
	case "backup":
		return runBackup(ctx, args[1:], getenv, stdout, stderr)
	case "prune":
		return runPrune(ctx, args[1:], getenv, stdout, stderr)
	case "import":
		return runImport(ctx, args[1:], getenv, stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "ops-cockpit %s (%s %s) contract %s\n", version, commit, date, cockpitapi.ContractVersion)
		return 0
	case "help", "--help", "-h":
		printHelp(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "ops-cockpit: unknown command %q\n", args[0])
		printHelp(stderr)
		return 2
	}
}

func printHelp(w io.Writer) {
	fmt.Fprintln(w, `ops-cockpit — control plane for ops-kit fleets

Usage:
  ops-cockpit <command> [flags]

Commands:
  serve      Serve the HTTP API and web app (ops-cockpit serve -h for settings)
  token      Issue, list and revoke per-machine tokens (ops-cockpit token help)
  nodes      Forget a machine's stored inventory (ops-cockpit nodes help)
  web-push   List and forget the browsers subscribed to web push (ops-cockpit web-push help)
  backup     Write a consistent copy of the database, while the server runs (ops-cockpit backup help)
  prune      Count old data by the retention ages; remove it with --yes (ops-cockpit prune -h)
  import     Check an export file of memory or bus rows; write it with --apply (ops-cockpit import help)
  version    Print version and wire-contract version`)
}

func runServe(ctx context.Context, args []string, getenv func(string) string, stderr io.Writer) int {
	cfg, err := config.Load(args, getenv, stderr)
	// Secret values have been read (or refused): drop them from the process
	// environment before anything else can start a child process.
	if uerr := config.UnsetTokenEnv(); uerr != nil {
		fmt.Fprintf(stderr, "ops-cockpit serve: %v\n", uerr)
		return 1
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit serve: %v\n", err)
		return 2
	}
	log := slog.New(slog.NewJSONHandler(stderr, nil))
	for _, w := range cfg.Warnings {
		log.Warn(w)
	}
	if err := app.Run(ctx, cfg, log, version); err != nil {
		if errors.Is(err, app.ErrUsage) {
			fmt.Fprintf(stderr, "ops-cockpit serve: %v\n", err)
			return 2
		}
		log.Error("server stopped", "err", err)
		return 1
	}
	log.Info("stopped")
	return 0
}

// noDatabaseMessage is what a command that opens an existing database only
// says when the data directory has none: it names --data-dir.
func noDatabaseMessage(name, dataDir string) string {
	return fmt.Sprintf("ops-cockpit %s: no database in the data directory %q; check --data-dir (this command opens an existing database and never creates one)", name, dataDir)
}

// openExisting opens the database of a subcommand that must not start one
// (token list, token revoke, nodes forget): with no database in dataDir it
// says so, names the way out, and has created nothing. name is the command
// as the operator typed it, for the message.
func openExisting(ctx context.Context, name, dataDir string, log *slog.Logger, stderr io.Writer) (*store.DB, bool) {
	db, err := app.OpenExistingStore(ctx, dataDir, log)
	if errors.Is(err, store.ErrNoDatabase) {
		fmt.Fprintln(stderr, noDatabaseMessage(name, dataDir))
		return nil, false
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit %s: %v\n", name, err)
		return nil, false
	}
	return db, true
}
