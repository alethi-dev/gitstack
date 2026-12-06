package socket

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/server/repos/diskusage"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"

	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// pushPathDeps are the app-side collaborators a hook-socket server under
// test is wired with. Any of them may be nil, which leaves that concern
// inert exactly as in production when it is not configured.
type pushPathDeps struct {
	repos      registry.Store
	users      users.Store
	orgMembers registry.OrgMemberStore
	resolver   *billing.Resolver
	bus        *events.Bus
	mirror     *githubapp.Mirror
	meter      *syncmeter.Meter
}

// newPushPathServer is the one place tests wire a hook-socket server to the
// app: the plan read-only, sync meter and post-receive side-effect tests all
// build through it, so their assertions stay independent of how the wiring
// is done. It wires them as production does: through the app's
// in-process gitserver.Callbacks.
func newPushPathServer(cfg *config.Config, d pushPathDeps) *server {
	return newServer(cfg, gitcallbacks.New(cfg, gitcallbacks.Deps{
		Repos:      d.repos,
		Users:      d.users,
		OrgMembers: d.orgMembers,
		Resolver:   d.resolver,
		Bus:        d.bus,
		Mirror:     d.mirror,
		Meter:      d.meter,
		Measure:    diskMeasurer(cfg.RepoRoot),
	}))
}

// diskMeasurer measures the repos laid out under a root, as the git side
// does for the namespace read-only gate.
type diskMeasurer string

func (root diskMeasurer) RepoDiskBytes(_ context.Context, ns, name string) int64 {
	return diskusage.RepoBytes(repotest.Path(string(root), ns, name))
}
