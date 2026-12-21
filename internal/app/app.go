// Package app assembles and runs the server: it opens the store with every
// feature's migrations, builds the verifier chain and the shared
// feature.Deps once, and serves until its context ends. The feature list
// itself is in wiring.go.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/hive-controls/ops-cockpit/internal/auth"
	"github.com/hive-controls/ops-cockpit/internal/config"
	"github.com/hive-controls/ops-cockpit/internal/feature"
	"github.com/hive-controls/ops-cockpit/internal/nodes"
	"github.com/hive-controls/ops-cockpit/internal/retention"
	"github.com/hive-controls/ops-cockpit/internal/server"
	"github.com/hive-controls/ops-cockpit/internal/session"
	"github.com/hive-controls/ops-cockpit/internal/store"
	"github.com/hive-controls/ops-cockpit/internal/stream"
	"github.com/hive-controls/ops-cockpit/internal/webpush"
	"github.com/hive-controls/ops-kit/cockpitapi"
)

// ErrUsage marks an error in the operator's settings (exit status 2).
var ErrUsage = errors.New("invalid settings")

// Run starts the server and blocks until ctx ends and the server has
// stopped. The store is closed only after the server has stopped.
func Run(ctx context.Context, cfg config.Config, log *slog.Logger, version string) error {
	static, err := auth.NewStaticTokens(cfg.ReadToken.Reveal(), cfg.MachineToken.Reveal(), cfg.AdminToken.Reveal())
	if err != nil {
		return fmt.Errorf("%w: tokens: %v", ErrUsage, err)
	}
	st := stream.New()
	sess := session.New(cfg)
	wp := webpush.New(cfg, nil)
	feats := features(cfg, st, sess, wp)

	db, err := openStore(ctx, cfg.DataDir, feats, log, true)
	if err != nil {
		return err
	}
	defer db.Close()

	if err := sess.Open(db); err != nil {
		return err
	}
	defer sess.Close() // final activity flush, before the store closes
	defer wp.Close()   // the web push worker ends before the store closes
	chain := append(auth.Chain{static}, sess.Verifiers()...)

	srv, err := server.New(server.Options{
		Deps:     newDeps(cfg, log, db, chain, st, sess, wp.Notifier()),
		Features: feats,
		Version:  version,
	})
	if err != nil {
		return err
	}
	// Retention: record the ages (an "off" kind as 0) so ops-cockpit prune can
	// say what this server does, then run its timer, which does nothing when
	// every kind is off. It ends with ctx and is waited for before the store
	// closes. The record is a report: a database too busy to take it is logged
	// and the server serves (the start-up log line still says the ages).
	kinds := retention.Kinds(feats)
	if err := retention.RecordSettings(ctx, db, kinds, cfg.Retention, time.Now()); err != nil {
		log.Warn("could not record the retention settings; ops-cockpit prune shows the previous record", "err", err)
	}
	var timers sync.WaitGroup
	defer timers.Wait()
	runCtx, stopTimers := context.WithCancel(ctx)
	defer stopTimers()
	timers.Go(func() { retention.Run(runCtx, db, kinds, cfg.Retention, log, retention.Options{}) })

	versions, _ := store.Versions(ctx, db)
	log.Info("starting", "version", version, "contract", cockpitapi.ContractVersion, "mode", cfg.Mode,
		"listen", cfg.Listen, "tls", cfg.TLS(), "behind_tls_proxy", cfg.BehindTLSProxy,
		"schema", versions, "capabilities", srv.Capabilities(),
		"read_token", tierState(static, auth.KindRead), "machine_token", tierState(static, auth.KindMachine),
		"admin_token", tierState(static, auth.KindAdmin), "retention", retention.Describe(kinds, cfg.Retention))
	return srv.ListenAndServe(ctx)
}

// RetentionKinds are the retention rules of every feature, in the feature
// list's order; ops-cockpit prune runs them.
func RetentionKinds() []feature.Retention {
	return retention.Kinds(offFeatures())
}

// offFeatures is the feature list of a process that serves nothing (the
// operator commands): every lane's tables, no lane on.
func offFeatures() []feature.Feature {
	return features(config.Config{}, stream.New(), session.New(config.Config{}), webpush.New(config.Config{}, nil))
}

// newDeps builds the one feature.Deps every feature's Register receives. It is
// where the lines between lanes are connected: the stream is the Publisher,
// the sessions lane the Contacts and the Keys, the node registry the Labels,
// the web push lane the Notifier (nil when it is off).
func newDeps(cfg config.Config, log *slog.Logger, db *store.DB, v auth.Verifier, st *stream.Stream, sess *session.Service, notify feature.Notifier) feature.Deps {
	return feature.Deps{
		DB:        db,
		Verifier:  v,
		Logger:    log,
		Config:    cfg,
		Publisher: st,
		Contacts:  sess,
		Labels:    nodes.NewLabels(db),
		Keys:      sess,
		// The sessions lane says which machine ids hold a token (approvals).
		MachineTokens: sess,
		Notifier:      notify,
	}
}

// OpenStore opens the data directory's database with every feature's
// migrations, as serve does, creating the directory and file when they are
// missing. The admin subcommands that issue data use it, so they can run
// against a database the server created, and the server against one they
// created.
func OpenStore(ctx context.Context, dataDir string, log *slog.Logger) (*store.DB, error) {
	return openStore(ctx, dataDir, offFeatures(), log, true)
}

// OpenExistingStore is OpenStore for a subcommand that only reads or removes
// what is already there (token list, token revoke, nodes forget): when the
// data directory holds no database it returns an error that wraps
// store.ErrNoDatabase and has created nothing, so a mistyped --data-dir is an
// error and not an empty database.
func OpenExistingStore(ctx context.Context, dataDir string, log *slog.Logger) (*store.DB, error) {
	return openStore(ctx, dataDir, offFeatures(), log, false)
}

func openStore(ctx context.Context, dataDir string, feats []feature.Feature, log *slog.Logger, create bool) (*store.DB, error) {
	sets := make([]store.MigrationSet, 0, len(feats))
	for _, f := range feats {
		sets = append(sets, store.MigrationSet{Owner: f.Name, FS: f.Migrations})
	}
	if create {
		return store.Open(ctx, dataDir, sets, log)
	}
	return store.OpenExisting(ctx, dataDir, sets, log)
}

// tierState reports a tier honestly: "absent" (no token, every route of that
// tier refuses it) or "configured".
func tierState(v *auth.StaticTokens, k auth.Kind) string {
	if v.Configured(k) {
		return "configured"
	}
	return "absent"
}
