// Package githubappnode wires GitHub App repository access and mirroring.
package githubappnode

import (
	"context"
	"fmt"
	"time"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	jobsnode "github.com/alethi-dev/gitstack/internal/server/nodes/jobs"
	registrystore "github.com/alethi-dev/gitstack/internal/server/nodes/registrystore"
)

const ID graft.ID = "githubapp"

type Output struct {
	// Provider is Swap: every consumer holds it, and a GitHub App the
	// setup wizard stores replaces what it forwards to (the httpserver
	// node's reload).
	Provider githubapp.Provider
	Swap     *githubapp.Swap
	States   *githubapp.PendingStore
	Mirror   *githubapp.Mirror
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, registrystore.ID, jobsnode.ID, dbnode.ID},
		Run: func(ctx context.Context) (Output, error) {
			cfg, err := graft.Dep[serverconfig.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			rs, err := graft.Dep[registrystore.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			jb, err := graft.Dep[jobsnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			if cfg.Config.GitHubApp.Mode == "local" && !cfg.Config.Auth.DevAuth {
				return Output{}, fmt.Errorf("GITSTACK_GH_APP_MODE=local requires GITSTACK_DEV_AUTH=true")
			}
			base, err := githubapp.NewProvider(cfg.Config.GitHubApp)
			if err != nil {
				return Output{}, err
			}
			swap := githubapp.NewSwap(base)
			provider := githubapp.Provider(swap)
			// The mirror's pushes run on the git side, which asks the app
			// for each repo's credentials. This is the same in-process git
			// side the gitserver node wires (stateless over the repo root);
			// it is built here because that node depends on this one for
			// the provider.
			mirror := &githubapp.Mirror{
				Git: local.New(cfg.Config.RepoRoot,
					local.WithCredentials(gitcallbacks.MirrorRemote{Repos: rs.Store, Provider: provider})),
				Repos: rs.Store,
			}
			// The install bounces are shared by every server, so GitHub's
			// redirect back may reach any of them; the shared backend's
			// cluster job sweeps them (StartSweep starts nothing for a
			// shared store).
			states := githubapp.NewSharedPendingStore(dbn.Shared, time.Now)
			states.StartSweep(ctx, jb.Runner, time.Minute)
			return Output{
				Provider: provider,
				Swap:     swap,
				States:   states,
				Mirror:   mirror,
			}, nil
		},
	})
}
