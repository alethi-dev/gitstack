package codesearch

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
)

// testFile is one file of a test commit.
type testFile struct {
	path string
	body string
	mode string // default 100644
}

// newTestRepo creates a bare repo holding one commit of files and returns
// its git dir and commit id. It commits through fast-import, so paths need
// not be valid on the local filesystem: a path may hold a newline or a tab.
func newTestRepo(t testing.TB, files ...testFile) (gitDir, sha string) {
	t.Helper()
	gitDir = filepath.Join(t.TempDir(), "repo.git")
	gitT(t, "", "", "init", "--bare", "--quiet", gitDir)
	return gitDir, commitFiles(t, gitDir, files...)
}

// commitFiles writes a root commit of files to refs/heads/main in gitDir
// and returns its id.
func commitFiles(t testing.TB, gitDir string, files ...testFile) string {
	t.Helper()
	var in strings.Builder
	in.WriteString("commit refs/heads/main\ncommitter T <t@example.com> 0 +0000\ndata 4\nseed\n")
	for _, f := range files {
		mode := f.mode
		if mode == "" {
			mode = "100644"
		}
		fmt.Fprintf(&in, "M %s inline %s\ndata %d\n%s\n", mode, fastImportQuote(f.path), len(f.body), f.body)
	}
	gitT(t, gitDir, in.String(), "fast-import", "--quiet", "--force")
	return gitT(t, gitDir, "", "rev-parse", "refs/heads/main")
}

// fastImportQuote C-quotes a path for fast-import.
func fastImportQuote(p string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return `"` + r.Replace(p) + `"`
}

func gitT(t testing.TB, gitDir, stdin string, args ...string) string {
	t.Helper()
	if gitDir != "" {
		args = append([]string{"--git-dir", gitDir}, args...)
	}
	cmd := exec.Command("git", args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// argvRecorder wraps gitcmd.Command and records every git invocation the
// engine makes.
type argvRecorder struct {
	mu    sync.Mutex
	calls []recordedCall
}

type recordedCall struct {
	opts gitcmd.Options
	args []string
	full []string // the complete argv git ran with
}

func (r *argvRecorder) command(ctx context.Context, opts gitcmd.Options, args ...string) *exec.Cmd {
	cmd := gitcmd.Command(ctx, opts, args...)
	r.mu.Lock()
	r.calls = append(r.calls, recordedCall{opts: opts, args: slices.Clone(args), full: slices.Clone(cmd.Args)})
	r.mu.Unlock()
	return cmd
}

func (r *argvRecorder) snapshot() []recordedCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

// assertOnlySafeArgv fails unless every recorded invocation is exactly
// `ls-tree -r -z -l --end-of-options <full sha>` or `cat-file --batch`,
// against gitDir, with no extra config or environment, so no caller
// string can have reached git's argv.
func assertOnlySafeArgv(t *testing.T, rec *argvRecorder, gitDirs ...string) {
	t.Helper()
	for _, c := range rec.snapshot() {
		if !slices.Contains(gitDirs, c.opts.GitDir) || len(c.opts.Env) > 0 || len(c.opts.Config) > 0 ||
			c.opts.Hooks != gitcmd.HooksDisabled || c.opts.Network {
			t.Errorf("unexpected git options %+v", c.opts)
		}
		switch {
		case len(c.args) == 2 && c.args[0] == "cat-file" && c.args[1] == "--batch":
		case len(c.args) == 6 && slices.Equal(c.args[:5], []string{"ls-tree", "-r", "-z", "-l", "--end-of-options"}) && ValidSHA(c.args[5]):
		default:
			t.Errorf("unexpected git argv %q", c.args)
		}
		for _, a := range c.full {
			if strings.ContainsAny(a, "\n\x00;$`") {
				t.Errorf("argv element %q carries a control or shell character", a)
			}
		}
	}
}
