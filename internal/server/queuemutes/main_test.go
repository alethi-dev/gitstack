package queuemutes_test

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// TestMain runs the package's tests with their app database (dbtest).
func TestMain(m *testing.M) { dbtest.Main(m) }
