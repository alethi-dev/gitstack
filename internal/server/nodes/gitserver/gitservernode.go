// Package gitservernode wires the git side of the gitserver boundary as a
// graft dependency, so every app consumer reaches repos through the same
// operations instead of opening them by path. It is in-process
// (gitserver/local over the configured repo root) until the git server
// becomes its own process.
package gitservernode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	githubappnode "github.com/alethi-dev/gitstack/internal/server/nodes/githubapp"
	registrystore "github.com/alethi-dev/gitstack/internal/server/nodes/registrystore"
	reposizesnode "github.com/alethi-dev/gitstack/internal/server/nodes/reposizes"
	reviewdatanode "github.com/alethi-dev/gitstack/internal/server/nodes/reviewdata"
	"github.com/alethi-dev/gitstack/internal/server/nodes/storagenode"
)

const ID graft.ID = "gitserver"

// Output holds the operations the git side implements so far.
type Output struct {
	Reads   gitserver.Reads
	History gitserver.History
	Diffs   gitserver.Diffs
	Search  gitserver.Search
	Reviews gitserver.ReviewReads
	// ReviewWrites is the same git side's review writes.
	ReviewWrites gitserver.Reviews
	// Transport runs smart-HTTP git with the push hooks pointed at the
	// configured hook socket.
	Transport gitserver.Transport
	// GitHub, Lifecycle and Settings ask the app for mirror credentials
	// through gitcallbacks.MirrorRemote.
	GitHub    gitserver.GitHub
	Lifecycle gitserver.Lifecycle
	Settings  gitserver.Settings
	// Rewrites is the history rewrites; RewriteJob finishes their steps.
	Rewrites   gitserver.Rewrites
	RewriteJob jobs.Job
	// CatchUps is the same git side, told by the HTTP node where the events
	// of what its operations' catch-ups record go: its own publisher takes
	// only repo sizes.
	CatchUps local.CatchUpEvents
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		// reviewdata installs the review store's Chooser before the git
		// side opens any review data handle, and storage installs the
		// storage core as repolock's backend
		// before any git-side operation can run, so none writes the
		// volume.
		DependsOn: []graft.ID{serverconfig.ID, dbnode.ID, registrystore.ID, githubappnode.ID, reposizesnode.ID, reviewdatanode.ID, storagenode.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	rs, err := graft.Dep[registrystore.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	ghApp, err := graft.Dep[githubappnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	sizes, err := graft.Dep[reposizesnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	dbn, err := graft.Dep[dbnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	if _, err := graft.Dep[reviewdatanode.Output](ctx); err != nil {
		return Output{}, err
	}
	if _, err := graft.Dep[storagenode.Output](ctx); err != nil {
		return Output{}, err
	}
	// The repo sizes the git side measures land in the app's table.
	publish := local.WithPublisher(gitcallbacks.New(cfg.Config, gitcallbacks.Deps{Repos: rs.Store, Sizes: sizes.Store}))
	srv := local.New(cfg.Config.RepoRoot,
		local.WithCredentials(gitcallbacks.MirrorRemote{Repos: rs.Store, Provider: ghApp.Provider}),
		local.WithCommitConfig(cfg.Config.Commit),
		local.WithMinFreeBytes(cfg.Config.Limits.MinFreeBytes, cfg.Config.Storage.CoreFolder()),
		local.WithRenamer(gitcallbacks.New(cfg.Config, gitcallbacks.Deps{Repos: rs.Store})),
		local.WithArchiver(gitcallbacks.New(cfg.Config, gitcallbacks.Deps{Repos: rs.Store})),
		local.WithRewriter(gitcallbacks.Rewriter{DB: dbn.DB, Repos: rs.Store, Provider: ghApp.Provider, Mirror: ghApp.Mirror}),
		publish)
	return Output{
		Reads:        srv,
		History:      srv,
		Diffs:        srv,
		Search:       srv,
		Reviews:      srv,
		ReviewWrites: srv,
		Transport:    local.NewTransport(cfg.Config.RepoRoot, cfg.Config.Socket, publish),
		GitHub:       srv,
		Lifecycle:    srv,
		Settings:     srv,
		Rewrites:     srv,
		RewriteJob:   srv.RewriteJob(),
		CatchUps:     srv,
	}, nil
}
