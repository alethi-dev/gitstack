package local

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
)

// TestMain runs the package's tests with review data wired to a Postgres
// database of their own, as the server's is wired (reviewdbtest). The
// storage core's tables, which onCore's tests write, live beside it.
func TestMain(m *testing.M) {
	reviewdbtest.Main(m)
}

// bareGit runs git in the bare repo at bare and returns its trimmed
// output, failing the test on an error.
func bareGit(t *testing.T, bare string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(bareGitIn(t, bare, "", args...))
}

// bareGitIn is bareGit with stdin, untrimmed.
func bareGitIn(t *testing.T, bare, stdin string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// sizeEvents records the RepoSize events a server publishes.
type sizeEvents struct {
	mu     sync.Mutex
	events []gitserver.RepoSize
}

func (p *sizeEvents) Publish(_ context.Context, ev gitserver.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s, ok := ev.(gitserver.RepoSize); ok {
		p.events = append(p.events, s)
	}
	return nil
}
