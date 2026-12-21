package app

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestRoomsMigrateAnExistingDatabase: a database the server wrote before the rooms
// lane existed (every other lane's migrations applied, with data in them) opens
// with the new binary; the rooms tables appear, the other lanes' data and
// versions are untouched, and a second open changes nothing.
func TestRoomsMigrateAnExistingDatabase(t *testing.T) {
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	dir := t.TempDir()
	cfg := config.Config{Mode: cockpitapi.MetaModeFleet, DataDir: dir, PublicOrigin: "http://127.0.0.1:8740",
		SessionIdleTimeout: config.DefaultSessionIdleTimeout, SessionMaxLifetime: config.DefaultSessionMaxLifetime}
	all := features(cfg, stream.New(), session.New(cfg), webpush.New(cfg, nil))
	var before []feature.Feature // the feature list of the previous main
	for _, f := range all {
		if f.Name != "rooms" {
			before = append(before, f)
		}
	}
	if len(before) != len(all)-1 {
		t.Fatalf("%d features without rooms, want %d", len(before), len(all)-1)
	}
	ctx := context.Background()
	old, err := openStore(ctx, dir, before, quiet, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Unguarded().Exec(`INSERT INTO bus_messages (id, to_project, subject, created_at, received_at) VALUES ('m-1', 'p', 'kept', '2026-12-14T10:00:00Z', '2026-12-14T10:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	oldVersions, err := store.Versions(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := oldVersions["rooms"]; has {
		t.Fatalf("the old database already has rooms: %v", oldVersions)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}

	for pass := 1; pass <= 2; pass++ {
		db, err := openStore(ctx, dir, all, quiet, false)
		if err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		versions, err := store.Versions(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		for owner, v := range oldVersions {
			if versions[owner] != v {
				t.Errorf("pass %d: %s is at version %d, was %d", pass, owner, versions[owner], v)
			}
		}
		if versions["rooms"] != 3 {
			t.Errorf("pass %d: rooms is at version %d, want 3", pass, versions["rooms"])
		}
		var subject string
		if err := db.QueryRow(`SELECT subject FROM bus_messages WHERE id = 'm-1'`).Scan(&subject); err != nil || subject != "kept" {
			t.Errorf("pass %d: the bus message: %q, %v", pass, subject, err)
		}
		for _, tbl := range []string{"rooms_seats", "rooms_rooms", "rooms_members", "rooms_messages", "rooms_asks", "rooms_turns",
			"rooms_relays", "rooms_requests", "rooms_pins", "rooms_reactions"} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil || n != 0 {
				t.Errorf("pass %d: %s: %d rows, %v", pass, tbl, n, err)
			}
		}
		// The two indexes that keep the turn invariants exist on the migrated database.
		for _, idx := range []string{"rooms_turns_one_queued", "rooms_turns_one_running"} {
			var n int
			if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ? AND sql LIKE '%UNIQUE%'`, idx).Scan(&n); err != nil || n != 1 {
				t.Errorf("pass %d: unique index %s: %d, %v", pass, idx, n, err)
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
