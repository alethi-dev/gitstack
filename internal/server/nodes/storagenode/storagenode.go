// Package storagenode wires the storage core (core.go), the server's only
// storage: Postgres and the bucket are the truth
// (docs/design/2026-11-15-no-volume.md).
//
// It is a node of its own so the storage exists before any node that
// uses it starts work: the git side's node (gitservernode) depends on it,
// so the core is repolock's backend before any git-side operation can
// run, and httpserver hands the core's operator view to the API server
// before any of its background jobs (the server_health emitter among
// them) start.
package storagenode

import (
	"context"
	"net/url"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	jobsnode "github.com/alethi-dev/gitstack/internal/server/nodes/jobs"
)

const ID graft.ID = "storage"

type Output struct {
	// Storage is the core's operator view (storageview.Open).
	Storage gitserver.Storage
	// Core is the installed storage core. The hook socket's node hands it
	// the app's callbacks (Core.SetCallbacks) for the replay of
	// unfinished pushes.
	Core *storagecore.Core
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, jobsnode.ID},
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := graft.Dep[serverconfig.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	jb, err := graft.Dep[jobsnode.Output](ctx)
	if err != nil {
		return Output{}, err
	}
	return runCore(ctx, cfg.Config, jb.Runner)
}

// redactObjStore is a GITSTACK_OBJSTORE value fit for a log line: its
// scheme, bucket and path, never a query.
func redactObjStore(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "(unparseable)"
	}
	u.RawQuery, u.User = "", nil
	return u.String()
}

// storageHintEnv is the gsadmin environment the storage views' fixes
// name: a server with dev auth is a local sandbox, whose commands need no
// --env; any other is production.
func storageHintEnv(devAuth bool) string {
	if devAuth {
		return ""
	}
	return "prod"
}
