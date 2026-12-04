// Package fixtures builds deterministic on-disk bare repos for UI snapshot and
// aggregator tests. Each constructor returns the bare-repo path under a
// repo root whose repos live on a storage core of the test's own
// (repocachetest.Root), removed when the test ends.
package fixtures

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
)

// RepoTwoBranchesThreeOpen builds a bare repo with two branches and three open
// reviews: feat-a holds R1 (position 1) and R2 (position 2); feat-b holds R3
// (position 1). No manifest blob is written.
func RepoTwoBranchesThreeOpen(t *testing.T) string {
	t.Helper()
	bare := initBare(t)
	must(t, makeReview(bare, "R1", "feat-a", 1, 1, store.PatchsetKindInitial, "add user model"))
	must(t, makeReview(bare, "R2", "feat-a", 2, 1, store.PatchsetKindInitial, "add password hashing"))
	must(t, makeReview(bare, "R3", "feat-b", 1, 1, store.PatchsetKindInitial, "add login UI"))
	return bare
}

// RepoBranchStackThreeReviews builds a bare repo with one branch ("stack")
// holding three open reviews R1..R3 in stack order, plus a manifest blob that
// fixes their bottom-up ordering. The branch head is a real commit doubling as
// R3's manifest tip: a live stack always has refs/heads/<branch>, and manifest
// readers treat a headless manifest as stale post-land leftovers.
func RepoBranchStackThreeReviews(t *testing.T) string {
	t.Helper()
	bare := initBare(t)
	head, err := seedBranchHead(bare, "stack")
	must(t, err)
	must(t, makeReview(bare, "R1", "stack", 1, 1, store.PatchsetKindInitial, "user model"))
	must(t, makeReview(bare, "R2", "stack", 2, 2, store.PatchsetKindRebase, "password hashing"))
	must(t, makeReview(bare, "R3", "stack", 3, 1, store.PatchsetKindInitial, "login UI"))
	writeManifestRows(t, bare, "stack", "", []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: strings.Repeat("1", 40)},
		{ReviewID: "R2", TipSHA: strings.Repeat("2", 40)},
		{ReviewID: "R3", TipSHA: head},
	})
	return bare
}

// seedBranchHead points refs/heads/<branch> at a fresh empty-tree commit and
// returns its SHA.
func seedBranchHead(bare, branch string) (string, error) {
	mktree := exec.Command("git", "--git-dir", bare, "mktree")
	mktree.Stdin = bytes.NewReader(nil)
	treeOut, err := mktree.Output()
	if err != nil {
		return "", err
	}
	commit := exec.Command("git", "--git-dir", bare, "commit-tree", strings.TrimSpace(string(treeOut)), "-m", "fixture head")
	commit.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.com",
		"GIT_AUTHOR_DATE=2026-05-20T10:00:00Z",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.com",
		"GIT_COMMITTER_DATE=2026-05-20T10:00:00Z",
	)
	commitOut, err := commit.Output()
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(commitOut))
	return sha, gitUpdateRef(bare, "refs/heads/"+branch, sha)
}

// RepoBranchStackWithUncoveredTip builds a two-review stack where refs/heads/stack
// has one additional commit above the top review tip. The branch manifest still
// points at R2, matching a plain branch-only push after review creation.
func RepoBranchStackWithUncoveredTip(t *testing.T) string {
	t.Helper()
	bare := initBare(t)
	SeedBranchStackWithUncoveredTip(t, bare)
	return bare
}

func SeedBranchStackWithUncoveredTip(t *testing.T, bare string) {
	t.Helper()
	// Three commits on refs/heads/stack, written straight into the bare repo
	// with the dates and identity the fixture has always used, so the ids
	// match a commit-and-push build.
	at := time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)
	ids := gittest.WriteCommits(t, bare,
		gittest.Commit{Ref: "refs/heads/stack", When: at, Ident: fixtureIdent, Message: "wire greeting package",
			Files: map[string]string{"pkg/greet/greet.go": "package greet\n\nfunc Message(name string) string { return \"hello, \" + name }\n"}},
		gittest.Commit{Ref: "refs/heads/stack", Parent: gittest.Mark(1), When: at, Ident: fixtureIdent, Message: "greet package test",
			Files: map[string]string{"pkg/greet/greet_test.go": "package greet\n\nimport \"testing\"\n\nfunc TestMessage(t *testing.T) {}\n"}},
		gittest.Commit{Ref: "refs/heads/stack", Parent: gittest.Mark(2), When: at, Ident: fixtureIdent, Message: "uncovered sandbox tip",
			Files: map[string]string{"docs/uncovered-tip.txt": "This commit is intentionally not covered by a review.\n"}},
	)
	c1, c2, c3 := ids[0], ids[1], ids[2]
	must(t, makeReviewAtTip(bare, "R1", "stack", 1, 1, store.PatchsetKindInitial, "wire greeting package", "", c1, []string{c1}))
	must(t, makeReviewAtTip(bare, "R2", "stack", 2, 1, store.PatchsetKindInitial, "greet package test", c1, c2, []string{c2}))
	writeManifestRows(t, bare, "stack", c2, []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: c1},
		{ReviewID: "R2", TipSHA: c2},
	})
	must(t, gitUpdateRef(bare, "refs/heads/stack", c3))
}

