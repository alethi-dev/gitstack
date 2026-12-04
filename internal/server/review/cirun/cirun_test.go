package cirun

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestMain pins a git identity so commit-tree works on runners without one.
func TestMain(m *testing.M) {
	for k, v := range map[string]string{
		"GIT_AUTHOR_NAME":     "GitStack Test",
		"GIT_AUTHOR_EMAIL":    "test@gitstack.test",
		"GIT_COMMITTER_NAME":  "GitStack Test",
		"GIT_COMMITTER_EMAIL": "test@gitstack.test",
	} {
		_ = os.Setenv(k, v)
	}
	// Review data wired to a Postgres database of the package's own, as
	// the server wires it (reviewdbtest), and
	// the storage core's tables beside it.
	reviewdbtest.Main(m)
}

var devRepo = repotest.RepoID("dev", "repo")

// newRepo makes dev/repo under a fresh root and returns the git side over
// that root and the bare repo's path: the workbench, which the test stores
// on the core (storeOnCore) once its fixture is built.
func newRepo(t *testing.T) (*local.Server, string) {
	t.Helper()
	onCore(t)
	root := t.TempDir()
	bare := repotest.Path(root, "dev", "repo")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	return local.New(root), bare
}

func git(t *testing.T, bare string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, bare, msg string) string {
	t.Helper()
	tree := git(t, bare, "hash-object", "-t", "tree", "-w", "--stdin")
	return git(t, bare, "commit-tree", tree, "-m", msg)
}

func saveReview(t *testing.T, bare, id, status, tip string) {
	t.Helper()
	rev := &store.Review{
		ReviewID: id, Repo: "dev/repo", BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: "01HPABCDEFGHJKMNPQRSTVWXYZ", Title: id,
		Status: status, CreatedAt: "2026-09-26T00:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{Num: 1, Kind: "initial", TipSHA: tip}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
		t.Fatal(err)
	}
}

func request(t *testing.T, bare, id, sha string) {
	t.Helper()
	if err := storetest.SetCIRequest(context.Background(), bare, id, sha); err != nil {
		t.Fatal(err)
	}
}

// Sweep keeps a request whose review is open at the requested tip and
// retires the rest: a landed or abandoned review, a review that moved to a
// newer tip, and a request for a review that no longer exists. With no
// mirror there is no GitHub branch to delete, so the refs go at once.
func TestSweepRetiresStaleRequests(t *testing.T) {
	gs, bare := newRepo(t)
	a, b, c, d, old := commit(t, bare, "a"), commit(t, bare, "b"), commit(t, bare, "c"), commit(t, bare, "d"), commit(t, bare, "old")
	saveReview(t, bare, "R1", store.StatusOpen, a)
	saveReview(t, bare, "R2", store.StatusLanded, b)
	saveReview(t, bare, "R3", store.StatusAbandoned, c)
	saveReview(t, bare, "R4", store.StatusOpen, d)
	request(t, bare, "R1", a)
	request(t, bare, "R2", b)
	request(t, bare, "R3", c)
	request(t, bare, "R4", old) // R4 has since moved to d
	request(t, bare, "R9", a)   // no such review
	storeOnCore(t, bare)

	Sweep(context.Background(), gs, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo"}, nil)

	got, err := gs.CIRequests(context.Background(), devRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["R1"] != a {
		t.Fatalf("requests after sweep = %v; want only R1 at %s", got, a)
	}
}

// fakeCI is the git side's CI requests as maps: the recorded requests
// (review id to tip), the ones that read as stale, and the tip RequestCI
// records. refuse fails RequestCI and readErr every read.
type fakeCI struct {
	reqs, stale map[string]string
	tip         string
	refuse      error
	readErr     error
}

func (f *fakeCI) RequestCI(_ context.Context, _ gitserver.RepoID, reviewID string) (gitserver.CIRequest, error) {
	if f.refuse != nil {
		return gitserver.CIRequest{}, f.refuse
	}
	f.reqs[reviewID] = f.tip
	return gitserver.CIRequest{ReviewID: reviewID, Branch: "feat", TipSHA: f.tip}, nil
}

func (f *fakeCI) CIRequests(context.Context, gitserver.RepoID) (map[string]string, error) {
	return f.reqs, f.readErr
}

func (f *fakeCI) StaleCIRequests(context.Context, gitserver.RepoID) (map[string]string, error) {
	return f.stale, f.readErr
}

func (f *fakeCI) DropCIRequest(_ context.Context, _ gitserver.RepoID, reviewID, sha string) error {
	if f.reqs[reviewID] == sha {
		delete(f.reqs, reviewID)
	}
	return nil
}

// A mirror that is configured but disabled pushes nothing, so Start refuses
// and drops the request it just recorded.
func TestStartRefusesWithoutMirror(t *testing.T) {
	git := &fakeCI{reqs: map[string]string{}, tip: "a1"}
	rec := registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo",
		GitHubLink: registry.GitHubLink{Owner: "dev", Repo: "repo", InstallationID: 1, MirrorEnabled: false}}
	if _, err := Start(context.Background(), git, rec, &githubapp.Mirror{}, "R1"); err == nil {
		t.Fatal("Start succeeded without a mirror")
	}
	if len(git.reqs) != 0 {
		t.Fatalf("requests = %v; want none", git.reqs)
	}
}

// Start passes the git side's refusals through and records nothing.
func TestStartPassesRefusalsThrough(t *testing.T) {
	git := &fakeCI{reqs: map[string]string{}, refuse: &gitserver.Refusal{Code: "not_open"}}
	_, err := Start(context.Background(), git, registry.Repo{ID: repotest.ID("dev", "repo"), Namespace: "dev", Name: "repo"}, &githubapp.Mirror{}, "R1")
	var refusal *gitserver.Refusal
	if !errors.As(err, &refusal) || refusal.Code != "not_open" {
		t.Fatalf("Start on a refused review = %v; want not_open refusal", err)
	}
	if len(git.reqs) != 0 {
		t.Fatalf("requests = %v; want none", git.reqs)
	}
}

// retiredMeanwhile reports a request a write retired between RequestCI and
// the push being queued: one already dropped (nothing left to drop), or one
// now stale (drop it at its tip). A request a newer one replaced, a current
// one, and a failed read are left alone (the tip matters only when gone).
func TestRetiredMeanwhile(t *testing.T) {
	cases := []struct {
		name     string
		git      fakeCI
		wantGone bool
		wantDrop string
	}{
		{"dropped", fakeCI{reqs: map[string]string{}}, true, ""},
		{"replaced by a newer tip", fakeCI{reqs: map[string]string{"R1": "b2"}, stale: map[string]string{"R1": "b2"}}, false, ""},
		{"current", fakeCI{reqs: map[string]string{"R1": "a1"}, stale: map[string]string{}}, false, ""},
		{"stale", fakeCI{reqs: map[string]string{"R1": "a1"}, stale: map[string]string{"R1": "a1"}}, true, "a1"},
		{"read fails", fakeCI{readErr: errors.New("boom")}, false, ""},
	}
	for _, tc := range cases {
		gone, sha := retiredMeanwhile(context.Background(), &tc.git, devRepo, "R1", "a1")
		if gone != tc.wantGone || (gone && sha != tc.wantDrop) {
			t.Errorf("%s: retiredMeanwhile = %v, %q; want %v, %q", tc.name, gone, sha, tc.wantGone, tc.wantDrop)
		}
	}
}
