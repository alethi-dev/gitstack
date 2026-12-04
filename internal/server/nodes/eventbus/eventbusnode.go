// Package eventbusnode wires the in-process event bus as a graft dependency
// so both the public HTTP server (which streams events out over SSE) and
// the pre-receive hook server (which publishes review.updated when a push
// lands) share one instance. Without this, the bus would have to be a
// global, which is harder to test and reason about. The db node attaches
// the bridge that carries the bus's events to the other servers
// (events.Bridge), since it holds the database they go through.
package eventbusnode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/events"
)

const ID graft.ID = "eventbusnode"

type Output struct {
	Bus *events.Bus
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		Run:       run,
	})
}

func run(context.Context) (Output, error) {
	return Output{Bus: events.New()}, nil
}
