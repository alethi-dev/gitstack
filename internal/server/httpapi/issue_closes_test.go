package httpapi

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// fakeIssueProvider is a githubinbound.WriteBackProvider that records issue
// comments and state changes. Mutex-guarded: the land path invokes the close
// hook from a detached goroutine.
type fakeIssueProvider struct {
	mu        sync.Mutex
	comments  map[int][]string // issue number -> bodies
	setStates map[int][]string // issue number -> "state/reason"
	created   []string         // titles of the issues filed
}

func newFakeIssueProvider() *fakeIssueProvider {
	return &fakeIssueProvider{comments: map[int][]string{}, setStates: map[int][]string{}}
}

func (f *fakeIssueProvider) CreateIssueComment(_ context.Context, _ registry.GitHubLink, n int, body, _ string) (githubapp.GitHubIssueComment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments[n] = append(f.comments[n], body)
	return githubapp.GitHubIssueComment{ID: int64(1000 + n), IssueNumber: n, Body: body}, nil
}

func (f *fakeIssueProvider) SetIssueState(_ context.Context, _ registry.GitHubLink, n int, state, reason, _ string) (githubapp.GitHubIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setStates[n] = append(f.setStates[n], state+"/"+reason)
	return githubapp.GitHubIssue{Number: n, State: state, StateReason: reason}, nil
}

func (f *fakeIssueProvider) CreateIssue(_ context.Context, _ registry.GitHubLink, title, body string, labels []string, _ string) (githubapp.GitHubIssue, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, title)
	n := 100 + len(f.created)
	out := githubapp.GitHubIssue{Number: n, ID: int64(n), Title: title, Body: body, State: "open", HTMLURL: "https://github.com/root/site/issues/" + strconv.Itoa(n)}
	for _, l := range labels {
		out.Labels = append(out.Labels, githubapp.GitHubLabel{Name: l})
	}
	return out, nil
}

func (f *fakeIssueProvider) CreatePRComment(_ context.Context, _ registry.GitHubLink, n int, body, _ string) (githubapp.GitHubIssueComment, error) {
	return githubapp.GitHubIssueComment{ID: 1, IssueNumber: n, Body: body}, nil
}
func (f *fakeIssueProvider) MergePR(context.Context, registry.GitHubLink, int, string, string, string, string, string) (string, error) {
	return "", nil
}
func (f *fakeIssueProvider) ClosePR(_ context.Context, _ registry.GitHubLink, n int, _ string) (githubapp.GitHubPullRequest, error) {
	return githubapp.GitHubPullRequest{Number: n, State: "closed"}, nil
}
func (f *fakeIssueProvider) CreatePRReviewCommentReply(context.Context, registry.GitHubLink, int, int64, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (f *fakeIssueProvider) CreatePRReviewComment(context.Context, registry.GitHubLink, int, string, string, string, int, string, string) (githubapp.GitHubPRReviewComment, error) {
	return githubapp.GitHubPRReviewComment{}, nil
}
func (f *fakeIssueProvider) CreatePRReview(context.Context, registry.GitHubLink, int, githubapp.PRReviewInput, string) (githubapp.GitHubPRReview, error) {
	return githubapp.GitHubPRReview{}, nil
}

func (f *fakeIssueProvider) commentBodies(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.comments[n]...)
}

func (f *fakeIssueProvider) stateChanges(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.setStates[n]...)
}

// seedStackFixesRepo creates root/site with a GitHub link, returns the bare
// path and a registry record matching what the handlers would load.
func seedStackFixesRepo(t *testing.T, srv *Server) (string, registry.Repo) {
	t.Helper()
	mustCreateRepo(t, srv, "root", "site")
	link := registry.GitHubLink{Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9}
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", link); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	bare := registeredBare(t, srv, "root", "site")
	return bare, registry.Repo{ID: repotest.ID("root", "site"), Namespace: "root", Name: "site", GitHubLink: link}
}

