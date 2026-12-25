// Package seednode is the graft node that seeds the demo repository at startup
// when GITSTACK_SEED_DEMO is set, as boot work behind the ready gate. The seed is idempotent: a second run is a no-op.
// A seed failure is logged and swallowed — a broken demo must never take the
// server down.
package seednode

import (
	"context"
	"database/sql"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/demoseed"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	gitservernode "github.com/alethi-dev/gitstack/internal/server/nodes/gitserver"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

const ID graft.ID = "seednode"

// Output is intentionally empty — the node's value is its side-effect (seeding).
// An explicit Output type is required so graft can manage the type→ID mapping.
type Output struct{}

// seedIfEnabled seeds the demo repository when cfg.SeedDemo is true.
// If seeding is disabled it logs and returns nil; if seeding fails it logs the
// error and returns nil — a broken demo must never crash startup.
func seedIfEnabled(ctx context.Context, cfg config.Config, db *sql.DB, gs gitservernode.Output) error {
	if !cfg.SeedDemo {
		log.Info("demo seed skipped", "reason", "GITSTACK_SEED_DEMO not set")
		return nil
	}
	deps := demoseed.Deps{
		Users:        users.NewPostgresStore(db),
		Repos:        registry.NewPostgresStore(db),
		DB:           db,
		Git:          gs.Lifecycle,
		Reviews:      gs.ReviewWrites,
		PullRequests: DemoPullRequests(cfg.RepoRoot),
	}
	if err := demoseed.Seed(ctx, deps); err != nil {
		log.Error("demo seed failed; continuing", "err", err)
		return nil
	}
	log.Info("seeded demo repo", "repo", demoseed.Namespace+"/"+demoseed.Name)
	return nil
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, dbnode.ID, gitservernode.ID, readynode.ID},
		Run: func(ctx context.Context) (Output, error) {
			cfg, err := graft.Dep[serverconfig.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			gs, err := graft.Dep[gitservernode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			rg, err := graft.Dep[readynode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			// The seed writes the database, so it is boot work behind the
			// ready gate. It never fails the gate: a broken demo is logged.
			rg.Gate.Boot("demo seed", func(ctx context.Context) error {
				return seedIfEnabled(ctx, *cfg.Config, dbn.DB, gs)
			})
			return Output{}, nil
		},
	})
}

// DemoPullRequests is the git side's PR operations over the repos under
// root, for seeding the demo PR: answering the seed's own projection, with
// no publisher, as the demo has always been seeded.
func DemoPullRequests(root string) func(gitserver.PullRequestCallbacks) gitserver.PullRequests {
	return func(cb gitserver.PullRequestCallbacks) gitserver.PullRequests {
		return local.NewPullRequests(root, refs.SystemULID, cb)
	}
}
