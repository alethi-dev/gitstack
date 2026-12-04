// Package jobsnode wires the process-wide background job runner (#312) as a
// graft dependency, so every node that starts a background job shares one
// Runner: jobs.Leased, which runs a cluster job only on the server holding
// its lease in the app database, so the two servers a deploy runs together
// never both run one.
package jobsnode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
)

const ID graft.ID = "jobs"

type Output struct {
	Runner jobs.Runner
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{readynode.ID, dbnode.ID},
		Run: func(ctx context.Context) (Output, error) {
			rg, err := graft.Dep[readynode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			// No job runs, and no lease is taken, before the ready gate
			// opens: until then the app database may be unmigrated or
			// unreachable.
			holder := jobs.ProcessHolder()
			log.Info("cluster jobs run under their leases", "holder", holder)
			local := jobs.NewLocal().WaitFor(rg.Gate.Done())
			return Output{Runner: jobs.NewLeased(local, jobs.DBLeases(dbn.DB), holder)}, nil
		},
	})
}