// seedBranchReview persists a minimal review record on branch feat of
// root/site in the given status.
func seedBranchReview(t *testing.T, bare, id string, pos int, status, landedSHA string) {
	t.Helper()
	r := &store.Review{
		ReviewID:         id,
		Repo:             "root/site",
		BranchName:       "feat",
		BaseBranch:       "main",
		PositionInStack:  pos,
		AuthorULID:       "01HAAAAAAAAAAAAAAAAAAAAAAA",
		Title:            id,
		Status:           status,
		CreatedAt:        "2026-07-01T00:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		LandedCommitSHA:  landedSHA,
	}
	if status == store.StatusLanded {
		r.LandedAt = fmt.Sprintf("2026-07-01T00:0%d:00Z", pos%10)
	}
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatalf("seed review %s: %v", id, err)
	}
}

// setUppersAtLand records the open reviews that sat above a landed review
// when it landed, as the land journal does.
func setUppersAtLand(t *testing.T, bare, id string, uppers ...string) {
	t.Helper()
	r, blob, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatalf("load review %s: %v", id, err)
	}
	r.UppersAtLand = uppers
	if _, err := storetest.SaveReview(context.Background(), bare, r, blob); err != nil {
		t.Fatalf("save review %s: %v", id, err)
	}
}

// fakeTip returns a deterministic fake-but-valid 40-hex commit SHA for
// manifest rows in tests that never resolve them against git.
func fakeTip(i int) string {
	return fmt.Sprintf("%040d", i+1)
}

// seedManifestBlob writes the branch manifest blob ref with the given review
// rows and fixes. The autoclose scopes itself to these rows (the "current
// stack generation"), so tests must list the reviews they mean to complete.
func seedManifestBlob(t *testing.T, bare, branch string, rows []manifest.ManifestRow, fixes []int) {
	t.Helper()
	m := &manifest.Manifest{Branch: branch, Reviews: rows, Fixes: refsOf(fixes)}
	body, err := manifest.MarshalBlob(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	blob, err := refs.HashObject(context.Background(), bare, body)
	if err != nil {
		t.Fatalf("hash manifest blob: %v", err)
	}
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		t.Fatalf("manifest ref: %v", err)
	}
	if err := refs.UpdateRef(context.Background(), bare, ref, blob, ""); err != nil {
		t.Fatalf("write manifest ref: %v", err)
	}
}

// seedFixes writes the manifest as seedManifestBlob does, and the issue
// links a push of it writes.
func seedFixes(t *testing.T, srv *Server, bare, branch string, rows []manifest.ManifestRow, fixes []int) {
	t.Helper()
	seedManifestBlob(t, bare, branch, rows, fixes)
	linkFixes(t, srv, branch, fixes)
}

// linkFixes writes the issue links of fixes for the stack on branch of
// root/site, as the push that names them does.
func linkFixes(t *testing.T, srv *Server, branch string, fixes []int) {
	t.Helper()
	rec, ok := srv.repos.Get(context.Background(), "root", "site")
	if !ok {
		t.Fatal("no root/site")
	}
	srv.issues.LinkFixes(context.Background(), *rec, branch, refsOf(fixes), issues.Pusher{})
}

// completeStack reports the stack on branch completed by a land or abandon
// that closed completed, then runs the close job once.
func completeStack(t *testing.T, srv *Server, rec registry.Repo, branch string, completed ...string) {
	t.Helper()
	ctx := context.Background()
	if got, ok := srv.repos.Get(ctx, rec.Namespace, rec.Name); ok {
		rec = *got
	}
	srv.issues.StackCompleted(ctx, rec, branch, completed, connect.Actor{Handle: "root"})
	srv.issues.DeliverDue(ctx)
}

func fakeRows(ids ...string) []manifest.ManifestRow {
	rows := make([]manifest.ManifestRow, len(ids))
	for i, id := range ids {
		rows[i] = manifest.ManifestRow{ReviewID: id, TipSHA: fakeTip(i)}
	}
	return rows
}

