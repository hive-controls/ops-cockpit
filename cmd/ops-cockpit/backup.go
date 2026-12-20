package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
)

const backupUsage = `Usage:
  ops-cockpit backup <file> [--data-dir <dir>]

backup writes a consistent copy of the data directory's database to <file>.
It may run while the server runs (it reads one snapshot and never blocks the
server's writes); run it as the same OS user as the server, with the same
data directory. It opens an existing database and never creates one, changes
no data, and never overwrites: <file> must not exist, its directory must, and
it may not be in the data directory or a network path (write to a local
directory and copy the file from there). <file> is complete in itself (no -wal
or -shm), at the schema version of the database, owner-only on Unix (on
Windows the directory's access rules apply). It is written under the temporary
name ".<file>.partial-*" and hard-linked into place at the end, so a failed
backup leaves nothing behind; a killed process leaves that file (and a
-journal), which is not a backup: delete it.

The backup holds every bus, memory and inventory text in plain text: treat it
as sensitive. It holds no keys; the note this command prints says which to
keep, and docs/deployment.md ("Backup and restore") says how to restore.`

// runBackup is ops-cockpit backup. Exit status: 0 done, 1 failed, 2 usage.
func runBackup(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, backupUsage) }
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
		fmt.Fprintln(stdout, backupUsage)
		return 0
	}
	settings, err := loadStore()
	if uerr := config.UnsetTokenEnv(); uerr != nil {
		fmt.Fprintf(stderr, "ops-cockpit backup: %v\n", uerr)
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "ops-cockpit backup: %v\n", err)
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "ops-cockpit backup: give exactly one file to write the backup to")
		return 2
	}
	dest := positional[0]

	versions, err := store.Backup(ctx, settings.DataDir, dest)
	switch {
	case errors.Is(err, store.ErrNoDatabase):
		fmt.Fprintln(stderr, noDatabaseMessage("backup", settings.DataDir))
		return 1
	case errors.Is(err, store.ErrBackupExists):
		fmt.Fprintf(stderr, "ops-cockpit backup: %q already exists; backup never overwrites a file: give a new name, or remove the old one yourself\n", dest)
		return 1
	case errors.Is(err, store.ErrBackupInDataDir):
		fmt.Fprintf(stderr, "ops-cockpit backup: %q is in the data directory; a backup there could be taken for the database or a key file: write it to another directory\n", dest)
		return 1
	case errors.Is(err, store.ErrBackupNetworkPath):
		fmt.Fprintf(stderr, "ops-cockpit backup: %q is a network or extended-length path, where the copy cannot be checked: write the backup to a local directory and copy the file from there\n", dest)
		return 1
	case errors.Is(err, store.ErrBackupNoLinks):
		fmt.Fprintf(stderr, "ops-cockpit backup: the file system of %q cannot hard-link the finished backup into place, and backup never replaces a file: choose another directory; nothing was written (%v)\n", dest, err)
		return 1
	case errors.Is(err, store.ErrBackupDir):
		fmt.Fprintf(stderr, "ops-cockpit backup: the directory of %q does not exist; backup creates no directory\n", dest)
		return 1
	case err != nil && store.IsBusy(err):
		fmt.Fprintf(stderr, "ops-cockpit backup: the database stayed locked by another process for longer than %v (a running server does not hold it that long); nothing was written, run the command again: %v\n", store.BusyTimeout, err)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "ops-cockpit backup: %v; nothing was written\n", err)
		return 1
	}

	abs, _ := filepath.Abs(dest)
	fmt.Fprintf(stdout, "backed up the database of %s to %s (schema versions %s)\n", settings.DataDir, abs, formatVersions(versions))
	fmt.Fprint(stderr, keysNote(settings.DataDir))
	return 0
}

// keysNote says which key files the backup does not hold and the operator must
// keep, by path and never by value: the files are not read.
func keysNote(dataDir string) string {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		abs = dataDir
	}
	note := "note: the backup holds no keys, and a restored database needs them. Keep these with it, apart from it and owner-only: they are secrets, and this command did not read or copy them.\n"
	for _, k := range []struct{ file, why string }{
		{session.TokenPepperFile, "without it no restored machine token verifies, and the server refuses to start on the restored database until `ops-cockpit token revoke --all`"},
		{session.SessionKeyFile, "without it every signed-in browser session is gone and the codes of open room invites stop working (a new key is generated; make those invites again)"},
	} {
		path := filepath.Join(abs, k.file)
		if _, err := os.Stat(path); err == nil {
			note += fmt.Sprintf("  %s: %s\n", path, k.why)
		} else {
			note += fmt.Sprintf("  %s: not in the data directory (supplied by environment or a file elsewhere? keep that value); %s\n", k.file, k.why)
		}
	}
	return note
}

func formatVersions(v map[string]int) string {
	owners := make([]string, 0, len(v))
	for o := range v {
		owners = append(owners, o)
	}
	sort.Strings(owners)
	out := ""
	for i, o := range owners {
		if i > 0 {
			out += ", "
		}
		out += fmt.Sprintf("%s %d", o, v[o])
	}
	return out
}
