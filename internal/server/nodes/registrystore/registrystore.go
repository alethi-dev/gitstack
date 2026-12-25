// Package registrystore wires the shared repository registry store.
package registrystore

import (
	"context"

	"github.com/grindlemire/graft"

	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

const ID graft.ID = "registrystore"

type Output struct {
	Store registry.Store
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
			// Memoized: a request reads each repo once (reqmemo), and
			// requests share what the cache of app entities keeps.
			return Output{Store: registry.Memoized(registry.Cached(registry.NewPostgresStoreRW(dbn.Read, dbn.DB), dbn.Cache))}, nil
		},
	})
}
