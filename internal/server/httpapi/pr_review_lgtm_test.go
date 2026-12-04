package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

const prReviewR1 = "/api/v1/repos/root/site/reviews/R1/pr/review"

// connectGitHub gives u a stored GitHub user token, so the page's Approve
// can act as them on GitHub.
func (f prCLAFixture) connectGitHub(t *testing.T, u users.User) {
	t.Helper()
	got, ok := f.srv.users.ByHandle(context.Background(), u.Handle)
	if !ok {
		t.Fatalf("%s missing", u.Handle)
	}
	if err := f.srv.users.SetGitHubAppTokens(context.Background(), got.ULID, users.GitHubAppTokens{
		AccessToken: sealedToken(t, u.Handle+"-gh-token"), AccessTokenExpiresAt: got.GitHubAppAccessTokenExpiresAt,
		RefreshToken: got.GitHubAppRefreshToken, RefreshTokenExpiresAt: got.GitHubAppRefreshTokenExpiresAt,
	}); err != nil {
		t.Fatal(err)
	}
}

// reviewPRAs posts the page's Approve or Request changes as token's user:
// its status and error code.
func (f prCLAFixture) reviewPRAs(t *testing.T, token, body string) string {
	t.Helper()
	res := authedPostToken(t, f.ts.URL+prReviewR1, body, token)
	defer res.Body.Close()
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return fmt.Sprintf("%d %s", res.StatusCode, out.Error.Code)
}

