// Package dbnode wires the app database's pools, on Postgres.
package dbnode

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/appdb"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/entitycache"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	eventbusnode "github.com/alethi-dev/gitstack/internal/server/nodes/eventbus"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

const ID graft.ID = "db"

type Output struct {
	DB   *sql.DB // write pool ("app"); also runs migrations
	Read *sql.DB // read pool ("app-read", read-only transactions)
	// Cache is the process's cache of app entities over this database,
	// which every write through DB clears and a listener keeps current with
	// everyone else's; nil when GITSTACK_ENTITY_CACHE is off. The store decorators take it (users.Cached and the rest).
	Cache *entitycache.Cache
	// Sessions is the browser session store over this database. The same
	// listener keeps it current with every other server's sign-ins and
	// sign-outs (the sessions table's notices).
	Sessions *sessions.Store
	// Shared is the backend of the short-lived state every server shares
	// (ttlstore.Shared: sign-in states, ceremonies, handshakes), over
	// these pools. Its stores are opened by the nodes that own them, and
	// the serve node starts its sweep.
	Shared *ttlstore.Postgres
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, readynode.ID, eventbusnode.ID},
		Run: func(ctx context.Context) (Output, error) {
			cfg, err := graft.Dep[serverconfig.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			rg, err := graft.Dep[readynode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			bus, err := graft.Dep[eventbusnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			// The pools return at once and dial on first use. The database
			// is readied behind the ready gate, the gate's first step: it
			// answers and is migrated before anything reads it.
			app := cfg.Config.AppDB
			sqlDB, err := db.Connect(app.DatabaseURL, db.Options{})
			if err != nil {
				return Output{}, fmt.Errorf("open database: %w", err)
			}
			readDB, err := db.Connect(app.DatabaseURL, db.Options{Read: true})
			if err != nil {
				_ = sqlDB.Close()
				return Output{}, fmt.Errorf("open read database: %w", err)
			}
			rg.Gate.Prepare("database", func(ctx context.Context) error {
				if app.ConfigError != "" {
					return errors.New(app.ConfigError)
				}
				if err := db.Prepare(ctx, sqlDB); err != nil {
					// A schema a newer GitStack migrated keeps a self-host's
					// gate closed until it runs that release again or
					// restores its backup. The hosted service rolls back by
					// deploying an older build over a migrated database, so
					// it serves and warns instead.
					if err := schemaver.ForServer(cfg.Config.Hosted).Allow(err); err != nil {
						return err
					}
					return readDB.PingContext(ctx)
				}
				if err := readDB.PingContext(ctx); err != nil {
					return fmt.Errorf("ping read pool: %w", err)
				}
				return nil
			})
			// The cache is built before the node returns, suspended, so no
			// request is served from it before the listener first listens:
			// this process's writes clear it through the write pool, and
			// everyone else's arrive as notices on a connection of the
			// listener's own, which runs for the process's life and resumes
			// the cache whenever it listens
			// (docs/design/2026-10-30-app-tables-to-postgres.md, the switch).
			//
			// The session store hears the same listener: built suspended, it
			// reads the database for every lookup until the listener listens,
			// and runs with or without the entity cache.
			var cache *entitycache.Cache
			if !cfg.Config.DisableEntityCache {
				if cache, err = entitycache.Open(sqlDB, entitycache.Options{}); err != nil {
					_ = readDB.Close()
					_ = sqlDB.Close()
					return Output{}, fmt.Errorf("entity cache: %w", err)
				}
			}
			sess := sessions.NewStoreRW(readDB, sqlDB)
			if app.ConfigError == "" {
				// The live-update events reach every server over the same
				// database: this server's go out with NOTIFY through the
				// write pool, and the listener's connection hears everyone
				// else's. Every listen, the first included, refreshes this
				// server's subscribers, since events sent before it were
				// missed. With one server the notices come back only to
				// their sender, which drops them.
				bridge := events.NewBridge(bus.Bus, appdb.Notifier(sqlDB, events.NotifyChannel), events.BridgeOptions{})
				go bridge.Run(ctx)
				go func() {
					_ = appdb.ListenEntityCache(ctx, app.DatabaseURL, appdb.Caches{cache, sess}, appdb.ListenOptions{
						Channels: []appdb.Channel{{
							Name:      events.NotifyChannel,
							Notified:  bridge.Receive,
							Listening: bridge.Refresh,
						}},
					})
				}()
			}
			// Its keys and values are hashed and sealed under the
			// server's secret key, as the stored settings are.
			shared, err := ttlstore.NewPostgres(sqlDB, readDB, cfg.Token, nil)
			if err != nil {
				_ = readDB.Close()
				_ = sqlDB.Close()
				return Output{}, err
			}
			return Output{DB: sqlDB, Read: readDB, Cache: cache, Sessions: sess, Shared: shared}, nil
		},
	})
}
