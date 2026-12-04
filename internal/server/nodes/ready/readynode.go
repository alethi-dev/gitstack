// Package readynode wires the server's ready gate (internal/server/readygate)
// as a graft dependency: the database node adds its setup to it, nodes add
// the boot work that reads the database, the job runner waits for it, and
// serve runs it and holds requests behind it.
package readynode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/readygate"
)

const ID graft.ID = "ready"

type Output struct {
	Gate *readygate.Gate
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		Run: func(context.Context) (Output, error) {
			return Output{Gate: readygate.New()}, nil
		},
	})
}