// reviewPRResult posts the page's Approve or Request changes as token's
// user: its status and the lgtm_error it answers.
func (f prCLAFixture) reviewPRResult(t *testing.T, token, body string) (status int, lgtmError string) {
	t.Helper()
	res := authedPostToken(t, f.ts.URL+prReviewR1, body, token)
	defer res.Body.Close()
	var out struct {
		LGTMError string `json:"lgtm_error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return res.StatusCode, out.LGTMError
}

// lgtmStatus is u's native LGTM on R1: "active", "withdrawn", or "" for none.
func (f prCLAFixture) lgtmStatus(t *testing.T, u users.User) string {
	t.Helper()
	state, err := f.srv.reviewWrites.LGTMs(context.Background(), repoID(f.rec), "R1")
	if err != nil {
		t.Fatal(err)
	}
	return state[u.ULID].Status
}

// The page's Approve on a pull request also gives the approver's native
// LGTM on the review's current patchset, by the rule a native LGTM follows,
// so a writer's approval counts toward min_lgtms and the pull request can
// merge from GitStack. Request changes takes the LGTM back.
func TestPRApproveRecordsNativeLGTM(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "[approvals]\nmin_lgtms = 1\n")
	wes, wesToken := f.addPRWriter(t, "wes")
	f.connectGitHub(t, wes)

	if f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = true before any approval")
	}
	if got := f.reviewPRAs(t, wesToken, `{"event":"APPROVE","commit_id":"`+f.head+`"}`); got != "200 " {
		t.Fatalf("approve = %q; want 200", got)
	}
	if f.wb.lastReview.CommitID != f.head {
		t.Fatalf("GitHub review named %q; want the head %s", f.wb.lastReview.CommitID, f.head)
	}
	if got := f.lgtmStatus(t, wes); got != "active" {
		t.Fatalf("wes's LGTM after Approve = %q; want active", got)
	}
	if !f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = false after a writer's Approve met min_lgtms")
	}

	body := `{"event":"REQUEST_CHANGES","body":"rename this","commit_id":"` + f.head + `"}`
	if got := f.reviewPRAs(t, wesToken, body); got != "200 " {
		t.Fatalf("request changes = %q; want 200", got)
	}
	if got := f.lgtmStatus(t, wes); got == "active" {
		t.Fatal("wes's LGTM still active after Request changes")
	}
	if f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = true after the only approver requested changes")
	}
}

// The LGTM is bound to the commit the viewer approved: when the pull
// request's head moves while GitHub is being asked, GitHub keeps the
// approval but the LGTM is refused, and the answer says so in lgtm_error.
func TestPRApproveLGTMRefusedWhenHeadMovesDuringGitHubCall(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "[approvals]\nmin_lgtms = 1\n")
	wes, wesToken := f.addPRWriter(t, "wes")
	f.connectGitHub(t, wes)

	next := gittest.WriteCommits(t, f.source, gittest.Commit{
		Ref: "refs/pull/12/head", Parent: f.head, Message: "feature 2", Ident: "Eve <eve@example.com>",
		Files: map[string]string{"feature.txt": "hi again\n"},
	})[0]
	f.wb.onReview = func() {
		ctx := context.Background()
		pr, _, err := f.gstore.GetPullRequest(ctx, "root", "site", 12)
		if err != nil {
			t.Errorf("get pr: %v", err)
			return
		}
		pr.HeadSHA = next
		pr.UpdatedAt = "2026-06-14T00:00:00Z"
		if err := f.gstore.UpsertPullRequest(ctx, pr); err != nil {
			t.Errorf("upsert pr: %v", err)
			return
		}
		if err := f.sync(); err != nil {
			t.Errorf("sync: %v", err)
		}
	}

	status, lgtmError := f.reviewPRResult(t, wesToken, `{"event":"APPROVE","commit_id":"`+f.head+`"}`)
	if status != 200 {
		t.Fatalf("approve status = %d; want 200", status)
	}
	if want := "The pull request has new commits, so your LGTM was not recorded. Review its latest patchset."; lgtmError != want {
		t.Fatalf("lgtm_error = %q; want %q", lgtmError, want)
	}
	if f.wb.lastReview.Event != "APPROVE" {
		t.Fatalf("GitHub review event = %q; want APPROVE", f.wb.lastReview.Event)
	}
	if got := f.lgtmStatus(t, wes); got != "" {
		t.Fatalf("wes's LGTM = %q; want none", got)
	}
	if f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = true with no LGTM on the latest patchset")
	}
}

// A second Approve by a writer whose LGTM is already on goes to GitHub and leaves the LGTM as it is.
func TestPRApproveAgainKeepsLGTM(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "[approvals]\nmin_lgtms = 1\n")
	wes, wesToken := f.addPRWriter(t, "wes")
	f.connectGitHub(t, wes)

	approve := `{"event":"APPROVE","commit_id":"` + f.head + `"}`
	if got := f.reviewPRAs(t, wesToken, approve); got != "200 " {
		t.Fatalf("approve = %q; want 200", got)
	}
	if got := f.lgtmStatus(t, wes); got != "active" {
		t.Fatalf("wes's LGTM after Approve = %q; want active", got)
	}

	f.wb.lastReview = githubapp.PRReviewInput{}
	status, lgtmError := f.reviewPRResult(t, wesToken, approve)
	if status != 200 {
		t.Fatalf("second approve status = %d; want 200", status)
	}
	if lgtmError != "" {
		t.Fatalf("second approve lgtm_error = %q; want none", lgtmError)
	}
	if f.wb.lastReview.Event != "APPROVE" {
		t.Fatalf("GitHub review event = %q; want APPROVE", f.wb.lastReview.Event)
	}
	if got := f.lgtmStatus(t, wes); got != "active" {
		t.Fatalf("wes's LGTM after a second Approve = %q; want active", got)
	}
	if !f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = false after a second Approve")
	}
}

// A Request changes whose LGTM was already taken back while GitHub was
// being asked did what the viewer wanted, so it answers no lgtm_error.
func TestPRRequestChangesAfterLGTMWithdrawnIsQuiet(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "[approvals]\nmin_lgtms = 1\n")
	wes, wesToken := f.addPRWriter(t, "wes")
	f.connectGitHub(t, wes)

	if got := f.reviewPRAs(t, wesToken, `{"event":"APPROVE","commit_id":"`+f.head+`"}`); got != "200 " {
		t.Fatalf("approve = %q; want 200", got)
	}
	if got := f.lgtmStatus(t, wes); got != "active" {
		t.Fatalf("wes's LGTM after Approve = %q; want active", got)
	}

	f.wb.onReview = func() {
		if err := f.srv.withdrawLGTM(context.Background(), f.rec, wes.ULID, "R1", time.Now()); err != nil {
			t.Errorf("withdraw: %v", err)
		}
	}
	body := `{"event":"REQUEST_CHANGES","body":"rename this","commit_id":"` + f.head + `"}`
	status, lgtmError := f.reviewPRResult(t, wesToken, body)
	if status != 200 {
		t.Fatalf("request changes status = %d; want 200", status)
	}
	if lgtmError != "" {
		t.Fatalf("request changes lgtm_error = %q; want none", lgtmError)
	}
	if got := f.lgtmStatus(t, wes); got == "active" {
		t.Fatal("wes's LGTM still active after Request changes")
	}
}

// The LGTM goes on the patchset the viewer saw: when GitHub's head is not
// known and the page names a commit that is not the review's latest tip,
// the approval is refused before GitHub is asked.
func TestPRApproveRefusesCommitOffLatestPatchset(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "[approvals]\nmin_lgtms = 1\n")
	wes, wesToken := f.addPRWriter(t, "wes")
	f.connectGitHub(t, wes)
	ctx := context.Background()
	pr, _, err := f.gstore.GetPullRequest(ctx, "root", "site", 12)
	if err != nil {
		t.Fatal(err)
	}
	pr.HeadSHA = ""
	pr.UpdatedAt = "2026-06-14T00:00:00Z"
	if err := f.gstore.UpsertPullRequest(ctx, pr); err != nil {
		t.Fatal(err)
	}

	other := fmt.Sprintf("%040x", 7)
	if got := f.reviewPRAs(t, wesToken, `{"event":"APPROVE","commit_id":"`+other+`"}`); got != "409 pr_head_moved" {
		t.Fatalf("approve of a commit off the latest patchset = %q; want 409 pr_head_moved", got)
	}
	if f.wb.lastReview.Event != "" {
		t.Fatalf("GitHub was asked (%+v) for an approval refused before it", f.wb.lastReview)
	}
	if got := f.lgtmStatus(t, wes); got != "" {
		t.Fatalf("wes's LGTM = %q; want none", got)
	}
}
