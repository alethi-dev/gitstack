package projection_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
)

// TestMain runs the package's tests with review data wired to a Postgres
// database of their own, as the server wires it
// (reviewdbtest).
func TestMain(m *testing.M) { reviewdbtest.Main(m) }