func seedOpenIssue(t *testing.T, st *githubinbound.SQLiteStore, number int) {
	t.Helper()
	if err := st.UpsertIssue(context.Background(), githubinbound.Issue{
		Namespace: "root", Name: "site", Number: number, GitHubID: int64(number),
		Title: "bug", State: "open",
		CreatedAt: "2026-07-01T00:00:00Z", UpdatedAt: "2026-07-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed issue #%d: %v", number, err)
	}
}

func TestStackFixesCloseWhenEveryReviewLanded(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedBranchReview(t, bare, "R2", 2, store.StatusLanded, strings.Repeat("b", 40))
	seedFixes(t, srv, bare, "feat", fakeRows("R1", "R2"), []int{121, 122})
	seedOpenIssue(t, st, 121)
	seedOpenIssue(t, st, 122)

	completeStack(t, srv, rec, "feat")

	for _, n := range []int{121, 122} {
		states := prov.stateChanges(n)
		if len(states) != 1 || states[0] != "closed/completed" {
			t.Errorf("issue #%d state changes = %v, want [closed/completed]", n, states)
		}
		bodies := prov.commentBodies(n)
		if len(bodies) != 1 {
			t.Fatalf("issue #%d comments = %v, want exactly one", n, bodies)
		}
		for _, want := range []string{"`feat`", "R1 (aaaaaaaa)", "R2 (bbbbbbbb)"} {
			if !strings.Contains(bodies[0], want) {
				t.Errorf("issue #%d back-reference missing %q: %q", n, want, bodies[0])
			}
		}
		// Landed order: R1 (landed 00:01) before R2 (landed 00:02).
		if i1, i2 := strings.Index(bodies[0], "R1"), strings.Index(bodies[0], "R2"); i1 > i2 {
			t.Errorf("issue #%d back-reference not in land order: %q", n, bodies[0])
		}
		// Optimistic projection update.
		iss, ok, err := st.GetIssue(context.Background(), "root", "site", n)
		if err != nil || !ok {
			t.Fatalf("GetIssue #%d: %v %v", n, ok, err)
		}
		if iss.State != "closed" {
			t.Errorf("issue #%d projection state = %q, want closed", n, iss.State)
		}
	}
}

func TestStackFixesNotClosedWhileAReviewIsOpen(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedBranchReview(t, bare, "R2", 2, store.StatusOpen, "")
	seedFixes(t, srv, bare, "feat", fakeRows("R1", "R2"), []int{121})
	seedOpenIssue(t, st, 121)

	completeStack(t, srv, rec, "feat")

	if got := prov.stateChanges(121); len(got) != 0 {
		t.Errorf("issue must stay open while a review is open, got %v", got)
	}
	if got := prov.commentBodies(121); len(got) != 0 {
		t.Errorf("no comment expected while a review is open, got %v", got)
	}
}

func TestStackFixesNotClosedWhenEveryReviewAbandoned(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R1", 1, store.StatusAbandoned, "")
	seedBranchReview(t, bare, "R2", 2, store.StatusAbandoned, "")
	seedFixes(t, srv, bare, "feat", fakeRows("R1", "R2"), []int{121})
	seedOpenIssue(t, st, 121)

	completeStack(t, srv, rec, "feat")

	if got := prov.stateChanges(121); len(got) != 0 {
		t.Errorf("a fully abandoned stack shipped nothing; issue must stay open, got %v", got)
	}
}

func TestStackFixesCloseWithLandedPlusAbandonedMix(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedBranchReview(t, bare, "R2", 2, store.StatusAbandoned, "")
	seedFixes(t, srv, bare, "feat", fakeRows("R1", "R2"), []int{121})
	seedOpenIssue(t, st, 121)

	completeStack(t, srv, rec, "feat")

	if got := prov.stateChanges(121); len(got) != 1 || got[0] != "closed/completed" {
		t.Errorf("landed+abandoned stack is complete; state changes = %v", got)
	}
	if bodies := prov.commentBodies(121); len(bodies) != 1 || strings.Contains(bodies[0], "R2") {
		t.Errorf("back-reference should name only landed reviews: %v", bodies)
	}
	// The body must not claim every review landed — R2 was abandoned.
	if bodies := prov.commentBodies(121); len(bodies) == 1 &&
		!strings.Contains(bodies[0], "is complete (every review landed or abandoned)") {
		t.Errorf("back-reference wording should match the completion condition: %v", bodies)
	}
}

