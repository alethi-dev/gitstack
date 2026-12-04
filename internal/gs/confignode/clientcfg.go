package confignode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/gs/config"
)

const ID graft.ID = "clientcfg"

type Output struct {
	Config *config.Config
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	cfg, err := config.Load()
	if err != nil {
		return Output{}, err
	}
	return Output{Config: cfg}, nil
}
