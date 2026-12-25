// Package githubinboundnode wires GitHub issue/CI inbound: app-database store,
// write-back service, and backfill poller.
package githubinboundnode

import (
	"context"
	"fmt"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	githubappnode "github.com/alethi-dev/gitstack/internal/server/nodes/githubapp"
	registrystore "github.com/alethi-dev/gitstack/internal/server/nodes/registrystore"
	reposizesnode "github.com/alethi-dev/gitstack/internal/server/nodes/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

const ID graft.ID = "githubinbound"

type Output struct {
	Store     githubinbound.Store
	WriteBack *githubinbound.WriteBack
	Poller    *githubinbound.Poller
	// PullRequests is the git side's PR materialize and eject, and
	// PRCallbacks the app's answers to its callbacks (the HTTP layer
	// installs its fetch admission gate there).
	PullRequests gitserver.PullRequests
	// PRCatchUps is the same PR side, told by the HTTP node where the
	// events of what its catch-ups record go (its own publisher takes only
	// repo sizes).
	PRCatchUps   local.CatchUpEvents
	PRCallbacks  *gitcallbacks.PullRequests
	WebhookQueue *githubinbound.WebhookQueue
	Secret       string
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, dbnode.ID, githubappnode.ID, registrystore.ID, reposizesnode.ID},
		Run: func(ctx context.Context) (Output, error) {
			cfg, err := graft.Dep[serverconfig.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			ghApp, err := graft.Dep[githubappnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			reg, err := graft.Dep[registrystore.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			store := githubinbound.NewPostgresStoreRW(dbn.Read, dbn.DB)

			// remoteOf yields the base repo's fetch URL (installation token
			// embedded) via the GitHub App provider, keyed off the registry's
			// GitHubLink for the repo.
			remoteOf := func(ctx context.Context, ns, name string) (string, error) {
				rec, ok := reg.Store.Get(ctx, ns, name)
				if !ok {
					return "", fmt.Errorf("repo not found: %s/%s", ns, name)
				}
				return ghApp.Provider.RemoteURL(ctx, rec.GitHubLink)
			}
			// botULID authors the synthetic PR-synced review. Phase-1
			// attribution reuses the established server-side synthetic actor
			// (refs.SystemULID), consistent with the review store's other
			// server-initiated ops (split migration, LGTM auto-reset). See
			// spec open-question 9.
			prCallbacks := gitcallbacks.NewPullRequests(store, remoteOf)
			// A PR's requested GitHub reviewers become its review's
			// reviewers through each account's linked GitHub identity.
			prCallbacks.SetAccounts(users.NewPostgresStoreRW(dbn.Read, dbn.DB))
			prCallbacks.SetRepos(reg.Store)
			sizes, err := graft.Dep[reposizesnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			pullRequests := local.NewPullRequests(cfg.Config.RepoRoot, refs.SystemULID, prCallbacks,
				local.WithPublisher(gitcallbacks.New(cfg.Config, gitcallbacks.Deps{Repos: reg.Store, Sizes: sizes.Store})))

			poller := githubinbound.NewPoller(ghApp.Provider, store)
			poller.WithMaterializer(func(ctx context.Context, ns, name string, number int) error {
				_, err := pullRequests.MaterializePR(ctx, registry.LookupRepoID(ctx, reg.Store, ns, name), number, nil)
				return err
			})
			// Count reconcile backfills (terminal checks the webhook path missed)
			// so the server_health emitter can chart the webhook-miss rate.
			poller.WithBackfillCounter(githubinbound.NewBackfillCounter())

			// Async webhook ingest by default; nil queue selects the handler's
			// synchronous fallback when GITSTACK_GH_WEBHOOK_SYNC is set.
			var webhookQueue *githubinbound.WebhookQueue
			if !cfg.Config.GitHubApp.WebhookSync {
				webhookQueue = githubinbound.NewWebhookQueueRW(dbn.Read, dbn.DB)
			}

			return Output{
				Store:        store,
				WriteBack:    githubinbound.NewWriteBack(ghApp.Provider, store),
				Poller:       poller,
				PullRequests: pullRequests,
				PRCatchUps:   pullRequests,
				PRCallbacks:  prCallbacks,
				WebhookQueue: webhookQueue,
				Secret:       cfg.Config.GitHubApp.WebhookSecret,
			}, nil
		},
	})
}
