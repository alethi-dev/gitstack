package githubinbound

import (
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock/repolocktest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
)

// TestMain runs the package's tests with review data wired to a Postgres
// database of their own, as the server wires it
// (reviewdbtest), and with their app database (dbtest).
func TestMain(m *testing.M) {
	os.Exit(reviewdbtest.Run(func() int { return dbtest.Run(func() int { return repolocktest.MainFolders(m.Run) }) }))
}