// TestStackFixesIgnoresHistoricalStackOnReusedBranch pins the generation
// scoping: review records persist forever, so a branch name reused for a new
// stack must not close the new stack's issues on the strength of the OLD
// stack's landed reviews.
func TestStackFixesIgnoresHistoricalStackOnReusedBranch(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	// Old incarnation of feat: R1+R2 landed long ago.
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedBranchReview(t, bare, "R2", 2, store.StatusLanded, strings.Repeat("b", 40))
	// Current incarnation: only R3, declared fixes #200, then abandoned.
	seedBranchReview(t, bare, "R3", 1, store.StatusAbandoned, "")
	seedFixes(t, srv, bare, "feat", fakeRows("R3"), []int{200})
	seedOpenIssue(t, st, 200)

	completeStack(t, srv, rec, "feat")

	if got := prov.stateChanges(200); len(got) != 0 {
		t.Errorf("historical landed reviews must not close the new stack's issue, got %v", got)
	}
	if got := prov.commentBodies(200); len(got) != 0 {
		t.Errorf("no back-reference expected, got %v", got)
	}
}

// TestStackFixesStrayHistoricalOpenReviewDoesNotBlock pins the inverse of the
// reuse case: an open review left over from a past incarnation of the branch
// (not in the current manifest) must not wedge the autoclose forever.
func TestStackFixesStrayHistoricalOpenReviewDoesNotBlock(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R9", 1, store.StatusOpen, "") // stray, older stack
	seedBranchReview(t, bare, "R10", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedFixes(t, srv, bare, "feat", fakeRows("R10"), []int{121})
	seedOpenIssue(t, st, 121)

	completeStack(t, srv, rec, "feat")

	if got := prov.stateChanges(121); len(got) != 1 || got[0] != "closed/completed" {
		t.Errorf("stray historical open review must not block the close, got %v", got)
	}
}

// TestStackFixesLandedRowsDroppedFromManifest pins the landed-set union: a
// land drops the landed rows from the manifest, so the autoclose links earlier
// lands to the stack through their UppersAtLand. R1 and R2 landed one at a
// time (rows gone), then abandoning R3 completes the stack.
func TestStackFixesLandedRowsDroppedFromManifest(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedBranchReview(t, bare, "R2", 2, store.StatusLanded, strings.Repeat("b", 40))
	seedBranchReview(t, bare, "R3", 3, store.StatusAbandoned, "")
	setUppersAtLand(t, bare, "R1", "R2", "R3")
	setUppersAtLand(t, bare, "R2", "R3")
	seedFixes(t, srv, bare, "feat", nil, []int{121})
	seedOpenIssue(t, st, 121)

	completeStack(t, srv, rec, "feat", "R3")

	if got := prov.stateChanges(121); len(got) != 1 || got[0] != "closed/completed" {
		t.Fatalf("stack complete once R3 is abandoned; state changes = %v", got)
	}
	bodies := prov.commentBodies(121)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "R1 (aaaaaaaa)") || !strings.Contains(bodies[0], "R2 (bbbbbbbb)") {
		t.Errorf("back-reference should name R1 and R2: %v", bodies)
	}
}

// TestStackFixesUppersAtLandIgnoresHistoricalStack pins the reuse case under
// the union: an old incarnation's landed review links only to its own
// stack-mates, never to a new stack's reviews.
func TestStackFixesUppersAtLandIgnoresHistoricalStack(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	// Old incarnation of feat: R1 landed with R2 above it, then R2 landed.
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedBranchReview(t, bare, "R2", 2, store.StatusLanded, strings.Repeat("b", 40))
	setUppersAtLand(t, bare, "R1", "R2")
	// Current incarnation: only R3, declared fixes #200, then abandoned.
	seedBranchReview(t, bare, "R3", 1, store.StatusAbandoned, "")
	seedFixes(t, srv, bare, "feat", nil, []int{200})
	seedOpenIssue(t, st, 200)

	completeStack(t, srv, rec, "feat", "R3")

	if got := prov.stateChanges(200); len(got) != 0 {
		t.Errorf("an old stack's landed reviews must not close the new stack's issue, got %v", got)
	}
	if got := prov.commentBodies(200); len(got) != 0 {
		t.Errorf("no back-reference expected, got %v", got)
	}
}

