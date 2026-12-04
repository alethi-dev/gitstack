package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// claCommentProvider records every pull request comment the App posts.
type claCommentProvider struct {
	githubapp.Provider
	comments []string
}

func (p *claCommentProvider) CreatePRComment(_ context.Context, _ registry.GitHubLink, n int, body, _ string) (githubapp.GitHubIssueComment, error) {
	p.comments = append(p.comments, strconv.Itoa(n)+": "+body)
	return githubapp.GitHubIssueComment{}, nil
}

// prCLAFixture is root/site, whose main names CLA.md as its CLA, with
// pull request #12 by the GitHub account 77 (eve-gh) imported as R1.
type prCLAFixture struct {
	srv  *Server
	ts   *httptest.Server
	rec  *registry.Repo
	prov *claCommentProvider
	rev  store.Review
	head string
	// gstore is the GitHub inbound store; wb the write-back's provider.
	gstore *githubinbound.SQLiteStore
	wb     *fakePRProvider
	// source is the bare repo standing in for GitHub; #12's head is
	// refs/pull/12/head there.
	source string
	// sync re-runs the import of #12 as the backfill poller does, with no
	// webhook naming a push, and answers its error.
	sync func() error
	// syncPush re-runs the import of #12 for a webhook reporting push.
	syncPush func(push *gitserver.PullRequestPush) error
	// materialize re-runs the import of #12 as the webhook for its opening
	// by its author (GitHub user 77) does, failing the test on error.
	materialize func()
}

func newPRCLAFixture(t *testing.T, policy string) prCLAFixture {
	t.Helper()
	const number = 12
	wb := &fakePRProvider{mergeSHA: "m1"}
	srv, ts, gstore := newPRWriteBackServer(t, wb)
	srv.cfg.PublicURL = "https://gitstack.example"
	mustCreateRepo(t, srv, "root", "site")
	ctx := context.Background()
	if err := srv.repos.SetGitHubLink(ctx, "root", "site", registry.GitHubLink{
		Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9, AllowSquashMerge: true,
	}); err != nil {
		t.Fatalf("SetGitHubLink: %v", err)
	}
	serverBare := registeredBare(t, srv, "root", "site")
	source := filepath.Join(t.TempDir(), "source.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", source).CombinedOutput(); err != nil {
		t.Fatalf("init source: %v\n%s", err, out)
	}
	files := map[string]string{"README.md": "base\n", "CLA.md": "Agree.\n"}
	if policy != "" {
		files[reviewpolicy.PolicyPath] = policy
	}
	pullRef := "refs/pull/" + strconv.Itoa(number) + "/head"
	shas := gittest.WriteCommits(t, source,
		gittest.Commit{Ref: "refs/heads/main", Message: "base", Files: files},
		gittest.Commit{Ref: pullRef, Parent: ":1", Message: "feature", Ident: "Eve <eve@example.com>",
			Files: map[string]string{"feature.txt": "hi\n"}})
	ejectMustGit(t, serverBare, "fetch", source, "+refs/heads/main:refs/heads/main")
	if err := gstore.UpsertPullRequest(ctx, githubinbound.PullRequest{
		Namespace: "root", Name: "site", Number: number, State: "open", Title: "feature",
		BaseRef: "main", BaseSHA: shas[0], HeadSHA: shas[1], HeadRef: "feature", HeadRepoFullName: "root/site",
		AuthorLogin: "eve-gh", AuthorID: 77,
		CreatedAt: "2026-06-13T00:00:00Z", UpdatedAt: "2026-06-13T00:00:00Z",
	}); err != nil {
		t.Fatalf("upsert pr: %v", err)
	}
	prov := &claCommentProvider{}
	srv.ghAppProvider = prov
	cb := gitcallbacks.NewPullRequests(gstore, func(context.Context, string, string) (string, error) { return source, nil })
	// As the server wires it: a pusher is named by their linked GitHub id.
	cb.SetAccounts(srv.users)
	prs := local.NewPullRequests(srv.cfg.RepoRoot, "00000000000000000000SYSTEM", cb)
	prs.SetRunGit(ejectRunGit)
	srv.WithGitHubMaterializer(prs, cb)
	materialize := MaterializeFunc(srv.repos, prs, srv.prMaterialized)
	syncPush := func(push *gitserver.PullRequestPush) error { return materialize(ctx, "root", "site", number, push) }
	f := prCLAFixture{srv: srv, ts: ts, prov: prov, head: shas[1], gstore: gstore, wb: wb,
		source: source, sync: func() error { return syncPush(nil) }, syncPush: syncPush, materialize: func() {
			t.Helper()
			if err := syncPush(&gitserver.PullRequestPush{SenderID: 77, Opened: true, After: shas[1]}); err != nil {
				t.Fatalf("materialize: %v", err)
			}
		}}
	f.materialize()
	rec, ok := srv.repos.Get(ctx, "root", "site")
	if !ok {
		t.Fatal("no root/site")
	}
	f.rec = rec
	loaded, err := srv.reviews.Review(ctx, repoID(rec), "R1")
	if err != nil {
		t.Fatalf("load R1: %v", err)
	}
	f.rev = loaded.Review
	return f
}

