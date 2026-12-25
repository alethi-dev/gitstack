package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// issuesFixture is a public repo root/site with GitStack's tracker and a
// GitHub link, as its owner root (an admin), a writer bob and alice, who
// only reads it (the repo is public).
type issuesFixture struct {
	srv  *Server
	base string
	gh   *githubinbound.PostgresStore
	prov *fakeIssueProvider
}

func newIssuesFixture(t *testing.T) issuesFixture {
	t.Helper()
	ctx := context.Background()
	dir := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ds := devices.NewPostgresStore(sqlDB)
	ids := map[string]string{}
	for _, h := range []string{"root", "alice", "bob"} {
		uid, _ := ulid.New()
		ids[h] = uid
		if err := us.Add(ctx, users.User{ULID: uid, Handle: h, IsAdmin: h == "root", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
			t.Fatal(err)
		}
		dev, _ := ulid.New()
		if err := ds.Create(ctx, devices.Device{ULID: dev, UserULID: uid, Name: h, TokenHash: auth.HashToken(h + "-token"), CreatedAt: "t"}); err != nil {
			t.Fatal(err)
		}
	}
	rps := registry.NewPostgresStore(sqlDB)
	srv, err := New(&config.Config{Listen: "127.0.0.1:0", RepoRoot: dir, PublicURL: "https://gitstack.test"}, "root-token", us, rps, sessions.NewStore(nil), ds, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithAdminDB(sqlDB)
	prov := newFakeIssueProvider()
	store := githubinbound.NewPostgresStore(sqlDB)
	wb := githubinbound.NewWriteBack(prov, store)
	srv.WithGitHubInbound(store, wb, nil, "topsecret")
	ints := integrations.NewStore(sqlDB, sqlDB, "test-secret")
	srv.WithIntegrations(ints)
	srv.WithIssues(issues.New(sqlDB, sqlDB, ints, connect.Trackers{
		githubissues.Kind:   githubissues.Tracker{Issues: store, Write: wb},
		gitstackissues.Kind: gitstackissues.New(sqlDB, sqlDB, us, "https://gitstack.test"),
	}))
	mustCreateBareRepo(t, dir, "root", "site")
	if err := rps.Create(ctx, registry.Repo{
		ID: repotest.ID("root", "site"), Namespace: "root", Name: "site", OwnerULID: ids["root"], CreatedAt: "t",
		Visibility: registry.VisibilityPublic,
	}); err != nil {
		t.Fatal(err)
	}
	mustAddRepoWriter(t, srv, "root", "site", ids["bob"])
	if err := rps.SetGitHubLink(ctx, "root", "site", registry.GitHubLink{Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return issuesFixture{srv: srv, base: ts.URL + "/api/v1/repos/root/site/issues", gh: store, prov: prov}
}

// do sends body as who ("" signed out) and answers the status, the error
// code when there is one, and the body.
func (f issuesFixture) do(t *testing.T, who, method, path, body string) (int, string, []byte) {
	t.Helper()
	req, _ := http.NewRequest(method, f.base+path, strings.NewReader(body))
	if who != "" {
		req.Header.Set("Authorization", "Bearer "+who+"-token")
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var env struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	return res.StatusCode, env.Error.Code, raw
}

func TestIssuesAPIGitStackIssues(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)

	// A reader of a public repo files an issue in the default tracker,
	// GitStack's own, but may not label it.
	if code, ec, _ := f.do(t, "alice", "POST", "", `{"title":"Flaky login","labels":["bug"]}`); code != 403 {
		t.Fatalf("reader labels on create = %d %s, want 403", code, ec)
	}
	code, ec, raw := f.do(t, "alice", "POST", "", `{"title":"Flaky login","body":"it fails"}`)
	if code != 201 {
		t.Fatalf("reader files = %d %s %s", code, ec, raw)
	}
	var made issueJSON
	if err := json.Unmarshal(raw, &made); err != nil {
		t.Fatal(err)
	}
	if made.Ref != "I1" || made.Tracker != "gitstack" || made.URL != "https://gitstack.test/root/site/issues/I1" || made.Author != "alice" {
		t.Fatalf("created %+v", made)
	}
	if code, ec, _ := f.do(t, "", "POST", "", `{"title":"anon"}`); code != 401 {
		t.Fatalf("signed out create = %d %s, want 401", code, ec)
	}

	// Anyone reads it; its author and readers comment.
	if code, ec, _ := f.do(t, "", "GET", "/I1", ""); code != 200 {
		t.Fatalf("signed out get = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "alice", "POST", "/I1/comments", `{"body":"more detail"}`); code != 200 {
		t.Fatalf("reader comment = %d %s", code, ec)
	}

	// Labels and assignees need write; only writers can be assigned.
	if code, _, _ := f.do(t, "alice", "PATCH", "/I1", `{"add_labels":["bug"]}`); code != 403 {
		t.Fatalf("reader labels = %d, want 403", code)
	}
	if code, ec, _ := f.do(t, "bob", "PATCH", "/I1", `{"add_assignees":["alice"]}`); code != 400 || ec != "assignee_not_writer" {
		t.Fatalf("assign a reader = %d %s, want 400 assignee_not_writer", code, ec)
	}
	code, ec, raw = f.do(t, "bob", "PATCH", "/I1", `{"add_labels":["bug"],"add_assignees":["bob"]}`)
	if code != 200 {
		t.Fatalf("writer labels = %d %s", code, ec)
	}
	var edited issueJSON
	_ = json.Unmarshal(raw, &edited)
	if len(edited.Labels) != 1 || edited.Labels[0].Name != "bug" || len(edited.Assignees) != 1 || edited.Assignees[0] != "bob" {
		t.Fatalf("edited %+v", edited)
	}

	// The author retitles and closes their own; a reader can't close
	// someone else's.
	if code, ec, _ := f.do(t, "bob", "POST", "", `{"title":"Bob's"}`); code != 201 {
		t.Fatalf("writer files = %d %s", code, ec)
	}
	if code, _, _ := f.do(t, "alice", "POST", "/I2/state", `{"state":"closed"}`); code != 403 {
		t.Fatalf("reader closes another's = %d, want 403", code)
	}
	if code, ec, _ := f.do(t, "alice", "PATCH", "/I1", `{"title":"Login flakes on Safari","state":"closed","reason":"not_planned"}`); code != 200 {
		t.Fatalf("author retitles and closes = %d %s", code, ec)
	}
	code, _, raw = f.do(t, "", "GET", "/I1", "")
	var got struct {
		Issue    issueJSON          `json:"issue"`
		Comments []issueCommentJSON `json:"comments"`
		Stacks   []issueStackJSON   `json:"stacks"`
	}
	_ = json.Unmarshal(raw, &got)
	if code != 200 || got.Issue.Title != "Login flakes on Safari" || got.Issue.State != "closed" || got.Issue.Reason != "not_planned" ||
		len(got.Comments) != 1 || got.Comments[0].Author != "alice" || got.Stacks == nil {
		t.Fatalf("get after = %d %+v", code, got)
	}
	if code, ec, _ := f.do(t, "alice", "GET", "/I9", ""); code != 404 || ec != "issue_not_found" {
		t.Fatalf("missing issue = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "alice", "GET", "/ENG-1", ""); code != 404 || ec != "issue_not_found" {
		t.Fatalf("unknown prefix = %d %s", code, ec)
	}
}

func TestIssuesAPIGitHubIssues(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	seedOpenIssue(t, f.gh, 7)

	// The GitHub repository is private (Public unset), so on this public
	// repo only writers see its issues.
	if code, _, _ := f.do(t, "", "GET", "/7", ""); code != 404 {
		t.Fatalf("signed out sees a private GitHub repo's issue: %d", code)
	}
	if code, _, _ := f.do(t, "alice", "GET", "/7", ""); code != 404 {
		t.Fatalf("a reader sees a private GitHub repo's issue: %d", code)
	}
	if code, ec, _ := f.do(t, "bob", "GET", "/7", ""); code != 200 {
		t.Fatalf("writer get = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "bob", "POST", "/7/comments", `{"body":"on it"}`); code != 200 {
		t.Fatalf("writer comment on GitHub = %d %s", code, ec)
	}
	if got := f.prov.commentBodies(7); len(got) != 1 {
		t.Fatalf("GitHub comments = %v", got)
	}

	// A public GitHub repository shows them; still only writers post to
	// GitHub, which they do as the App.
	if err := f.srv.repos.SetGitHubStats(context.Background(), "root", "site", 0, true, "t"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := f.do(t, "", "GET", "/7", ""); code != 200 {
		t.Fatalf("signed out on a public GitHub repo: %d", code)
	}
	if code, _, _ := f.do(t, "alice", "POST", "/7/comments", `{"body":"me too"}`); code != 403 {
		t.Fatalf("reader comment on GitHub = %d, want 403", code)
	}
	if code, ec, _ := f.do(t, "bob", "PATCH", "/7", `{"add_labels":["bug"]}`); code != 409 || ec != "issue_elsewhere" {
		t.Fatalf("label a GitHub issue = %d %s, want 409 issue_elsewhere", code, ec)
	}
}

// With a [vouch] table requiring vouches for issues, an unvouched reader
// can't file but may still comment; a denounced one may do neither. A
// writer is never asked.
func TestIssuesAPIVouch(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	files := vouchTestFiles{reviewpolicy.PolicyPath: "[vouch]\nrequire = [\"issues\"]\n"}
	useVouchFiles(f.srv, files)
	if code, ec, _ := f.do(t, "alice", "POST", "", `{"title":"x"}`); code != 403 || ec != vouch.CodeRequired {
		t.Fatalf("unvouched create = %d %s, want 403 %s", code, ec, vouch.CodeRequired)
	}
	if code, _, _ := f.do(t, "bob", "POST", "", `{"title":"x"}`); code != 201 {
		t.Fatalf("writer create = %d", code)
	}
	if code, ec, _ := f.do(t, "alice", "POST", "/I1/comments", `{"body":"x"}`); code != 200 {
		t.Fatalf("unvouched comment = %d %s, want 200", code, ec)
	}
	files[".github/VOUCHED.td"] = "-gitstack:alice spam\n"
	useVouchFiles(f.srv, files)
	if code, ec, _ := f.do(t, "alice", "POST", "/I1/comments", `{"body":"x"}`); code != 403 || ec != vouch.CodeDenounced {
		t.Fatalf("denounced comment = %d %s, want 403 %s", code, ec, vouch.CodeDenounced)
	}
}

// The list merges every tracker the viewer may see, newest update first;
// the source filter and a reference narrow it.
func TestIssuesAPIList(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	seedOpenIssue(t, f.gh, 7) // updated 2026-07-01, older than any new issue
	for _, title := range []string{"first", "second"} {
		if code, _, _ := f.do(t, "bob", "POST", "", `{"title":"`+title+`"}`); code != 201 {
			t.Fatalf("file %s = %d", title, code)
		}
	}
	list := func(who, query string) (refs []string, sources int) {
		t.Helper()
		code, ec, raw := f.do(t, who, "GET", query, "")
		if code != 200 {
			t.Fatalf("list %q = %d %s", query, code, ec)
		}
		var out struct {
			Issues  []issueJSON `json:"issues"`
			Sources []struct {
				Tracker string `json:"tracker"`
			} `json:"sources"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		for _, iss := range out.Issues {
			refs = append(refs, iss.Ref)
		}
		return refs, len(out.Sources)
	}
	if got, n := list("bob", ""); strings.Join(got, " ") != "I2 I1 #7" || n != 2 {
		t.Fatalf("writer list = %v from %d sources", got, n)
	}
	if got, n := list("", ""); strings.Join(got, " ") != "I2 I1" || n != 1 {
		t.Fatalf("signed-out list = %v from %d sources, want GitStack's only", got, n)
	}
	if got, _ := list("bob", "?source=github"); strings.Join(got, " ") != "#7" {
		t.Fatalf("github only = %v", got)
	}
	if got, _ := list("bob", "?q=I1"); strings.Join(got, " ") != "I1" {
		t.Fatalf("by reference = %v", got)
	}
	if code, _, _ := f.do(t, "bob", "GET", "?state=bogus", ""); code != 400 {
		t.Fatalf("bad state = %d", code)
	}
}

// A writer files a GitHub issue through GitStack; it is in the projection
// at once, and assigning one is refused (GitHub issues are assigned on
// GitHub).
func TestIssuesAPICreateGitHubIssue(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	code, ec, raw := f.do(t, "bob", "POST", "", `{"title":"From GitStack","body":"b","labels":["bug"],"tracker":"github"}`)
	if code != 201 {
		t.Fatalf("create on GitHub = %d %s %s", code, ec, raw)
	}
	var made issueJSON
	_ = json.Unmarshal(raw, &made)
	if made.Ref != "#101" || made.Tracker != "github" || made.SourceURL != "https://github.com/root/site/issues/101" {
		t.Fatalf("made %+v", made)
	}
	if code, _, _ := f.do(t, "bob", "GET", "/101", ""); code != 200 {
		t.Fatalf("the new GitHub issue is not in the projection: %d", code)
	}
	if code, _, _ := f.do(t, "bob", "POST", "", `{"title":"x","assignees":["bob"],"tracker":"github"}`); code != 409 {
		t.Fatalf("assign on GitHub = %d, want 409", code)
	}
	if code, _, _ := f.do(t, "alice", "POST", "", `{"title":"x","tracker":"github"}`); code != 403 {
		t.Fatalf("a reader files on GitHub = %d, want 403", code)
	}
}

// On an org's repo, a member of the org writes through the org, so they
// can be assigned as a collaborator can; an account outside it can't.
func TestIssueAssigneeOrgMember(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	ctx := context.Background()
	root, _ := f.srv.users.ByHandle(ctx, "root")
	alice, _ := f.srv.users.ByHandle(ctx, "alice")
	orgNS := registry.NewOrgNamespacePostgresStore(f.srv.sqlDB)
	if err := orgNS.Add(ctx, registry.OrgNamespace{Handle: "acme", CreatedByULID: root.ULID, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	members := registry.NewOrgMemberPostgresStore(f.srv.sqlDB)
	if err := members.Upsert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: alice.ULID, Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	f.srv.WithOrgNamespaces(orgNS)
	f.srv.WithOrgMembers(members)
	mustCreateBareRepo(t, f.srv.cfg.RepoRoot, "acme", "app")
	if err := f.srv.repos.Create(ctx, registry.Repo{ID: repotest.ID("acme", "app"), Namespace: "acme", Name: "app",
		OwnerULID: root.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	f.base = strings.Replace(f.base, "/repos/root/site/", "/repos/acme/app/", 1)
	if code, ec, raw := f.do(t, "root", "POST", "", `{"title":"t","assignees":["alice"]}`); code != 201 {
		t.Fatalf("assign an org member = %d %s %s", code, ec, raw)
	}
	if code, ec, _ := f.do(t, "root", "PATCH", "/I1", `{"add_assignees":["bob"]}`); code != 400 || ec != "assignee_not_writer" {
		t.Fatalf("assign an account outside the org = %d %s, want 400 assignee_not_writer", code, ec)
	}
}

// A GitStack label made from a name the repo's GitHub issues already use
// takes GitHub's color, on a create and on an edit; another takes its own.
func TestIssuesAPILabelTakesGitHubColor(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	if err := f.gh.UpsertIssue(context.Background(), githubinbound.Issue{
		Namespace: "root", Name: "site", Number: 7, GitHubID: 7, Title: "old", State: "open",
		Labels:    []githubinbound.Label{{Name: "later", Color: "fbca04"}, {Name: "scale-out", Color: "0e8a16"}},
		CreatedAt: "2026-07-01T00:00:00Z", UpdatedAt: "2026-07-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	code, ec, raw := f.do(t, "bob", "POST", "", `{"title":"Filed","tracker":"gitstack","labels":["Later","fresh"]}`)
	if code != 201 {
		t.Fatalf("create = %d %s", code, ec)
	}
	var made issueJSON
	_ = json.Unmarshal(raw, &made)
	colors := map[string]string{}
	for _, l := range made.Labels {
		colors[l.Name] = l.Color
	}
	if colors["Later"] != "fbca04" || colors["fresh"] == "" || colors["fresh"] == "fbca04" {
		t.Fatalf("created labels = %+v", made.Labels)
	}
	code, ec, raw = f.do(t, "bob", "PATCH", "/"+made.Ref, `{"add_labels":["scale-out"]}`)
	if code != 200 {
		t.Fatalf("edit = %d %s", code, ec)
	}
	var edited issueJSON
	_ = json.Unmarshal(raw, &edited)
	for _, l := range edited.Labels {
		if l.Name == "scale-out" && l.Color != "0e8a16" {
			t.Fatalf("scale-out color = %q, want GitHub's 0e8a16", l.Color)
		}
	}
}

// An issue closes as a duplicate of another of the repo's issues, a
// GitHub one included, which the issue then names as people type it; it
// can't repeat itself or an issue the repo lacks, and a GitHub issue does
// not close as a duplicate here.
func TestIssuesAPICloseAsDuplicate(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	seedOpenIssue(t, f.gh, 4)
	for _, title := range []string{"Conversions drift", "Partial refunds round wrong"} {
		if code, ec, _ := f.do(t, "bob", "POST", "", `{"title":"`+title+`"}`); code != 201 {
			t.Fatalf("file = %d %s", code, ec)
		}
	}
	for body, want := range map[string]string{
		`{"state":"closed","reason":"duplicate"}`:                        "duplicate_of_required",
		`{"state":"closed","reason":"duplicate","duplicate_of":"I2"}`:    "duplicate_of_self",
		`{"state":"closed","reason":"duplicate","duplicate_of":"I9"}`:    "duplicate_not_found",
		`{"state":"closed","reason":"duplicate","duplicate_of":"ENG-1"}`: "duplicate_not_found",
		`{"state":"closed","reason":"wontfix"}`:                          "bad_request",
	} {
		if code, ec, _ := f.do(t, "bob", "POST", "/I2/state", body); code != 400 || ec != want {
			t.Errorf("%s = %d %s, want 400 %s", body, code, ec, want)
		}
	}
	if code, ec, raw := f.do(t, "bob", "POST", "/I2/state", `{"state":"closed","duplicate_of":"#4"}`); code != 200 {
		t.Fatalf("close as a duplicate of #4 = %d %s %s", code, ec, raw)
	}
	_, _, raw := f.do(t, "bob", "GET", "/I2", "")
	var got struct {
		Issue issueJSON `json:"issue"`
	}
	_ = json.Unmarshal(raw, &got)
	if got.Issue.State != "closed" || got.Issue.Reason != "duplicate" || got.Issue.DuplicateOf != "#4" {
		t.Fatalf("closed as duplicate = %+v", got.Issue)
	}
	if code, ec, _ := f.do(t, "bob", "POST", "/4/state", `{"state":"closed","reason":"duplicate","duplicate_of":"I1"}`); code != 409 || ec != "duplicate_unsupported" {
		t.Fatalf("GitHub duplicate = %d %s, want 409 duplicate_unsupported", code, ec)
	}
	if code, ec, _ := f.do(t, "bob", "PATCH", "/I1", `{"state":"closed","reason":"duplicate","duplicate_of":"I2"}`); code != 200 {
		t.Fatalf("patch duplicate = %d %s", code, ec)
	}
}

// A comment's author edits it, and it reads as edited; only they may. Its
// author or a writer deletes it, and it leaves the issue; anyone else
// may not, and a GitHub comment is edited on GitHub.
func TestIssuesAPICommentEditDelete(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	seedOpenIssue(t, f.gh, 7)
	if code, ec, _ := f.do(t, "alice", "POST", "", `{"title":"Flaky login"}`); code != 201 {
		t.Fatalf("file = %d %s", code, ec)
	}
	for _, body := range []string{"first", "second"} {
		if code, ec, _ := f.do(t, "alice", "POST", "/I1/comments", `{"body":"`+body+`"}`); code != 200 {
			t.Fatalf("comment = %d %s", code, ec)
		}
	}
	comments := func() []issueCommentJSON {
		t.Helper()
		_, _, raw := f.do(t, "alice", "GET", "/I1", "")
		var got struct {
			Comments []issueCommentJSON `json:"comments"`
		}
		_ = json.Unmarshal(raw, &got)
		return got.Comments
	}
	cs := comments()
	if len(cs) != 2 {
		t.Fatalf("comments = %+v", cs)
	}
	first, second := cs[0].ID, cs[1].ID
	if code, ec, _ := f.do(t, "bob", "PATCH", "/I1/comments/"+first, `{"body":"bob's words"}`); code != 403 {
		t.Errorf("a writer edits another's comment = %d %s, want 403", code, ec)
	}
	if code, ec, _ := f.do(t, "alice", "PATCH", "/I1/comments/"+first, `{"body":" "}`); code != 400 {
		t.Errorf("edit to nothing = %d %s, want 400", code, ec)
	}
	if code, ec, _ := f.do(t, "alice", "PATCH", "/I1/comments/"+first, `{"body":"first, fixed"}`); code != 200 {
		t.Fatalf("author edits = %d %s", code, ec)
	}
	if cs := comments(); cs[0].Body != "first, fixed" || !cs[0].Edited || cs[1].Edited {
		t.Errorf("after edit = %+v", cs)
	}
	if code, ec, _ := f.do(t, "root", "DELETE", "/I1/comments/nope", ""); code != 404 || ec != "comment_not_found" {
		t.Errorf("delete a missing comment = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "bob", "DELETE", "/I1/comments/"+second, ""); code != 200 {
		t.Fatalf("a writer deletes = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "alice", "DELETE", "/I1/comments/"+first, ""); code != 200 {
		t.Fatalf("the author deletes = %d %s", code, ec)
	}
	if cs := comments(); len(cs) != 0 {
		t.Errorf("after deletes = %+v", cs)
	}
	if code, ec, _ := f.do(t, "alice", "DELETE", "/I1/comments/"+first, ""); code != 404 {
		t.Errorf("delete twice = %d %s, want 404", code, ec)
	}
	if code, ec, _ := f.do(t, "bob", "DELETE", "/7/comments/1", ""); code != 409 || ec != "issue_elsewhere" {
		t.Errorf("delete a GitHub comment = %d %s, want 409 issue_elsewhere", code, ec)
	}
}
