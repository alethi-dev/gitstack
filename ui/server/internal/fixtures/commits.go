package fixtures

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// RepoLinearHistoryWithLanding builds a bare repo whose `main` branch holds n
// sequential commits (oldest first), and one landed review (R1) whose
// LandedCommitSHA is the newest commit. Returns the bare-repo path and the
// commit SHAs in oldest→newest order. Commit subjects are "commit 1".."commit n".
func RepoLinearHistoryWithLanding(t *testing.T, n int) (bare string, shas []string) {
	t.Helper()
	bare = initBare(t)
	parent := ""
	for i := 1; i <= n; i++ {
		blob := hashObjectBare(t, bare, fmt.Sprintf("file %d contents\n", i))
		tree := mkTreeBare(t, bare, fmt.Sprintf("100644 blob %s\tfile%d.txt\n", blob, i))
		args := []string{"commit-tree", tree, "-m", fmt.Sprintf("commit %d", i)}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		sha := runBareGitOut(t, bare, args...)
		parent = sha
		shas = append(shas, sha)
	}
	must(t, gitUpdateRef(bare, "refs/heads/main", parent))
	// One landed review whose landed commit is the newest commit.
	r := &store.Review{
		ReviewID:        "R1",
		Repo:            "tester/demo",
		BranchName:      "feature",
		BaseBranch:      "main",
		PositionInStack: 1,
		Title:           "the landed feature",
		Status:          store.StatusLanded,
		CreatedAt:       "2026-05-20T10:00:00Z",
		LandedAt:        "2026-05-21T09:30:00Z",
		LandedCommitSHA: shas[len(shas)-1],
		LandedMergeKind: store.MergeKindSquash,
		AuthorULID:      "01HX0000000000000000000000",
	}
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatalf("fixture: SaveReview R1: %v", err)
	}
	return bare, shas
}

// WriteHeadRef creates or updates refs/heads/<name> to point at sha using raw
// git. Fixtures may use raw git to construct adversarial repositories: name may
// be option-shaped (e.g. "--output=x") because the full "refs/heads/<name>"
// passed to update-ref never begins with a dash.
func WriteHeadRef(t *testing.T, bare, name, sha string) {
	t.Helper()
	ref := "refs/heads/" + name
	if err := gitUpdateRef(bare, ref, sha); err != nil {
		t.Fatalf("fixture: write ref %s: %v", ref, err)
	}
}

// hashObjectBare writes content as a blob into a bare repo and returns its SHA.
func hashObjectBare(t *testing.T, bare, content string) string {
	t.Helper()
	c := newBareGit(bare, "hash-object", "-w", "--stdin")
	c.Stdin = strings.NewReader(content)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("fixture: hash-object: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// mkTreeBare builds a tree object from mktree entries and returns its SHA.
func mkTreeBare(t *testing.T, bare, entries string) string {
	t.Helper()
	c := newBareGit(bare, "mktree")
	c.Stdin = strings.NewReader(entries)
	out, err := c.Output()
	if err != nil {
		t.Fatalf("fixture: mktree: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// newBareGit builds an exec.Cmd targeting a bare repo via --git-dir.
func newBareGit(bare string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
	cmd.Env = append(cmd.Environ(),
		"GIT_AUTHOR_NAME=fix", "GIT_AUTHOR_EMAIL=fix@x",
		"GIT_COMMITTER_NAME=fix", "GIT_COMMITTER_EMAIL=fix@x",
		"GIT_AUTHOR_DATE=2026-05-20T10:00:00Z",
		"GIT_COMMITTER_DATE=2026-05-20T10:00:00Z",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	return cmd
}

// runBareGitOut runs a git command on a bare repo and returns trimmed stdout.
func runBareGitOut(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := newBareGit(bare, args...).Output()
	if err != nil {
		t.Fatalf("fixture: git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}
