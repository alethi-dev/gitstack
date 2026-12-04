// Package reposizesnode wires the table of repo sizes the git side reports
// (account/reposizes), shared by the git side's publishers and the quota
// readers.
package reposizesnode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
)

const ID graft.ID = "reposizes"

type Output struct {
	Store *reposizes.Store
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{dbnode.ID},
		Run: func(ctx context.Context) (Output, error) {
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			return Output{Store: reposizes.NewRW(dbn.Read, dbn.DB)}, nil
		},
	})
}
