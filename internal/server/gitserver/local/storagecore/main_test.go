package storagecore_test

import (
	"context"
	"os"
	"testing"

	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
)

// TestMain doubles the test binary as gitstack-server's hook command and
// as the fault tests' server process. The stubs Install writes exec the
// binary that wrote them (this one, with GITSTACK_SERVER_BIN unset) as
// "<binary> hook pre-receive" or "hook post-receive", each dialing the
// hook socket the test serves in process. Review data is on a Postgres database of the
// package's own (reviewdbtest), where the storage core's tables live too.
func TestMain(m *testing.M) {
	os.Unsetenv("GITSTACK_SERVER_BIN")
	if len(os.Args) >= 3 && os.Args[1] == "hook" {
		ctx := context.Background()
		os.Exit(hookcli.Run(ctx, hookcli.WithKind(os.Args[2])))
	}
	if len(os.Args) == 3 && os.Args[1] == childArg {
		os.Exit(runChild(os.Args[2]))
	}
	reviewdbtest.Main(m)
}
