// Package activitynode wires the contribution chart's rollup recorder
// (activity), shared by the hook node's push writes and the HTTP node's
// land, approval and time zone writes, so one zone cache serves both, and
// the commit index, which every node that sees the default branch move
// kicks.
package activitynode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	gitservernode "github.com/alethi-dev/gitstack/internal/server/nodes/gitserver"
)

const ID graft.ID = "activity"

type Output struct {
	Recorder *activity.Recorder
	// Commits counts default-branch commits for the chart's Commits
	// mode. Its job is started by the HTTP node.
	Commits *activity.CommitIndex
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{dbnode.ID, gitservernode.ID},
		Run: func(ctx context.Context) (Output, error) {
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			gs, err := graft.Dep[gitservernode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			rec := activity.New(dbn.Read, dbn.DB)
			return Output{Recorder: rec, Commits: activity.NewCommitIndex(rec, gs.History, gs.Reviews)}, nil
		},
	})
}
