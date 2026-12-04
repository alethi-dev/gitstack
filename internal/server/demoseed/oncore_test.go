package demoseed_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// testCore is the storage core of the running test, set by onCore. The
// package's tests never run in parallel (Core.Use swaps a process-wide
// backend), so there is one at a time.
var testCore *repocachetest.Core

// onCore runs the rest of t under a storage core of its own, made once
// per test, as the server runs: the seed makes its repos in the truth and
// the test reads them through the core's cache (demoBare), with review
// data keyed by repo id.
func onCore(t *testing.T) *repocachetest.Core {
	t.Helper()
	if testCore != nil {
		return testCore
	}
	core := repocachetest.New(t, repocachetest.Options{})
	core.Use(t)
	reviewdbtest.KeyByID(t)
	testCore = core
	t.Cleanup(func() { testCore = nil })
	return core
}
