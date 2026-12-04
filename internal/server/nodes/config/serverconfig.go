// Package serverconfig is the graft node that resolves server runtime config
// and the bearer token. Cacheable leaf so multiple listeners share one load.
package serverconfig

import (
	"context"
	"fmt"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/config"
)

const ID graft.ID = "serverconfig"

// Output holds the resolved server configuration consumed by httpserver
// and any other downstream nodes.
type Output struct {
	Config *config.Config
	Token  string
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		Run:       run,
	})
}

func run(_ context.Context) (Output, error) {
	rt, err := config.LoadRuntime()
	if err != nil {
		return Output{}, fmt.Errorf("runtime config: %w", err)
	}
	return Output{
		Config: rt.Config,
		Token:  rt.Token,
	}, nil
}
