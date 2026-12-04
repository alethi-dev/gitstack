// Package settingsnode wires the server settings stored in Postgres
// (internal/server/settings), loaded behind the ready gate.
package settingsnode

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/grindlemire/graft"

	serverconfig "github.com/alethi-dev/gitstack/internal/server/nodes/config"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
	"github.com/alethi-dev/gitstack/internal/server/readygate"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

const ID graft.ID = "settings"

type Output struct {
	// Store holds env's values from the start and the stored ones once the
	// gate's settings step has run, which is before any request or job.
	Store *settings.Store
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		DependsOn: []graft.ID{serverconfig.ID, dbnode.ID, readynode.ID},
		Run: func(ctx context.Context) (Output, error) {
			cfg, err := graft.Dep[serverconfig.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			rg, err := graft.Dep[readynode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			st, err := settings.New(dbn.DB, cfg.Token, settings.Options{})
			if err != nil {
				return Output{}, err
			}
			// After the database step (this node depends on the db node,
			// whose steps come first). A sealed setting that does not open
			// keeps the gate closed, the server answering 503 and the log
			// naming the setting and the fix, until the server runs with
			// the key it sealed under: a crash loop would only make it an
			// outage (readygate).
			rg.Gate.Prepare("settings", func(ctx context.Context) error {
				if err := st.Load(ctx); err != nil {
					var oe *settings.OpenError
					if errors.As(err, &oe) {
						return readygate.Waiting(err)
					}
					return err
				}
				// The usage ping's random name for this server, made once.
				_, err := st.Ensure(ctx, settings.InstanceID, uuid.NewString())
				return err
			})
			return Output{Store: st}, nil
		},
	})
}
