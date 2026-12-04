// Package serve aggregates the public HTTP server and the hook unix-socket
// server into a single Output the serveAction can shut down together.
package serve

import (
	"context"
	"database/sql"
	"net"
	"net/http"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	dbnode "github.com/alethi-dev/gitstack/internal/server/nodes/db"
	githubappnode "github.com/alethi-dev/gitstack/internal/server/nodes/githubapp"
	hooksocketnode "github.com/alethi-dev/gitstack/internal/server/nodes/hooksocket"
	httpapinode "github.com/alethi-dev/gitstack/internal/server/nodes/httpapi"
	readynode "github.com/alethi-dev/gitstack/internal/server/nodes/ready"
	"github.com/alethi-dev/gitstack/internal/server/nodes/seednode"
	"github.com/alethi-dev/gitstack/internal/server/readygate"
)

const ID graft.ID = "serve"

type Output struct {
	HTTP *http.Server
	// API is the httpapi server behind HTTP: serveAction drains its git
	// subprocesses before shutting HTTP down.
	API     *httpapi.Server
	Hooks   *http.Server
	HooksLn net.Listener
	// Mirror is the GitHub mirror push queue both servers feed: serveAction
	// lets its queued pushes finish after the servers stop and before the
	// database they record into closes.
	Mirror *githubapp.Mirror
	// DB is the app database pool, surfaced so serveAction can close it on
	// shutdown.
	DB *sql.DB
	// Read is the read-only connection pool, closed on shutdown alongside DB.
	Read *sql.DB
	// Gate is the ready gate: serve adds its own boot work, runs it, and
	// holds requests behind it.
	Gate *readygate.Gate
}

func init() {
	graft.Register(graft.Node[Output]{
		ID:        ID,
		Cacheable: true,
		// seednode gates public HTTP: visitors cannot read the demo before it exists.
		// The hook unix-socket (hooksocketnode) is intentionally NOT gated on seednode —
		// the read-only demo never receives pushes.
		DependsOn: []graft.ID{httpapinode.ID, hooksocketnode.ID, seednode.ID, dbnode.ID, githubappnode.ID, readynode.ID},
		Run: func(ctx context.Context) (Output, error) {
			pub, err := graft.Dep[httpapinode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			h, err := graft.Dep[hooksocketnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			if _, err := graft.Dep[seednode.Output](ctx); err != nil {
				return Output{}, err
			}
			dbn, err := graft.Dep[dbnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			gh, err := graft.Dep[githubappnode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			rg, err := graft.Dep[readynode.Output](ctx)
			if err != nil {
				return Output{}, err
			}
			return Output{HTTP: pub.Server, API: pub.API, Hooks: h.Server, HooksLn: h.Listener, Mirror: gh.Mirror, DB: dbn.DB, Read: dbn.Read, Gate: rg.Gate}, nil
		},
	})
}
