// Package reviewdatanode wires the review database
// (docs/design/2026-10-20-review-data-in-postgres.md, When Postgres is
// down). It installs the review store's Chooser and RepoAdmin before the
// git side starts work: gitservernode depends on it, and every review read
// and write opens its handle through the git side.
//
// The server connects to GITSTACK_DATABASE_URL in the background
// (reviewdb.Connect) and serves every repo's review data from it. Until
// Postgres has answered once, review data is refused on every repo. A
// setting the server cannot use (no URL, or a URL of another kind)
// installs a Chooser that refuses every repo, as does a database a newer
// GitStack migrated, on a self-host. None of this stops the server from
// starting.
package reviewdatanode

import (
	"context"
	"fmt"
	"time"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

const ID graft.ID = "reviewdata"

// Output says how the server serves review data.
type Output struct {
	// Problem is the review data setting the server cannot use, "" when
	// there is none; with one, review data is refused on every repo.
	Problem string
	// CatchupFailing counts the branches whose catch-up has failed three
	// times in a row (the review_catchup_failing alarm); nil with a
	// setting in error.
	CatchupFailing func(ctx context.Context) (int, error)
	// RoundTrip times one round trip to the review data's Postgres, for
	// the server_health event; nil with a setting in error.
	RoundTrip func(ctx context.Context) (time.Duration, error)
	// CheckSummaries compares every review summary with its op log and,
	// with fix, rewrites the ones that drifted; nil with a setting in
	// error.
	CheckSummaries func(ctx context.Context, fix bool) (store.SummaryCheck, error)
	// LaneRepos are the repos (by id) where owner's lane has an open
	// review or one landed at or after since (reviewdb.LaneRepos); nil
	// with a setting in error.
	LaneRepos func(ctx context.Context, owner string, since time.Time) ([]string, error)
	// ReviewActivity counts the reviews created and landed at or after
	// since, on every repo, for the usage ping; nil with a setting in
	// error.
	ReviewActivity func(ctx context.Context, since time.Time) (reviewdb.ReviewActivity, error)
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	return start(ctx, cfg.Config.AppDB, schemaver.ForServer(cfg.Config.Hosted)), nil
}

// start installs the Chooser and RepoAdmin for the review data in rd's
// database, uninstalled when ctx ends. It never fails. onNewer decides
// what a database a newer GitStack migrated does (reviewdb.Connect).
func start(ctx context.Context, rd config.AppDBConfig, onNewer schemaver.OnNewer) Output {
	if rd.ConfigError != "" {
		log.Error("review data: a setting is wrong; review data is refused on every repo until it is fixed", "err", rd.ConfigError)
		refusal := fmt.Errorf("%w: %s", store.ErrUnavailable, rd.ConfigError)
		release := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, refusal })
		context.AfterFunc(ctx, release)
		return Output{Problem: rd.ConfigError}
	}
	conn := reviewdb.Connect(ctx, rd.DatabaseURL, onNewer)
	release := store.UseChooser(conn.Choose)
	context.AfterFunc(ctx, release)
	releaseAdmin := store.UseRepoAdmin(conn)
	context.AfterFunc(ctx, releaseAdmin)
	log.Info("review data: served from Postgres")
	return Output{CatchupFailing: conn.CatchupFailing, RoundTrip: conn.RoundTrip, CheckSummaries: conn.CheckSummaries, LaneRepos: conn.LaneRepos, ReviewActivity: conn.ReviewActivity}
}
