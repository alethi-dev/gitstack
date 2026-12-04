package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// commitCallbacks is the app as an API commit asks it: the plan gate, the
// repo's base branch, and the events it publishes.
type commitCallbacks struct {
	gitserver.Callbacks
	refuse *gitserver.Verdict
	mu     sync.Mutex
	events []gitserver.Event
}

func (c *commitCallbacks) AuthorizePush(context.Context, gitserver.PushAuthorization) (gitserver.Verdict, error) {
	if c.refuse != nil {
		return *c.refuse, nil
	}
	return gitserver.Verdict{Allow: true}, nil
}

func (c *commitCallbacks) RepoPolicy(context.Context, gitserver.RepoID) (gitserver.RepoPolicy, error) {
	return gitserver.RepoPolicy{BaseBranch: "main"}, nil
}

func (c *commitCallbacks) Publish(_ context.Context, ev gitserver.Event) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, ev)
	return nil
}

// pushEvents are the events a push publishes, in order: the repo-size
// reports, which arrive on their own timer, are left out.
func (c *commitCallbacks) pushEvents() []gitserver.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []gitserver.Event
	for _, ev := range c.events {
		if _, size := ev.(gitserver.RepoSize); !size {
			out = append(out, ev)
		}
	}
	c.events = nil
	return out
}

type commitFixture struct {
	st   *Stacks
	cb   *commitCallbacks
	repo gitserver.RepoID
	// bare is the repo's folder as the fixture built it: under the
	// storage core (newCommitFixture) its workbench.
	bare string
	// dir is where the test reads what the operations wrote: the repo's
	// cache under the core (newCommitFixture), bare itself for a fixture
	// built and left as a plain folder (newCommitFixtureFor).
	dir string
	// main is the base branch's tip: a, dir/f, an executable run.sh and a
	// symlink link.
	main string
}

const committerULID = "01HZY3K7Q8W9X0V1T2S3R4P5N6"

// newCommitFixture is dev/repo in the truth of the test's storage core
// (onCore), built by newCommitFixtureFor in its workbench.
func newCommitFixture(t *testing.T) commitFixture {
	t.Helper()
	f := newCommitFixtureFor(t, devRepo)
	storeOnCore(t, f.bare)
	f.dir = coreDir(t, f.bare)
	return f
}

