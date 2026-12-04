package server_test

import (
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// TestMain removes the fixture templates (testutil's empty bare repo) after
// the run, wires review data to a Postgres database of the package's own,
// as the server wires it (reviewdbtest), and
// gives each test's repo root a storage core of its own
// (repocachetest.Route).
func TestMain(m *testing.M) {
	os.Exit(reviewdbtest.Run(func() int {
		return dbtest.Run(func() int { return repocachetest.Route(func() int { return gittest.Run(m) }) })
	}))
}
