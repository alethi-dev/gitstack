package local

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// The package's tests run their operations under the storage core, as
// the server does: a fixture builds its repo with plain git in a folder
// of its own (the workbench, at the repo's path under the test's root),
// storeOnCore copies it into the truth, and from then on the operations
// read and write the repo's cache. A test that changes the workbench
// afterwards sends the change on with sendToCore, and reads what an
// operation wrote from coreDir, never from the workbench.

// testCore is the storage core of the running test, set by onCore. The
// package's tests never run in parallel (Core.Use swaps a process-wide
// backend), so there is one at a time.
var testCore *repocachetest.Core

// onCore runs the rest of t on a storage core of its own, made once per
// test: repolock's backend, with review data keyed by repo id (the
// fixture writes it by the workbench's path, the operations by the
// cache's), and the repos' rows forgotten when the test ends, so the next
// test may make the same fixed repo id (repotest.ID) again.
func onCore(t *testing.T) *repocachetest.Core {
	t.Helper()
	if testCore != nil {
		return testCore
	}
	core := repocachetest.New(t, repocachetest.Options{})
	quietSizes(t)
	core.Use(t)
	reviewdbtest.KeyByID(t)
	testCore = core
	t.Cleanup(func() { testCore = nil })
	return core
}

// repoIDOf is the repo id a workbench at bare (<root>/.../<id>.git) is
// named for.
func repoIDOf(bare string) string {
	return strings.TrimSuffix(filepath.Base(bare), ".git")
}

// storeOnCore copies the workbench at bare into the truth under the test's
// core (onCore), as the repo's every ref and the objects they reach.
func storeOnCore(t *testing.T, bare string) {
	t.Helper()
	onCore(t).Store(t, repoIDOf(bare), bare)
}

// sendToCore sends the workbench's refs (full names) on to the truth:
// their objects to the bucket and their values through the commit step,
// forced, as a test's own write to the repo.
func sendToCore(t *testing.T, bare string, refs ...string) {
	t.Helper()
	specs := make([]string, len(refs))
	for i, r := range refs {
		specs[i] = "+" + r + ":" + r
	}
	onCore(t).Pull(t, repoIDOf(bare), bare, specs...)
}

// coreDir is the repo's cache, synced to the truth: where a test reads
// what the operations wrote to the repo at the workbench bare names.
func coreDir(t *testing.T, bare string) string {
	t.Helper()
	return onCore(t).Dir(t, repoIDOf(bare))
}