func TestStackFixesSkipsIssueAlreadyClosed(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, st := newPRWriteBackServer(t, prov)
	bare, rec := seedStackFixesRepo(t, srv)
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedFixes(t, srv, bare, "feat", fakeRows("R1"), []int{121})
	if err := st.UpsertIssue(context.Background(), githubinbound.Issue{
		Namespace: "root", Name: "site", Number: 121, GitHubID: 121,
		Title: "bug", State: "closed",
		CreatedAt: "2026-07-01T00:00:00Z", UpdatedAt: "2026-07-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	completeStack(t, srv, rec, "feat")

	if got := prov.stateChanges(121); len(got) != 0 {
		t.Errorf("already-closed issue must not be re-closed, got %v", got)
	}
	if got := prov.commentBodies(121); len(got) != 0 {
		t.Errorf("already-closed issue must not be commented on, got %v", got)
	}
}

func TestStackFixesNoopWithoutGitHubLinkOrManifest(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, _, _ := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	bare := registeredBare(t, srv, "root", "site")
	seedBranchReview(t, bare, "R1", 1, store.StatusLanded, strings.Repeat("a", 40))
	seedFixes(t, srv, bare, "feat", fakeRows("R1"), []int{121})

	// No GitHub link configured.
	rec := registry.Repo{ID: repotest.ID("root", "site"), Namespace: "root", Name: "site"}
	completeStack(t, srv, rec, "feat")
	if got := prov.stateChanges(121); len(got) != 0 {
		t.Errorf("unlinked repo must never write to GitHub, got %v", got)
	}

	// Linked, but a branch with no manifest ref (nothing declared).
	link := registry.GitHubLink{Owner: "root", Repo: "site", InstallationID: 9}
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", link); err != nil {
		t.Fatal(err)
	}
	rec.GitHubLink = link
	completeStack(t, srv, rec, "other-branch")
	if got := prov.stateChanges(121); len(got) != 0 {
		t.Errorf("branch without a manifest declared nothing, got %v", got)
	}
}

// seedStackFixesE2E builds a real two-review stack (R1, R2) on feat rooted at
// main with a manifest blob declaring fixes, plus an open projected issue for
// each fix. Reviews carry no author (empty AuthorULID) so the admin caller may
// both land and abandon them.
func seedStackFixesE2E(t *testing.T, srv *Server, st *githubinbound.SQLiteStore, bare string, fixes []int) {
	t.Helper()
	must(t, newGitCmd(bare, "symbolic-ref", "HEAD", "refs/heads/main"))
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	r1tip := commitFile(t, bare, base, "a.txt", "a\n")
	r2tip := commitFile(t, bare, r1tip, "b.txt", "b\n")
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, r1tip)
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, r1tip, r2tip)
	r1.Repo, r2.Repo = "root/site", "root/site"
	r1.AuthorULID, r2.AuthorULID = "", ""
	if _, err := storetest.SaveReview(context.Background(), bare, r1, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := storetest.SaveReview(context.Background(), bare, r2, ""); err != nil {
		t.Fatal(err)
	}
	// A real branch ref, so lands run the post-land manifest sync (which drops
	// landed rows) exactly as production does.
	mustUpdateRef(t, bare, "refs/heads/feat", r2tip)
	seedFixes(t, srv, bare, "feat", []manifest.ManifestRow{
		{ReviewID: "R1", TipSHA: r1tip},
		{ReviewID: "R2", TipSHA: r2tip},
	}, fixes)
	for _, n := range fixes {
		seedOpenIssue(t, st, n)
	}
}

