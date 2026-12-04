package proposal

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// The package's tests run the proposal engine's operations under the
// storage core, as the server does: seedBareFiles builds the repo with
// plain git in a folder of its own (the workbench), storeOnCore copies it
// into the truth, and the tests read what the engine wrote from coreDir.

// testCore is the storage core of the running test, set by onCore. The
// package's tests never run in parallel (Core.Use swaps a process-wide
// backend), so there is one at a time.
var testCore *repocachetest.Core

// onCore runs the rest of t on a storage core of its own, made once per
// test, with review data keyed by repo id (the operations write it by the
// cache's path).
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

// repoIDOf is the repo id a workbench at bare (<root>/.../<id>.git) is
// named for.
func repoIDOf(bare string) string {
	return strings.TrimSuffix(filepath.Base(bare), ".git")
}

// storeOnCore copies the workbench at bare into the truth under the
// test's core.
func storeOnCore(t *testing.T, bare string) {
	t.Helper()
	onCore(t).Store(t, repoIDOf(bare), bare)
}

// coreDir is the repo's cache, synced to the truth: where a test reads
// what the operations wrote to the repo at the workbench bare names.
func coreDir(t *testing.T, bare string) string {
	t.Helper()
	return onCore(t).Dir(t, repoIDOf(bare))
}