// newCommitFixtureFor builds newCommitFixture's repo for repo as a plain
// folder, stored nowhere: for a test that stores it in a core of its own
// (coreCommitFixture) and reads the folder to see what reached it.
func newCommitFixtureFor(t *testing.T, repo gitserver.RepoID) commitFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	bare := repotest.Dir(root, repo.ID)
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	blob := func(body string) string {
		sha, err := refs.HashObject(ctx, bare, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return sha
	}
	dir, err := refs.MakeTree(ctx, bare, []refs.TreeEntry{{Name: "f", SHA: blob("f\n")}})
	if err != nil {
		t.Fatal(err)
	}
	tree, err := refs.MakeTree(ctx, bare, []refs.TreeEntry{
		{Name: "a", SHA: blob("a\n")},
		{Name: "dir", SHA: dir, Type: refs.TreeEntryTree},
		{Name: "link", SHA: blob("a"), Mode: "120000"},
		{Name: "run.sh", SHA: blob("#!/bin/sh\n"), Mode: "100755"},
	})
	if err != nil {
		t.Fatal(err)
	}
	main, err := refs.CommitTree(ctx, bare, refs.CommitTreeArgs{
		Tree: tree, AuthorName: "t", AuthorEmail: "t@x", AuthorWhen: "1700000000 +0000",
		CommitterName: "t", CommitterEmail: "t@x", CommitterWhen: "1700000000 +0000", Message: "base",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := refs.ForceUpdateRef(ctx, bare, "refs/heads/main", main); err != nil {
		t.Fatal(err)
	}
	cb := &commitCallbacks{}
	return commitFixture{st: NewStacks(root, StacksConfig{}, cb), cb: cb, repo: repo, bare: bare, dir: bare, main: main}
}

func (f commitFixture) req(branch, base string, edits ...gitserver.FileEdit) gitserver.CommitFilesRequest {
	return gitserver.CommitFilesRequest{
		Repo: f.repo, Branch: branch, Base: base, Edits: edits,
		Message: "edit files\n\nbody", Author: gitserver.CommitAuthor{Name: "Dev One", Email: "dev@users.gitstack"},
		ActorULID: committerULID, DefaultBranch: "main",
	}
}

func write(path, body string) gitserver.FileEdit {
	return gitserver.FileEdit{Path: path, Content: []byte(body)}
}

// git runs git in f.dir, to read what the operations wrote.
func (f commitFixture) git(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", f.dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f commitFixture) manifest(t *testing.T, branch string) *manifest.Manifest {
	t.Helper()
	_, m, err := readBranchManifest(context.Background(), f.dir, branch)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func wantStackErr(t *testing.T, err error, status int, code string) {
	t.Helper()
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Status != status || se.Code != code {
		t.Fatalf("err = %v; want %d %s", err, status, code)
	}
}

// A commit to a new branch with a review creates the branch, the review's
// first patchset and its one-row manifest, authored as the committer, and
// publishes what a push does. A second commit on top extends the review as
// patchset 2, classified as a pushed extension is.
func TestCommitFilesNewReviewThenExtend(t *testing.T) {
	f := newCommitFixture(t)
	ctx := context.Background()
	req := f.req("fix-a", f.main, write("a", "a2\n"), write("new/n.txt", "n\n"), gitserver.FileEdit{Path: "dir/f", Delete: true})
	req.NewReview, req.Title = true, "fix: a"
	res, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	if !res.CreatedBranch || res.Base != f.main || res.Review == nil || !res.Review.Created || res.Review.Patchset != 1 || res.Review.Kind != store.PatchsetKindInitial {
		t.Fatalf("result = %+v (review %+v)", res, res.Review)
	}
	if got := f.git(t, "rev-parse", "refs/heads/fix-a"); got != res.Commit {
		t.Fatalf("branch at %s; want %s", got, res.Commit)
	}
	if got := f.git(t, "show", "-s", "--format=%P|%an <%ae>|%cn <%ce>|%B", res.Commit); got != f.main+"|Dev One <dev@users.gitstack>|Dev One <dev@users.gitstack>|edit files\n\nbody" {
		t.Errorf("commit = %q", got)
	}
	if got := f.git(t, "ls-tree", "-r", "--name-only", res.Commit); got != "a\nlink\nnew/n.txt\nrun.sh" {
		t.Errorf("tree = %q", got)
	}
	if got := f.git(t, "cat-file", "-p", res.Commit+":a"); got != "a2" {
		t.Errorf("a = %q", got)
	}
	rec, _, err := storetest.LoadReview(ctx, f.bare, res.Review.ReviewID)
	if err != nil || rec.Title != "fix: a" || rec.AuthorULID != committerULID || len(rec.Patchsets) != 1 || rec.Patchsets[0].PushedByULID != committerULID {
		t.Fatalf("review = %+v, %v", rec, err)
	}
	m := f.manifest(t, "fix-a")
	if m.BranchTip != res.Commit || len(m.Reviews) != 1 || m.Reviews[0].ReviewID != res.Review.ReviewID || m.Reviews[0].TipSHA != res.Commit {
		t.Fatalf("manifest = %+v", m)
	}
	evs := f.cb.pushEvents()
	if len(evs) != 3 {
		t.Fatalf("events = %#v; want ServerCommits, ReviewsChanged then BranchesMoved", evs)
	}
	// The commit is named as the committer's before the push's moves.
	if sc, ok := evs[0].(gitserver.ServerCommits); !ok || !slices.Equal(sc.Commits, []gitserver.ServerCommit{{SHA: res.Commit, UserULID: committerULID}}) {
		t.Errorf("first event = %#v", evs[0])
	}
	if rc, ok := evs[1].(gitserver.ReviewsChanged); !ok || rc.Cause != gitserver.CausePush || len(rc.Patchsets) != 1 || !rc.StackChanged {
		t.Errorf("second event = %#v", evs[1])
	}
	if bm, ok := evs[2].(gitserver.BranchesMoved); !ok || bm.Cause != gitserver.CausePush || bm.ActorULID != committerULID ||
		len(bm.Moves) != 1 || bm.Moves[0] != (gitserver.BranchMove{Branch: "fix-a", Old: "0000000000000000000000000000000000000000", New: res.Commit}) {
		t.Errorf("third event = %#v", evs[2])
	}

	// On top: patchset 2, an extension.
	second, err := f.st.CommitFiles(ctx, f.req("fix-a", res.Commit, write("a", "a3\n")))
	if err != nil {
		t.Fatalf("second CommitFiles: %v", err)
	}
	if second.CreatedBranch || second.Review == nil || second.Review.ReviewID != res.Review.ReviewID || second.Review.Created ||
		second.Review.Patchset != 2 || second.Review.Kind != store.PatchsetKindFastForward {
		t.Fatalf("second = %+v (review %+v)", second, second.Review)
	}
	if m := f.manifest(t, "fix-a"); m.BranchTip != second.Commit || len(m.Reviews) != 1 || m.Reviews[0].TipSHA != second.Commit {
		t.Fatalf("manifest after extend = %+v", m)
	}
}

// A commit built on a base the branch has moved past is refused, so it
// never overwrites what its author did not see; a base below the top of a
// stack is refused as a mid-stack edit. A NewReview on top opens a second
// review.
func TestCommitFilesStaleBaseAndStackTop(t *testing.T) {
	f := newCommitFixture(t)
	ctx := context.Background()
	req := f.req("stack", f.main, write("a", "1\n"))
	req.NewReview = true
	r1, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	req = f.req("stack", r1.Commit, write("a", "2\n"))
	req.NewReview, req.Title = true, "second"
	r2, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if r2.Review == nil || !r2.Review.Created || r2.Review.ReviewID == r1.Review.ReviewID || r2.Review.Patchset != 1 {
		t.Fatalf("second review = %+v", r2.Review)
	}
	if m := f.manifest(t, "stack"); len(m.Reviews) != 2 || m.Reviews[0].TipSHA != r1.Commit || m.Reviews[1].TipSHA != r2.Commit {
		t.Fatalf("manifest = %+v", m)
	}
	f.cb.pushEvents()

	_, err = f.st.CommitFiles(ctx, f.req("stack", r1.Commit, write("a", "3\n")))
	wantStackErr(t, err, 409, "mid_stack")
	_, err = f.st.CommitFiles(ctx, f.req("stack", f.main, write("a", "3\n")))
	wantStackErr(t, err, 409, "branch_moved")
	if got := f.git(t, "rev-parse", "refs/heads/stack"); got != r2.Commit {
		t.Fatalf("branch moved to %s on a refused commit", got)
	}
	if evs := f.cb.pushEvents(); len(evs) != 0 {
		t.Fatalf("refused commits published %#v", evs)
	}
}

// Without a review, a new branch just moves: no manifest, no review.
func TestCommitFilesPlainBranch(t *testing.T) {
	f := newCommitFixture(t)
	res, err := f.st.CommitFiles(context.Background(), f.req("plain", f.main, write("a", "x\n")))
	if err != nil {
		t.Fatal(err)
	}
	if res.Review != nil || !res.CreatedBranch {
		t.Fatalf("result = %+v", res)
	}
	if m := f.manifest(t, "plain"); m != nil {
		t.Fatalf("manifest = %+v; want none", m)
	}
	if evs := f.cb.pushEvents(); len(evs) != 2 {
		t.Fatalf("events = %#v; want ServerCommits, then BranchesMoved", evs)
	} else if _, ok := evs[1].(gitserver.BranchesMoved); !ok {
		t.Fatalf("event = %#v", evs[1])
	}
}

// A modified file keeps its mode; a new file is a regular file.
func TestCommitFilesModes(t *testing.T) {
	f := newCommitFixture(t)
	res, err := f.st.CommitFiles(context.Background(), f.req("modes", f.main, write("run.sh", "#!/bin/sh\necho\n"), write("bin/new.sh", "#!/bin/sh\n")))
	if err != nil {
		t.Fatal(err)
	}
	got := f.git(t, "ls-tree", "-r", res.Commit, "--", "run.sh", "bin/new.sh")
	if !strings.Contains(got, "100755 blob") || !strings.Contains(got, "100644 blob") ||
		strings.Index(got, "100644") > strings.Index(got, "100755") {
		t.Fatalf("modes = %q; want bin/new.sh 100644 and run.sh 100755", got)
	}
}

// Every refusal leaves the repo as it was, including the review record a
// NewReview carves before its push.
func TestCommitFilesRefusals(t *testing.T) {
	f := newCommitFixture(t)
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		req    gitserver.CommitFilesRequest
		status int
		code   string
	}{
		{"bad branch", f.req("-x", f.main, write("a", "x")), 400, "invalid_branch"},
		{"lock branch", f.req("x.lock", f.main, write("a", "x")), 400, "invalid_branch"},
		{"short base", f.req("b", f.main[:12], write("a", "x")), 400, "invalid_base"},
		{"unknown base", f.req("b", strings.Repeat("0", 39)+"1", write("a", "x")), 404, "unknown_base"},
		{"no edits", f.req("b", f.main), 400, "bad_request"},
		{"dot git", f.req("b", f.main, write("x/.git/config", "x")), 400, "invalid_path"},
		{"dot git upper", f.req("b", f.main, write(".GIT", "x")), 400, "invalid_path"},
		{"dotdot", f.req("b", f.main, write("x/../a", "x")), 400, "invalid_path"},
		{"absolute", f.req("b", f.main, write("/a", "x")), 400, "invalid_path"},
		{"control byte", f.req("b", f.main, write("a\nb", "x")), 400, "invalid_path"},
		{"twice", f.req("b", f.main, write("a", "x"), write("a", "y")), 400, "invalid_path"},
		{"file and folder", f.req("b", f.main, write("q", "x"), write("q/r", "y")), 422, "path_conflict"},
		{"under a file", f.req("b", f.main, write("a/b", "x")), 422, "path_conflict"},
		{"folder", f.req("b", f.main, write("dir", "x")), 422, "path_is_folder"},
		{"symlink", f.req("b", f.main, write("link", "b")), 422, "unsupported_file"},
		{"delete missing", f.req("b", f.main, gitserver.FileEdit{Path: "nope", Delete: true}), 404, "path_not_found"},
		{"no change", f.req("b", f.main, write("a", "a\n")), 422, "no_change"},
		{"base branch", f.req("main", f.main, write("a", "x")), 409, "base_branch"},
		{"ci branch", f.req("gitstack/ci/R1", f.main, write("a", "x")), 400, "invalid_push"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.req.NewReview = true
			_, err := f.st.CommitFiles(ctx, tc.req)
			wantStackErr(t, err, tc.status, tc.code)
		})
	}
	f.cb.refuse = &gitserver.Verdict{Code: "plan_readonly", Message: "gs-plan-readonly: this namespace is read-only.\n"}
	req := f.req("b", f.main, write("a", "x"))
	req.NewReview = true
	_, err := f.st.CommitFiles(ctx, req)
	wantStackErr(t, err, 403, "plan_readonly")

	if got := f.git(t, "for-each-ref", "--format=%(refname)", "refs/heads/", "refs/gitstack/branches/*/manifest"); got != "refs/heads/main" {
		t.Fatalf("refs after refusals = %q", got)
	}
	if ids, err := storetest.ListReviewIDs(ctx, f.bare); err != nil || len(ids) != 0 {
		t.Fatalf("reviews after refusals = %v, %v; want none", ids, err)
	}
	if evs := f.cb.pushEvents(); len(evs) != 0 {
		t.Fatalf("refusals published %#v", evs)
	}
}

func TestValidateCommitPath(t *testing.T) {
	for _, ok := range []string{"a", "a/b.go", ".github/workflows/ci.yml", ".gitignore", "x/.gitstack/policy.toml", "ü/ñ"} {
		if err := gitserver.ValidateCommitPath(ok); err != nil {
			t.Errorf("ValidateCommitPath(%q) = %v", ok, err)
		}
	}
	for _, bad := range []string{"", "/a", "a/", "a//b", "./a", "a/..", "a\\b", "a\x00", ".git", "a/.Git/x", ".git.", "GIT~1/x", "\xff"} {
		if err := gitserver.ValidateCommitPath(bad); err == nil {
			t.Errorf("ValidateCommitPath(%q) accepted", bad)
		}
	}
}

// Above uncovered commits (the branch moved past its top review with a
// plain push), a commit stays uncovered and the manifest is untouched,
// as gs commit there leaves it; a NewReview covers them all.
func TestCommitFilesAboveUncoveredCommits(t *testing.T) {
	f := newCommitFixture(t)
	ctx := context.Background()
	req := f.req("stack", f.main, write("a", "1\n"))
	req.NewReview = true
	r1, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := f.st.CommitFiles(ctx, f.req("stack", r1.Commit, write("a", "2\n")))
	if err != nil {
		t.Fatal(err)
	}
	if plain.Review == nil || plain.Review.Patchset != 2 {
		t.Fatalf("extend = %+v", plain.Review)
	}
	// Move the branch past the top review, as a branch-only push does.
	f.pushChild(t, "refs/heads/stack", plain.Commit)
	above := f.git(t, "rev-parse", "refs/heads/stack")
	before := f.manifest(t, "stack")
	res, err := f.st.CommitFiles(ctx, f.req("stack", above, write("a", "3\n")))
	if err != nil {
		t.Fatalf("commit above uncovered: %v", err)
	}
	if res.Review != nil {
		t.Fatalf("review = %+v; want none", res.Review)
	}
	if after := f.manifest(t, "stack"); after.BranchTip != before.BranchTip || after.Reviews[0].TipSHA != before.Reviews[0].TipSHA {
		t.Fatalf("manifest moved: %+v -> %+v", before, after)
	}
	req = f.req("stack", res.Commit, write("a", "4\n"))
	req.NewReview = true
	top, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if top.Review == nil || !top.Review.Created {
		t.Fatalf("new review = %+v", top.Review)
	}
	rec, _, err := storetest.LoadReview(ctx, f.bare, top.Review.ReviewID)
	if err != nil || len(rec.Patchsets[0].CommitSHAs) != 3 {
		t.Fatalf("new review covers %v, %v; want the two uncovered commits and its own", rec.Patchsets, err)
	}
}

// makeChild writes a commit on top of parent that changes nothing, in
// the fixture's folder bare, which must hold parent.
func (f commitFixture) makeChild(t *testing.T, parent string) string {
	t.Helper()
	return childIn(t, context.Background(), f.bare, parent)
}

// pushChild writes a commit on top of parent that changes nothing and
// moves ref from parent to it, under a write of its own on the test's
// storage core, as a branch-only push does. It returns the commit.
func (f commitFixture) pushChild(t *testing.T, ref, parent string) string {
	t.Helper()
	ctx := context.Background()
	wl, err := repolock.Acquire(ctx, repolock.Repo{ID: f.repo.ID})
	if err != nil {
		t.Fatal(err)
	}
	wctx := wl.Context(ctx)
	sha := childIn(t, wctx, wl.Dir(), parent)
	err = refs.UpdateRef(wctx, wl.Dir(), ref, sha, parent)
	if eerr := wl.End(ctx); err == nil {
		err = eerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

// childIn writes a commit on top of parent that changes nothing in the
// repo at bare.
func childIn(t *testing.T, ctx context.Context, bare, parent string) string {
	t.Helper()
	tree, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "rev-parse", parent+"^{tree}").Output()
	if err != nil {
		t.Fatalf("rev-parse %s^{tree}: %v", parent, err)
	}
	sha, err := refs.CommitTree(ctx, bare, refs.CommitTreeArgs{
		Tree: strings.TrimSpace(string(tree)), Parent: parent, AuthorName: "t", AuthorEmail: "t@x",
		AuthorWhen: "1700000000 +0000", CommitterName: "t", CommitterEmail: "t@x", CommitterWhen: "1700000000 +0000", Message: "uncovered",
	})
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

// hasObject reports whether f.dir holds sha (not counting a quarantine).
func (f commitFixture) hasObject(t *testing.T, sha string) bool {
	t.Helper()
	return exec.Command("git", "--git-dir", f.dir, "cat-file", "-e", sha).Run() == nil
}

// quarantines lists the commit quarantines left in f.dir.
func (f commitFixture) quarantines(t *testing.T) []string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(f.dir, "objects", "tmp_objdir-commit-*"))
	if err != nil {
		t.Fatal(err)
	}
	return matches
}

func blobIDOf(body string) string {
	return plumbing.ComputeHash(plumbing.BlobObject, []byte(body)).String()
}

// Objects a commit writes wait in a quarantine: a commit refused before or
// after they were built leaves none of them in the repo.
func TestCommitFilesRefusedCommitsLeaveNoObjects(t *testing.T) {
	f := newCommitFixture(t)
	ctx := context.Background()
	f.cb.refuse = &gitserver.Verdict{Code: "plan_readonly", Message: "read-only"}
	_, err := f.st.CommitFiles(ctx, f.req("b", f.main, write("x.txt", "refused by the plan gate\n")))
	wantStackErr(t, err, 403, "plan_readonly")
	f.cb.refuse = nil
	if f.hasObject(t, blobIDOf("refused by the plan gate\n")) {
		t.Error("a commit the plan gate refused wrote its blob")
	}

	first, err := f.st.CommitFiles(ctx, f.req("b", f.main, write("x.txt", "one\n")))
	if err != nil {
		t.Fatal(err)
	}
	if !f.hasObject(t, blobIDOf("one\n")) || !f.hasObject(t, first.Commit) {
		t.Fatal("an accepted commit's objects are not in the repo")
	}
	_, err = f.st.CommitFiles(ctx, f.req("b", f.main, write("x.txt", "built, then refused\n")))
	wantStackErr(t, err, 409, "branch_moved")
	if f.hasObject(t, blobIDOf("built, then refused\n")) {
		t.Error("a commit refused under the lock left its blob in the repo")
	}
	if q := f.quarantines(t); len(q) != 0 {
		t.Errorf("quarantines left behind: %v", q)
	}
}

// The new objects pass the checks receive.fsckObjects gives a push: a
// .gitmodules a clone would act on is refused, and none of it is kept.
func TestCommitFilesFsck(t *testing.T) {
	f := newCommitFixture(t)
	evil := "[submodule \"x\"]\n\tpath = x\n\turl = --upload-pack=touch /tmp/pwned\n"
	_, err := f.st.CommitFiles(context.Background(), f.req("evil", f.main, write(".gitmodules", evil)))
	wantStackErr(t, err, 422, "invalid_objects")
	var se *gitserver.StackError
	if errors.As(err, &se) && !strings.Contains(strings.ToLower(se.Message), "gitmodules") {
		t.Errorf("message = %q; want it to name the .gitmodules problem", se.Message)
	}
	if f.hasObject(t, blobIDOf(evil)) {
		t.Error("the refused .gitmodules is in the repo")
	}
	if got := f.git(t, "for-each-ref", "--format=%(refname)", "refs/heads/"); got != "refs/heads/main" {
		t.Errorf("branches = %q", got)
	}
	// An ordinary .gitmodules passes.
	ok := "[submodule \"lib\"]\n\tpath = lib\n\turl = https://example.com/lib.git\n"
	if _, err := f.st.CommitFiles(context.Background(), f.req("fine", f.main, write(".gitmodules", ok))); err != nil {
		t.Fatalf("a plain .gitmodules: %v", err)
	}
}

// Once the refs moved, a caller that hangs up changes nothing: the push is
// recorded and published as if it had stayed.
func TestCommitFilesSurvivesHangUpAfterRefMove(t *testing.T) {
	f := newCommitFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer socket.SetAfterRefMoveHook(cancel)()
	req := f.req("hangup", f.main, write("a", "x\n"))
	req.NewReview = true
	res, err := f.st.CommitFiles(ctx, req)
	if err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	if res.Review == nil || res.Review.Patchset != 1 || res.Warning != "" {
		t.Fatalf("result = %+v (review %+v)", res, res.Review)
	}
	rec, _, err := storetest.LoadReview(context.Background(), f.bare, res.Review.ReviewID)
	if err != nil || len(rec.Patchsets) != 1 {
		t.Fatalf("review = %+v, %v", rec, err)
	}
	var moved bool
	for _, ev := range f.cb.pushEvents() {
		if bm, ok := ev.(gitserver.BranchesMoved); ok && bm.Cause == gitserver.CausePush {
			moved = true
		}
	}
	if !moved {
		t.Error("no BranchesMoved published after the hang-up")
	}
}

// When recording fails after the refs moved, the commit stays on the
// branch in the truth and the cache, the review record the carve wrote
// and the manifest names stays, the branch move is still published, and
// the result says what happened.
func TestCommitFilesRecordFailureAfterRefMove(t *testing.T) {
	f := newCommitFixture(t)
	// The carve saves its record before the push; only the push's own
	// record, once the refs moved, meets the database failure.
	var refsMoved atomic.Bool
	defer socket.SetAfterRefMoveHook(func() { refsMoved.Store(true) })()
	failing(t, func(*store.Review) bool { return refsMoved.Load() })
	req := f.req("recfail", f.main, write("a", "x\n"))
	req.NewReview = true
	res, err := f.st.CommitFiles(context.Background(), req)
	if err != nil {
		t.Fatalf("CommitFiles: %v", err)
	}
	if !refsMoved.Load() {
		t.Fatal("the push never moved its refs")
	}
	if res.Warning == "" || res.Review != nil || res.Commit == "" {
		t.Fatalf("result = %+v; want the commit with a warning and no review", res)
	}
	m := f.manifest(t, "recfail")
	if len(m.Reviews) != 1 || m.Reviews[0].TipSHA != res.Commit {
		t.Fatalf("cache manifest = %+v; want one review at %s", m, res.Commit)
	}
	carved := m.Reviews[0].ReviewID
	if got := f.git(t, "rev-parse", "refs/heads/recfail"); got != res.Commit {
		t.Errorf("cache branch = %s; want %s", got, res.Commit)
	}
	truth := onCore(t).Truth(t, repoIDOf(f.bare))
	if got := truth["refs/heads/recfail"]; got != res.Commit {
		t.Errorf("truth branch = %q; want %s", got, res.Commit)
	}
	if got, want := truth["refs/gitstack/branches/recfail/manifest"], f.git(t, "rev-parse", "refs/gitstack/branches/recfail/manifest"); got != want {
		t.Errorf("truth manifest = %q; want the cache's %s", got, want)
	}
	ids, err := storetest.ListReviewIDs(context.Background(), f.bare)
	if err != nil || !slices.Equal(ids, []string{carved}) {
		t.Errorf("review records = %v, %v; want the carved %s kept", ids, err, carved)
	}
	var moved bool
	for _, ev := range f.cb.pushEvents() {
		if bm, ok := ev.(gitserver.BranchesMoved); ok && bm.Cause == gitserver.CausePush {
			moved = true
		}
	}
	if !moved {
		t.Error("no BranchesMoved published for a commit that moved the branch")
	}
}

// The fsck check writes no pack into the repo: a commit's objects are
// stored once, loose, as the quarantine held them.
func TestCommitFilesStoresObjectsOnce(t *testing.T) {
	f := newCommitFixture(t)
	packs := func() []string {
		m, err := filepath.Glob(filepath.Join(f.dir, "objects", "pack", "*"))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before := packs()
	res, err := f.st.CommitFiles(context.Background(), f.req("once", f.main, write("a", "stored once\n")))
	if err != nil {
		t.Fatal(err)
	}
	if after := packs(); len(after) != len(before) {
		t.Fatalf("pack files %v -> %v; the commit's objects were stored twice", before, after)
	}
	for _, sha := range []string{res.Commit, blobIDOf("stored once\n")} {
		if _, err := os.Stat(filepath.Join(f.dir, "objects", sha[:2], sha[2:])); err != nil {
			t.Errorf("%s is not stored loose: %v", sha, err)
		}
	}
}