// waitForClose runs the close job until the issue saw a state change or
// the deadline passes (the land queues its closes from a detached
// goroutine).
func waitForClose(srv *Server, prov *fakeIssueProvider, n int, d time.Duration) []string {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		srv.issues.DeliverDue(context.Background())
		if got := prov.stateChanges(n); len(got) > 0 {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
	return prov.stateChanges(n)
}

// TestStackFixesEndToEndFinalLandClosesIssue drives the real HTTP land path:
// a two-review stack with fixes declared; landing R1 alone must not close the
// issue, landing the rest of the stack must.
func TestStackFixesEndToEndFinalLandClosesIssue(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, ts, st := newPRWriteBackServer(t, prov)
	bare, _ := seedStackFixesRepo(t, srv)
	seedStackFixesE2E(t, srv, st, bare, []int{121})

	// Land the bottom review only: the stack is incomplete, no close.
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R1 status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()
	time.Sleep(150 * time.Millisecond) // give the detached close hook a chance to misfire
	srv.issues.DeliverDue(context.Background())
	if got := prov.stateChanges(121); len(got) != 0 {
		t.Fatalf("issue closed after a partial land: %v", got)
	}

	// Land the rest of the stack: complete, the issue closes.
	res = authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R2/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R2 status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()

	states := waitForClose(srv, prov, 121, 5*time.Second)
	if len(states) != 1 || states[0] != "closed/completed" {
		t.Fatalf("issue #121 state changes = %v, want [closed/completed]", states)
	}
	bodies := prov.commentBodies(121)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "R1") || !strings.Contains(bodies[0], "R2") {
		t.Fatalf("back-reference should name both landed reviews: %v", bodies)
	}
}

