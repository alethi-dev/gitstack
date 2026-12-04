package vouch

import (
	"os"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// TestMain gives the accounts lookup's tests an app database (dbtest).
func TestMain(m *testing.M) { os.Exit(dbtest.Run(m.Run)) }
