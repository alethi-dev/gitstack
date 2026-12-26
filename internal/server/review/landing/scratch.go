package landing

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// Scratch is a temporary worktree of a bare repo, for the git commands that
// need one (rebase, revert). It checks out only the .gitattributes files,
// which name the merge rules git applies: a replay reads and writes the
// other files as objects, and git puts a file on disk only when it
// conflicts. Checking out the whole tree would cost the size of the repo
// for every review a land replays.
type Scratch struct {
	dir string
}

// scratchPatterns is the scratch worktree's sparse checkout: a pattern with
// no slash matches at any depth.
const scratchPatterns = ".gitattributes\n"

// scratchConfig turns the sparse checkout on. Every command in the worktree
// needs it, or git would check out what the replay touches.
var scratchConfig = []string{"-c", "core.sparseCheckout=true", "-c", "core.sparseCheckoutCone=false"}

// NewScratch adds a scratch worktree of bare, detached at commit. The caller
// closes it.
func NewScratch(ctx context.Context, bare, commit string) (*Scratch, error) {
	// git wants to make the folder itself, so the unique name is a parent's.
	parent, err := os.MkdirTemp("", "gs-scratch-")
	if err != nil {
		return nil, err
	}
	s := &Scratch{dir: filepath.Join(parent, "wt")}
	if err := s.checkout(ctx, bare, commit); err != nil {
		s.Close(bare)
		return nil, err
	}
	return s, nil
}

func (s *Scratch) checkout(ctx context.Context, bare, commit string) error {
	add := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "worktree", "add", "--no-checkout", "--detach", s.dir, commit)
	if out, err := add.CombinedOutput(); err != nil {
		return fmt.Errorf("worktree add: %w\n%s", err, out)
	}
	out, err := gitcmd.Command(ctx, s.Options(nil, nil), "rev-parse", "--path-format=absolute", "--git-path", "info/sparse-checkout").Output()
	if err != nil {
		return fmt.Errorf("find the scratch worktree's sparse checkout file: %w", err)
	}
	patterns := strings.TrimSpace(string(out))
	if err := os.MkdirAll(filepath.Dir(patterns), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(patterns, []byte(scratchPatterns), 0o644); err != nil {
		return err
	}
	if out, err := gitcmd.Command(ctx, s.Options(nil, nil), "read-tree", "-mu", "HEAD").CombinedOutput(); err != nil {
		return fmt.Errorf("fill the scratch worktree: %w\n%s", err, out)
	}
	return nil
}

// Options runs a git command in the worktree, with env and config added.
func (s *Scratch) Options(env, config []string) gitcmd.Options {
	return gitcmd.Options{Dir: s.dir, Env: env, Config: append(append([]string{}, scratchConfig...), config...)}
}

// Close removes the worktree. It takes no context: a canceled land must
// still clean up.
func (s *Scratch) Close(bare string) {
	_ = gitcmd.Command(context.Background(), gitcmd.Options{GitDir: bare}, "worktree", "remove", "--force", s.dir).Run()
	_ = os.RemoveAll(filepath.Dir(s.dir))
}
