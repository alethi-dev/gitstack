package seednode

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// onCore runs the rest of t under a storage core of its own, as the server
// runs: the demo seed's repos are made in the truth and read through a
// cache, with review data keyed by repo id. The package's tests never run
// in parallel (Core.Use swaps a process-wide backend).
func onCore(t *testing.T) {
	t.Helper()
	repocachetest.New(t, repocachetest.Options{}).Use(t)
	reviewdbtest.KeyByID(t)
}
