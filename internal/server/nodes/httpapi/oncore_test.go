package httpapinode

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// The package's git-side tests run under the storage core, as the server
// does: a test builds its repo with plain git in a folder of its own (the
// workbench), seeds its review data there, and storeOnCore copies the
// repo into the truth before the operations run.

// testCore is the storage core of the running test, set by onCore. The
// package's tests never run in parallel (Core.Use swaps a process-wide
// backend), so there is one at a time.
var testCore *repocachetest.Core

// onCore runs the rest of t on a storage core of its own, made once per
// test, with review data keyed by repo id (a fixture writes it by the
// workbench's path, the operations by the cache's). A test calls it
// before it writes review data.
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

// OnCore is onCore, for the package's external tests.
var OnCore = onCore

// storeOnCore copies the workbench at bare (<root>/.../<id>.git) into the
// truth under the test's core.
func storeOnCore(t *testing.T, bare string) {
	t.Helper()
	onCore(t).Store(t, strings.TrimSuffix(filepath.Base(bare), ".git"), bare)
}
