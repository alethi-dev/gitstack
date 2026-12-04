package server

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

// testLocal is the git side over the repo at bare (fixtures.LocalAt).
func testLocal(t testing.TB, bare string) *local.Server { return fixtures.LocalAt(t, bare) }

// testRepo is the repo id testLocal knows bare by.
func testRepo(t testing.TB, bare string) gitserver.RepoID { return fixtures.RepoAt(t, bare) }

// gitBytes runs git against bare for a test's own setup and checks.
func gitBytes(ctx context.Context, bare string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir", bare}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, stderr.String())
	}
	return out, nil
}

// commitTreeSHA is the tree id of the commit sha in bare.
func commitTreeSHA(ctx context.Context, bare, sha string) (string, error) {
	out, err := gitBytes(ctx, bare, "rev-parse", sha+"^{tree}")
	return strings.TrimSpace(string(out)), err
}

// deltaLocal is the git side over buildDeltaBare's repo, at its own path:
// its review records name the repo alice/site, so it must keep that id.
func deltaLocal(bare string) *local.Server {
	return local.New(filepath.Dir(filepath.Dir(filepath.Dir(bare))))
}

// deltaRepo is buildDeltaBare's repo id.
var deltaRepo = repotest.RepoID("alice", "site")
