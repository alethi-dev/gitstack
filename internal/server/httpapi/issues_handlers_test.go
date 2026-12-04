package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The issue routes reach the issue a number names through the repo's
// tracker for "#": a comment and a close reach GitHub's write-back, a repo
// with no such tracker has no such issue, and one whose link was removed
// is refused.
func TestIssueRoutesGoThroughTheTracker(t *testing.T) {
	t.Parallel()
	prov := newFakeIssueProvider()
	srv, ts, st := newPRWriteBackServer(t, prov)
	mustCreateRepo(t, srv, "root", "site")
	seedOpenIssue(t, st, 7)
	post := func(path, body string) (int, string) {
		t.Helper()
		res := authedPost(t, ts.URL+"/api/v1/repos/root/site/issues/"+path, body)
		defer res.Body.Close()
		if res.StatusCode == 200 {
			return 200, ""
		}
		return res.StatusCode, errCode(t, res)
	}

	// No GitHub link, so no tracker answers to #7.
	if code, ec := post("7/comments", `{"body":"hi"}`); code != 404 || ec != "issue_not_found" {
		t.Fatalf("comment on an unlinked repo = %d %s, want 404 issue_not_found", code, ec)
	}

	link := registry.GitHubLink{Owner: "root", Repo: "site", RepoID: 4242, InstallationID: 9}
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", link); err != nil {
		t.Fatal(err)
	}
	if code, ec := post("7/comments", `{"body":"on it"}`); code != 200 {
		t.Fatalf("comment = %d %s", code, ec)
	}
	if code, ec := post("7/state", `{"state":"closed","reason":"not_planned"}`); code != 200 {
		t.Fatalf("close = %d %s", code, ec)
	}
	if got := prov.commentBodies(7); len(got) != 1 || got[0] != "on it" {
		t.Fatalf("comments = %v", got)
	}
	if got := prov.stateChanges(7); len(got) != 1 || got[0] != "closed/not_planned" {
		t.Fatalf("state changes = %v", got)
	}
	if code, _ := post("0/comments", `{"body":"x"}`); code != 404 {
		t.Fatalf("issue 0 = %d, want 404", code)
	}

	// The link removed: the tracker stays, and refuses writes.
	if err := srv.repos.SetGitHubLink(context.Background(), "root", "site", registry.GitHubLink{}); err != nil {
		t.Fatal(err)
	}
	if code, ec := post("7/state", `{"state":"open"}`); code != 409 || ec != "not_linked" {
		t.Fatalf("reopen on an unlinked repo = %d %s, want 409 not_linked", code, ec)
	}
	if got := prov.stateChanges(7); len(got) != 1 {
		t.Fatalf("an unlinked repo wrote to GitHub: %v", got)
	}
}
