// Package confignode wires the gsadmin config file through graft, mirroring
// internal/gs/confignode. The node loads the whole File; per-command --env
// resolution happens in the CLI action via File.Resolve.
package confignode

import (
	"context"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/gsadmin/config"
)

const ID graft.ID = "gsadmin-config"

type Output struct {
	File *config.File
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		Run:       run,
	})
}

func run(ctx context.Context) (Output, error) {
	f, err := config.Load()
	if err != nil {
		return Output{}, err
	}
	return Output{File: f}, nil
}