// TestStackFixesEndToEndAbandonCompletesStack drives the real HTTP abandon
// path: R1 lands, then abandoning R2 (the last open review) completes the
// stack and closes the issue with a back-reference naming only R1.
func TestStackFixesEndToEndAbandonCompletesStack(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, ts, st := newPRWriteBackServer(t, prov)
	bare, _ := seedStackFixesRepo(t, srv)
	seedStackFixesE2E(t, srv, st, bare, []int{121})

	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R1 status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()
	time.Sleep(150 * time.Millisecond)
	srv.issues.DeliverDue(context.Background())
	if got := prov.stateChanges(121); len(got) != 0 {
		t.Fatalf("issue closed after a partial land: %v", got)
	}

	res = authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R2/abandon", `{"reason":"superseded"}`)
	if res.StatusCode != 200 {
		t.Fatalf("abandon R2 status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()

	states := waitForClose(srv, prov, 121, 5*time.Second)
	if len(states) != 1 || states[0] != "closed/completed" {
		t.Fatalf("issue #121 state changes = %v, want [closed/completed]", states)
	}
	bodies := prov.commentBodies(121)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "R1") || strings.Contains(bodies[0], "R2") {
		t.Fatalf("back-reference should name only the landed R1: %v", bodies)
	}
}

// TestStackFixesEndToEndWholeStackLandInOneGo drives the real HTTP land path
// for the whole stack at once: landing R2 lands R1 with it, closes the issue,
// and the back-reference names both.
func TestStackFixesEndToEndWholeStackLandInOneGo(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, ts, st := newPRWriteBackServer(t, prov)
	bare, _ := seedStackFixesRepo(t, srv)
	seedStackFixesE2E(t, srv, st, bare, []int{121})

	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R2/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R2 status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()

	states := waitForClose(srv, prov, 121, 5*time.Second)
	if len(states) != 1 || states[0] != "closed/completed" {
		t.Fatalf("issue #121 state changes = %v, want [closed/completed]", states)
	}
	bodies := prov.commentBodies(121)
	if len(bodies) != 1 || !strings.Contains(bodies[0], "R1 (") || !strings.Contains(bodies[0], "R2 (") {
		t.Fatalf("back-reference should name both landed reviews: %v", bodies)
	}
}

// seedStackFixesStray builds a stray: the old stack R1,R2 on feat declares
// #121 and R1 lands for real (so R1.UppersAtLand = [R2]). The branch is then
// reused for a new stack R3 that is abandoned wholesale, and a push rewrites
// the manifest to no rows with fixes [200], dropping R2's row while R2 stays
// open. Returns the provider and a POST helper for review actions.
func seedStackFixesStray(t *testing.T) (*Server, *fakeIssueProvider, func(path, body string) int) {
	t.Helper()
	prov := newFakeIssueProvider()
	srv, ts, st := newPRWriteBackServer(t, prov)
	bare, _ := seedStackFixesRepo(t, srv)
	seedStackFixesE2E(t, srv, st, bare, []int{121})
	res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/R1/land", `{}`)
	if res.StatusCode != 200 {
		t.Fatalf("land R1 status %d: %s", res.StatusCode, errCode(t, res))
	}
	res.Body.Close()
	time.Sleep(150 * time.Millisecond) // let R1's detached close hook finish
	srv.issues.DeliverDue(context.Background())
	seedBranchReview(t, bare, "R3", 2, store.StatusAbandoned, "")

	// The manifest ref exists now, so seedManifestBlob's create-only write
	// would fail; compare-and-swap on the current blob instead.
	ctx := context.Background()
	body, err := manifest.MarshalBlob(&manifest.Manifest{Branch: "feat", Fixes: manifest.Refs{"#200"}})
	if err != nil {
		t.Fatal(err)
	}
	blob, err := refs.HashObject(ctx, bare, body)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := refs.ManifestRef("feat")
	if err != nil {
		t.Fatal(err)
	}
	cur, err := refs.ReadTip(ctx, bare, ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := refs.UpdateRef(ctx, bare, ref, blob, cur); err != nil {
		t.Fatal(err)
	}
	linkFixes(t, srv, "feat", []int{200})
	seedOpenIssue(t, st, 200)

	return srv, prov, func(path, body string) int {
		res := authedPost(t, ts.URL+"/api/v1/repos/root/site/reviews/"+path, body)
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Logf("POST %s: %d %s", path, res.StatusCode, errCode(t, res))
		}
		return res.StatusCode
	}
}

// TestStackFixesAbandonStrayDoesNotCloseReusedStack: abandoning the stray R2
// must not count it as completing the new stack. Counting it would pull R1 in
// through R1.UppersAtLand and close #200, which the wholly-abandoned new
// stack never shipped.
func TestStackFixesAbandonStrayDoesNotCloseReusedStack(t *testing.T) {
	t.Parallel()
	srv, prov, post := seedStackFixesStray(t)
	if code := post("R2/abandon", `{"reason":"stray"}`); code != 200 {
		t.Fatalf("abandon R2 status %d", code)
	}
	if got := waitForClose(srv, prov, 200, 1*time.Second); len(got) != 0 {
		t.Fatalf("abandoning a stray closed #200: %v %v", got, prov.commentBodies(200))
	}
}

// TestStackFixesLandStrayDoesNotCloseReusedStack: the stray R2 is not in the
// branch's stack, so landing it is refused (issue #301) and cannot count as
// completing the new stack either.
func TestStackFixesLandStrayDoesNotCloseReusedStack(t *testing.T) {
	t.Parallel()
	srv, prov, post := seedStackFixesStray(t)
	if code := post("R2/land", `{}`); code != 409 {
		t.Fatalf("land stray R2 status %d; want 409 not_in_stack", code)
	}
	if got := waitForClose(srv, prov, 200, 1*time.Second); len(got) != 0 {
		t.Fatalf("landing a stray closed #200: %v %v", got, prov.commentBodies(200))
	}
}

// refsOf is GitHub issue numbers as the references --fixes takes.
func refsOf(nums []int) manifest.Refs {
	out := manifest.Refs{}
	for _, n := range nums {
		out = append(out, "#"+strconv.Itoa(n))
	}
	return out
}
