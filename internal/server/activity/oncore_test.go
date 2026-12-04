package activity

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// The commit index's tests read their repo through the git side under the
// storage core, as the server does: the fixture builds the repo with plain
// git in a folder of its own (the workbench), storeOnCore copies it into
// the truth, and every later change to the workbench goes on with
// sendToCore.

// testCore is the storage core of the running test, set by onCore. The
// package's tests never run in parallel (Core.Use swaps a process-wide
// backend), so there is one at a time.
var testCore *repocachetest.Core

// onCore runs the rest of t on a storage core of its own, made once per
// test, with review data keyed by repo id.
func onCore(t testing.TB) *repocachetest.Core {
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
func storeOnCore(t testing.TB, bare string) {
	t.Helper()
	onCore(t).Store(t, repoIDOf(bare), bare)
}

// sendToCore sends the workbench's refs (full names) on to the truth:
// their objects to the bucket and their values through the commit step,
// forced, as a test's own write to the repo.
func sendToCore(t testing.TB, bare string, refs ...string) {
	t.Helper()
	specs := make([]string, len(refs))
	for i, r := range refs {
		specs[i] = "+" + r + ":" + r
	}
	onCore(t).Pull(t, repoIDOf(bare), bare, specs...)
}