// addUser adds an account linked to GitHub account githubID.
func (f prCLAFixture) addUser(t *testing.T, handle, email string, githubID int64) users.User {
	t.Helper()
	uid, _ := ulid.New()
	u := users.User{ULID: uid, Handle: handle, DisplayName: handle, Email: email, GitHubID: githubID,
		GitHubLogin: handle + "-gh", CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := f.srv.users.Add(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	return u
}

// land is the CLA gate's verdict on landing R1, with what the land plan
// reads for it.
func (f prCLAFixture) land(t *testing.T) string {
	t.Helper()
	file, err := f.srv.mirrorPolicy(context.Background(), f.rec)
	if err != nil {
		t.Fatal(err)
	}
	cla, err := f.srv.CLAState(context.Background(), f.rec, "main", "", "")
	if err != nil {
		t.Fatal(err)
	}
	plan := gitserver.LandPlan{Branch: f.rev.BranchName, TargetReviewID: "R1", CLABlob: cla.Blob,
		Reviews: []gitserver.LandingReview{{Review: f.rev, AuthorEmails: []string{"eve@example.com"}}}}
	if lerr := f.srv.claLandErr(context.Background(), f.rec, file, plan); lerr != nil {
		return lerr.Code + ": " + lerr.Msg
	}
	return ""
}

// merge is the answer to merging #12 from GitStack: its status and code.
func (f prCLAFixture) merge(t *testing.T) string {
	t.Helper()
	res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", `{}`)
	defer res.Body.Close()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	return strconv.Itoa(res.StatusCode) + " " + body.Error.Code
}

// page is R1's CLA standing on its review page for viewer.
func (f prCLAFixture) page(t *testing.T, viewer string) *aggregate.Aggregate {
	t.Helper()
	agg := &aggregate.Aggregate{ReviewID: "R1", BranchName: f.rev.BranchName, BaseBranch: "main", Status: store.StatusOpen,
		Patchsets: []aggregate.Patchset{{Num: 1, TipSHA: f.head}}, OriginAuthor: f.rev.OriginAuthor, OriginAuthorID: f.rev.OriginAuthorID}
	agg.Capabilities.CanLand, agg.Capabilities.CanMergePR = true, true
	var key strings.Builder
	if err := f.srv.decoratePRCLA(context.Background(), f.rec, agg, f.srv.viewerOf(context.Background(), f.rec, viewer), &key); err != nil {
		t.Fatalf("decoratePRCLA: %v", err)
	}
	return agg
}

// A pull request imported into a repo with a CLA is held to its author's
// agreement as a lane is to its owner's: the land waits until the
// account linked to the author's GitHub account agrees, and an author
// with no account is told to sign in with GitHub. The App asks on the pull
// request once, when it is first imported.
func TestPRCLAGate(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "cla = \"CLA.md\"\n")
	if f.rev.OriginAuthorID != 77 {
		t.Fatalf("R1's pull request author id = %d; want 77", f.rev.OriginAuthorID)
	}
	if len(f.prov.comments) != 1 || !strings.HasPrefix(f.prov.comments[0], "12: ") ||
		!strings.Contains(f.prov.comments[0], "https://gitstack.example/root/site/reviews/R1") ||
		!strings.Contains(f.prov.comments[0], "CLA.md") {
		t.Fatalf("comments after the import = %q; want one on #12 linking R1", f.prov.comments)
	}
	f.materialize()
	if len(f.prov.comments) != 1 {
		t.Fatalf("a re-sync commented again: %q", f.prov.comments)
	}

	// No account is linked to GitHub account 77.
	if got, want := f.land(t), "cla_needs_account: @eve-gh on GitHub hasn't agreed to CLA.md; they sign in to GitStack with GitHub and agree on the review page"; got != want {
		t.Fatalf("land with no account = %q; want %q", got, want)
	}
	agg := f.page(t, "")
	if c := agg.CLA; c == nil || c.State != aggregate.CheckFailing || !c.Waiting || c.CanAgree ||
		!strings.Contains(c.Detail, "@eve-gh on GitHub") || agg.Capabilities.CanLand ||
		agg.Capabilities.LandBlockedBy == nil || *agg.Capabilities.LandBlockedBy != "cla_needs_account" || agg.Capabilities.CanMergePR {
		t.Fatalf("page with no account = %+v caps %+v", agg.CLA, agg.Capabilities)
	}
	if got := f.merge(t); got != "409 cla_needs_account" {
		t.Fatalf("Merge PR with no account = %q; want 409 cla_needs_account", got)
	}
	// The review API carries the same check, read from the real aggregate.
	res := doAuthGET(t, f.ts, "/api/v1/repos/root/site/reviews/R1", "test-token")
	var api struct {
		CLA          map[string]any `json:"cla"`
		Capabilities struct {
			CanMergePR bool `json:"can_merge_pr"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&api); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if api.CLA["state"] != "failing" || api.Capabilities.CanMergePR {
		t.Fatalf("GET R1 = cla %v, can_merge_pr %v; want failing and no merge", api.CLA, api.Capabilities.CanMergePR)
	}

	// eve signs in with GitHub account 77: the land waits on her
	// agreement, and only she can agree from the page.
	eve := f.addUser(t, "eve", "eve@example.com", 77)
	if got := f.land(t); !strings.HasPrefix(got, "cla_required: @eve hasn't agreed to CLA.md") {
		t.Fatalf("land before eve agrees = %q; want cla_required", got)
	}
	if got := f.merge(t); got != "409 cla_required" {
		t.Fatalf("Merge PR before eve agrees = %q; want 409 cla_required", got)
	}
	bob := f.addUser(t, "bob", "bob@example.com", 88)
	if c := f.page(t, bob.ULID).CLA; c == nil || c.CanAgree || c.Owner != "eve" || c.State != aggregate.CheckFailing {
		t.Fatalf("bob's view = %+v; want eve's standing, no agree", c)
	}
	if c := f.page(t, eve.ULID).CLA; c == nil || !c.CanAgree || c.State != aggregate.CheckFailing {
		t.Fatalf("eve's view = %+v; want can_agree, failing", c)
	}
	if _, err := f.srv.AgreeCLA(context.Background(), f.rec, "main", eve.ULID, "", ""); err != nil {
		t.Fatal(err)
	}
	if got := f.land(t); got != "" {
		t.Fatalf("land after eve agrees = %q; want it to go on", got)
	}
	agg = f.page(t, eve.ULID)
	if c := agg.CLA; c == nil || c.CanAgree || !c.Agreed || c.State != aggregate.CheckPassing || !agg.Capabilities.CanLand || !agg.Capabilities.CanMergePR {
		t.Fatalf("page after eve agrees = %+v caps %+v", c, agg.Capabilities)
	}
	if got := f.merge(t); got != "200 " {
		t.Fatalf("Merge PR after eve agrees = %q; want 200", got)
	}
}

// A writer's own pull request needs no agreement, and a repo without a
// cla key gates nothing and asks nobody.
func TestPRCLAGateWritersAndNoCLA(t *testing.T) {
	t.Parallel()
	t.Run("writer", func(t *testing.T) {
		f := newPRCLAFixture(t, "cla = \"CLA.md\"\n")
		f.prov.comments = nil
		root, ok := f.srv.users.ByULID(context.Background(), f.rec.OwnerULID)
		if !ok {
			t.Fatal("no repo owner")
		}
		if _, err := f.srv.users.SetGitHubAccount(context.Background(), root.ULID, users.GitHubAccount{ID: 77, Login: "eve-gh"}); err != nil {
			t.Fatal(err)
		}
		if got := f.land(t); got != "" {
			t.Fatalf("the owner's own pull request = %q; want no CLA gate", got)
		}
		if c := f.page(t, root.ULID).CLA; c != nil {
			t.Fatalf("page of the owner's pull request = %+v; want no CLA", c)
		}
		if got := f.merge(t); got != "200 " {
			t.Fatalf("Merge PR of the owner's pull request = %q; want 200", got)
		}
	})
	t.Run("no cla key", func(t *testing.T) {
		f := newPRCLAFixture(t, "")
		if len(f.prov.comments) != 0 {
			t.Fatalf("comments with no CLA = %q", f.prov.comments)
		}
		if got := f.land(t); got != "" {
			t.Fatalf("land with no CLA = %q", got)
		}
		if c := f.page(t, "").CLA; c != nil {
			t.Fatalf("page with no CLA = %+v", c)
		}
		if got := f.merge(t); got != "200 " {
			t.Fatalf("Merge PR with no CLA = %q; want 200", got)
		}
	})
}

// A commit authored with an address that is not the contributor's: the
// contributor sees which of their emails the gate accepts, but nobody
// else does, a maintainer landing or merging it included. Their emails
// are private to their account.
func TestCLAMismatchNamesTheEmailsOnlyToTheContributor(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "cla = \"CLA.md\"\n")
	// The pull request's commit is authored as eve@example.com, which is
	// not on eve's account.
	eve := f.addUser(t, "eve", "eve@private.test", 77)
	root, ok := f.srv.users.ByULID(context.Background(), f.rec.OwnerULID)
	if !ok {
		t.Fatal("no repo owner")
	}
	if c := f.page(t, eve.ULID).CLA; c == nil || c.UnknownAuthor != "eve@example.com" || !slices.Contains(c.AcceptedEmails, "eve@private.test") {
		t.Fatalf("eve's view = %+v; want the refused author and her accepted emails", c)
	}
	for name, viewer := range map[string]string{"the maintainer": root.ULID, "a signed-out reader": ""} {
		c := f.page(t, viewer).CLA
		if c == nil || c.State != aggregate.CheckFailing || c.UnknownAuthor != "eve@example.com" || len(c.AcceptedEmails) != 0 {
			t.Errorf("%s's view = %+v; want the failing check without eve's emails", name, c)
		}
	}

	file, err := f.srv.mirrorPolicy(context.Background(), f.rec)
	if err != nil {
		t.Fatal(err)
	}
	cla, err := f.srv.CLAState(context.Background(), f.rec, "main", "", "")
	if err != nil {
		t.Fatal(err)
	}
	land := func(lander string) map[string]any {
		plan := gitserver.LandPlan{Branch: f.rev.BranchName, TargetReviewID: "R1", CLABlob: cla.Blob, LanderULID: lander,
			Reviews: []gitserver.LandingReview{{Review: f.rev, AuthorEmails: []string{"eve@example.com"}}}}
		lerr := f.srv.claLandErr(context.Background(), f.rec, file, plan)
		if lerr == nil || lerr.Code != "cla_author_mismatch" {
			t.Fatalf("land by %q = %+v; want cla_author_mismatch", lander, lerr)
		}
		return lerr.Details
	}
	if d := land(root.ULID); d["accepted_emails"] != nil || d["author_email"] != "eve@example.com" {
		t.Errorf("the maintainer's land refusal details = %+v; want the author, not eve's emails", d)
	}
	if d := land(""); d["accepted_emails"] != nil {
		t.Errorf("automerge's land refusal details = %+v; want no emails", d)
	}
	if accepted, _ := land(eve.ULID)["accepted_emails"].([]string); !slices.Contains(accepted, "eve@private.test") {
		t.Errorf("eve's own land refusal names %v; want her accepted emails", accepted)
	}

	res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", `{}`)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 409 || !strings.Contains(string(body), "cla_author_mismatch") || strings.Contains(string(body), "eve@private.test") {
		t.Errorf("the maintainer's Merge PR = %d %s; want cla_author_mismatch without eve's emails", res.StatusCode, body)
	}
}

// prAuthorKey groups reviews by the pull request author's GitHub id, else
// login, and leaves a native review out.
func TestPRAuthorKey(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		rev  store.Review
		want string
	}{
		{store.Review{}, ""},
		{store.Review{OriginAuthor: "Eve-GH"}, "login:eve-gh"},
		{store.Review{OriginAuthor: "eve-gh", OriginAuthorID: 77}, "77"},
	} {
		if got := prAuthorKey(tt.rev); got != tt.want {
			t.Errorf("prAuthorKey(%+v) = %q; want %q", tt.rev, got, tt.want)
		}
	}
}

// A pull request ejected into a native stack keeps its author, so its
// native land is held to their agreement too.
func TestPRCLAGateEjected(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "cla = \"CLA.md\"\n")
	post := func(path string) (int, string) {
		t.Helper()
		res := authedPost(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1/"+path, `{}`)
		defer res.Body.Close()
		var body struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&body)
		return res.StatusCode, body.Error.Code
	}
	if status, _ := post("eject"); status != 200 {
		t.Fatalf("eject = %d", status)
	}
	if status, code := post("land"); status != 409 || code != "cla_needs_account" {
		t.Fatalf("native land of the ejected pull request = %d %s; want 409 cla_needs_account", status, code)
	}
	eve := f.addUser(t, "eve", "eve@example.com", 77)
	if status, code := post("land"); status != 409 || code != "cla_required" {
		t.Fatalf("land before eve agrees = %d %s; want 409 cla_required", status, code)
	}
	if _, err := f.srv.AgreeCLA(context.Background(), f.rec, "main", eve.ULID, "", ""); err != nil {
		t.Fatal(err)
	}
	if status, code := post("land"); status != 200 {
		t.Fatalf("land after eve agrees = %d %s; want 200", status, code)
	}
}