// ReviewReads is the git side's review reads over the repo at bare, which
// every fixture builds as tester/demo under its own root.
func ReviewReads(bare string) gitserver.ReviewReads {
	return local.New(rootOf(bare))
}

// Local is the git side over the repo at bare (tester/demo under its
// own root, at its test id's place: Repo names it).
func Local(bare string) *local.Server {
	return local.New(rootOf(bare))
}

// Repo is the repo id Local and ReviewReads know the fixture repo by.
func Repo() gitserver.RepoID { return repotest.RepoID("tester", "demo") }

// rootOf is the repo root a fixture bare sits under (<root>/@id/<xx>/<id>.git).
func rootOf(bare string) string {
	return filepath.Dir(filepath.Dir(filepath.Dir(bare)))
}

func initBare(t *testing.T) string {
	t.Helper()
	bare := repotest.Path(repocachetest.Root(t), "tester", "demo")
	cmd := exec.Command("git", "init", "--bare", "--initial-branch=main", bare)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v: %s", err, out)
	}
	return bare
}

func makeReview(bare, id, branch string, pos, latestNum int, latestKind, title string) error {
	return makeReviewAtTip(
		bare, id, branch, pos, latestNum, latestKind, title,
		strings.Repeat("4", 40), strings.Repeat("2", 40), []string{strings.Repeat("2", 40)},
	)
}

func makeReviewAtTip(bare, id, branch string, pos, latestNum int, latestKind, title, baseSHA, tipSHA string, commits []string) error {
	r := &store.Review{
		ReviewID:        id,
		Repo:            "tester/demo",
		BranchName:      branch,
		BaseBranch:      "main",
		PositionInStack: pos,
		Title:           title,
		Status:          store.StatusOpen,
		CreatedAt:       "2026-05-20T10:00:00Z",
		AuthorULID:      "01HX0000000000000000000000",
		// Distinct hex patterns so a future bug that confuses the SHA
		// fields surfaces in failure output.
		Patchsets: []store.Patchset{{
			Num:          latestNum,
			Kind:         latestKind,
			TipSHA:       tipSHA,
			TipTreeSHA:   strings.Repeat("3", 40),
			BaseSHA:      baseSHA,
			BaseTreeSHA:  strings.Repeat("5", 40),
			CommitSHAs:   commits,
			BranchPushID: "p1",
			CreatedAt:    "2026-05-20T10:00:00Z",
			PushedByULID: "01HX0000000000000000000000",
		}},
	}
	_, err := storetest.SaveReview(context.Background(), bare, r, "")
	return err
}

// writeManifestRows creates the branch's manifest blob ref with the given review
// ordering, using the package's canonical MarshalBlob encoding so the blob is
// byte-identical to a real push. BranchTip may be left empty so Validate skips
// the last-tip==branch_tip ancestry assertion (the real ancestry check lives
// in the pre-receive hook). The manifest is recorded as the push that wrote
// it would have recorded it (storetest.RecordManifest, a no-op on git), so
// an operation's catch-up does not take the fixture for an unrecorded push.
func writeManifestRows(t *testing.T, bare, branch, branchTip string, rows []manifest.ManifestRow) {
	t.Helper()
	m := &manifest.Manifest{Branch: branch, BranchTip: branchTip, Reviews: rows}
	body, err := manifest.MarshalBlob(m)
	must(t, err)
	blob, err := gitHashObject(bare, body)
	must(t, err)
	ref, err := refs.ManifestRef(branch)
	must(t, err)
	must(t, gitUpdateRef(bare, ref, blob))
	storetest.RecordManifest(t, bare, branch)
}

func gitHashObject(bare string, body []byte) (string, error) {
	cmd := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
	cmd.Stdin = bytes.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func gitUpdateRef(bare, ref, sha string) error {
	return exec.Command("git", "--git-dir", bare, "update-ref", ref, sha).Run()
}

// fixtureIdent is the author and committer of the fixture's commits.
const fixtureIdent = "Fixture <fixture@example.com>"

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("fixture: %v", err)
	}
}
