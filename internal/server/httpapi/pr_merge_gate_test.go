package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// addPRWriter adds an account with write access to root/site (not an
// owner) and a device token for it.
func (f prCLAFixture) addPRWriter(t *testing.T, handle string) (users.User, string) {
	t.Helper()
	uid, _ := ulid.New()
	u := users.User{ULID: uid, Handle: handle, DisplayName: handle, CreatedAt: time.Now().UTC().Format(time.RFC3339)}
	ctx := context.Background()
	if err := f.srv.users.Add(ctx, u); err != nil {
		t.Fatal(err)
	}
	token := handle + "-token"
	devID, _ := ulid.New()
	if err := f.srv.devices.Create(ctx, devices.Device{ULID: devID, UserULID: uid, Name: handle + "-device",
		TokenHash: auth.HashToken(token), CreatedAt: u.CreatedAt}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.repos.SetGrant(ctx, "root", "site", uid, registry.RoleWrite, ""); err != nil {
		t.Fatal(err)
	}
	return u, token
}

// mergeAs merges #12 (R1) from GitStack as token's user with body: its
// status and error code.
func (f prCLAFixture) mergeAs(t *testing.T, token, body string) string {
	t.Helper()
	res := authedPostToken(t, f.ts.URL+"/api/v1/repos/root/site/reviews/R1/pr/merge", body, token)
	defer res.Body.Close()
	var out struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&out)
	return strconv.Itoa(res.StatusCode) + " " + out.Error.Code
}

// canMergePR is R1's can_merge_pr for token's user, from the review API.
func (f prCLAFixture) canMergePR(t *testing.T, token string) bool {
	t.Helper()
	res := doAuthGET(t, f.ts, "/api/v1/repos/root/site/reviews/R1", token)
	defer res.Body.Close()
	var api struct {
		Capabilities struct {
			CanMergePR bool `json:"can_merge_pr"`
		} `json:"capabilities"`
	}
	if err := json.NewDecoder(res.Body).Decode(&api); err != nil {
		t.Fatal(err)
	}
	return api.Capabilities.CanMergePR
}

// Merging a pull request from GitStack is a land of its review: it is
// held to the repo's approval policy exactly as a native land is, with the
// same refusal codes, and the owner bypass applies as it does to a land.
// The review page offers the merge only when the gate would let it go.
func TestPRMergeHeldToApprovalPolicy(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, star("lgtms(1)"))
	prov := f.wb
	wes, wesToken := f.addPRWriter(t, "wes")
	lex, _ := f.addPRWriter(t, "lex")
	_ = wes

	if f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = true for a writer on an unapproved pull request")
	}
	if got := f.mergeAs(t, wesToken, `{}`); got != "409 no_lgtm" {
		t.Fatalf("writer's merge of an unapproved pull request = %q; want 409 no_lgtm", got)
	}
	if prov.lastMergeMethod != "" {
		t.Fatalf("GitHub was asked to merge (%q) an unapproved pull request", prov.lastMergeMethod)
	}

	// A repo owner lands past the approvals (owners_bypass, the default),
	// as on a native land.
	if !f.canMergePR(t, "test-token") {
		t.Fatal("can_merge_pr = false for the owner, whom owners_bypass lets land")
	}
	if got := f.mergeAs(t, "test-token", `{}`); got != "200 " {
		t.Fatalf("owner's merge = %q; want 200", got)
	}
	if prov.lastHeadSHA != f.head {
		t.Fatalf("merge sent head sha %q; want the review's tip %s", prov.lastHeadSHA, f.head)
	}

	// Another writer's LGTM meets min_lgtms.
	prov.lastMergeMethod, prov.lastHeadSHA = "", ""
	seedLGTM(t, registeredBare(t, f.srv, "root", "site"), "R1", lex.ULID)
	if !f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = false for a writer once the pull request is approved")
	}
	if got := f.mergeAs(t, wesToken, `{}`); got != "200 " {
		t.Fatalf("writer's merge of an approved pull request = %q; want 200", got)
	}
	if prov.lastHeadSHA != f.head {
		t.Fatalf("merge sent head sha %q; want %s", prov.lastHeadSHA, f.head)
	}
}

// pushPR moves #12's head on GitHub to a new commit and syncs it as the
// webhook for that push by GitHub user sender does (sender 0: as the
// backfill poller does, with no webhook naming the push). It returns the
// new head.
func (f prCLAFixture) pushPR(t *testing.T, sender int64, from, file string) string {
	t.Helper()
	ctx := context.Background()
	next := gittest.WriteCommits(t, f.source, gittest.Commit{
		Ref: "refs/pull/12/head", Parent: from, Message: "push " + file, Ident: "Wes <wes@example.com>",
		Files: map[string]string{file: file + "\n"},
	})[0]
	pr, _, err := f.gstore.GetPullRequest(ctx, "root", "site", 12)
	if err != nil {
		t.Fatal(err)
	}
	pr.HeadSHA, pr.UpdatedAt = next, "2026-06-14T00:00:00Z"
	if err := f.gstore.UpsertPullRequest(ctx, pr); err != nil {
		t.Fatal(err)
	}
	var push *gitserver.PullRequestPush
	if sender != 0 {
		push = &gitserver.PullRequestPush{SenderID: sender, Before: from, After: next}
	}
	if err := f.syncPush(push); err != nil {
		t.Fatalf("sync: %v", err)
	}
	return next
}

// linkGitHubID links u's account to GitHub user id.
func (f prCLAFixture) linkGitHubID(t *testing.T, u users.User, id int64) {
	t.Helper()
	if _, err := f.srv.users.SetGitHubAccount(context.Background(), u.ULID, users.GitHubAccount{ID: id, Login: u.Handle + "-gh"}); err != nil {
		t.Fatal(err)
	}
}

// A writer who pushes into a contributor's pull request on GitHub is one
// of its authors: their LGTM does not let the pull request merge from
// GitStack, another writer's does. GitStack knows them by the GitHub
// account the push's webhook names, linked to theirs.
func TestPRMergeWriterWhoPushedCannotApprove(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, star("lgtms(1)"))
	wes, wesToken := f.addPRWriter(t, "wes")
	lex, lexToken := f.addPRWriter(t, "lex")
	f.linkGitHubID(t, wes, 501)
	bare := registeredBare(t, f.srv, "root", "site")

	head := f.pushPR(t, 501, f.head, "wes.txt")
	seedLGTMAt(t, bare, "R1", wes.ULID, 2)
	if f.canMergePR(t, lexToken) {
		t.Fatal("can_merge_pr = true with only the pusher's LGTM")
	}
	if got := f.mergeAs(t, lexToken, `{}`); got != "409 no_lgtm" {
		t.Fatalf("merge with only the pusher's LGTM = %q; want 409 no_lgtm", got)
	}

	seedLGTMAt(t, bare, "R1", lex.ULID, 2)
	if got := f.mergeAs(t, wesToken, `{}`); got != "200 " {
		t.Fatalf("merge with another writer's LGTM = %q; want 200", got)
	}
	if f.wb.lastHeadSHA != head {
		t.Fatalf("merge sent head sha %q; want %s", f.wb.lastHeadSHA, head)
	}
}

// A push GitStack can't attribute (the backfill poller synced it before
// any webhook named who pushed it) may be any writer's, so no LGTM lets
// the pull request merge; a repo owner still lands it past the policy.
func TestPRMergeUnknownPusherNeedsOwner(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, star("lgtms(1)"))
	wes, wesToken := f.addPRWriter(t, "wes")
	lex, lexToken := f.addPRWriter(t, "lex")
	bare := registeredBare(t, f.srv, "root", "site")

	f.pushPR(t, 0, f.head, "mystery.txt")
	seedLGTMAt(t, bare, "R1", wes.ULID, 2)
	seedLGTMAt(t, bare, "R1", lex.ULID, 2)
	for _, token := range []string{wesToken, lexToken} {
		if f.canMergePR(t, token) {
			t.Fatal("can_merge_pr = true for a writer with an unknown pusher")
		}
		if got := f.mergeAs(t, token, `{}`); got != "409 no_lgtm" {
			t.Fatalf("writer's merge with an unknown pusher = %q; want 409 no_lgtm", got)
		}
	}
	if got := f.mergeAs(t, "test-token", `{}`); got != "200 " {
		t.Fatalf("owner's merge = %q; want 200", got)
	}
}

// Required checks gate the merge on the review's tip, as on a native
// land: missing checks refuse it, only an owner may skip them, and a
// passing run lets a writer merge.
func TestPRMergeHeldToRequiredChecks(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, star(`check("build")`))
	f.srv.WithChecks(ghCheckReader{f.gstore})
	wireRequested(f.srv, dbOf(t, f.srv))
	prov := f.wb
	_, wesToken := f.addPRWriter(t, "wes")

	if f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = true with required checks missing")
	}
	if got := f.mergeAs(t, wesToken, `{}`); got != "409 checks_missing" {
		t.Fatalf("merge with checks missing = %q; want 409 checks_missing", got)
	}
	if got := f.mergeAs(t, "test-token", `{}`); got != "409 checks_missing" {
		t.Fatalf("owner's merge with checks missing = %q; want 409 checks_missing", got)
	}
	if got := f.mergeAs(t, wesToken, `{"skip_checks":true}`); got != "403 checks_override_forbidden" {
		t.Fatalf("writer's skip_checks = %q; want 403 checks_override_forbidden", got)
	}
	if prov.lastMergeMethod != "" {
		t.Fatalf("GitHub was asked to merge (%q) past missing checks", prov.lastMergeMethod)
	}
	if got := f.mergeAs(t, "test-token", `{"skip_checks":true}`); got != "200 " {
		t.Fatalf("owner's skip_checks merge = %q; want 200", got)
	}

	prov.lastMergeMethod = ""
	if err := f.gstore.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "root", Name: "site", CommitSHA: f.head, CheckName: "build",
		Kind: "check_run", Status: "completed", Conclusion: "failure", UpdatedAt: "2026-07-18T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	requestedResult(t, f.srv, "root", "site", f.head, "build", checks.OutcomeFail)
	if got := f.mergeAs(t, wesToken, `{}`); got != "409 checks_failed" {
		t.Fatalf("merge with a failing check = %q; want 409 checks_failed", got)
	}
	if err := f.gstore.UpsertCheck(context.Background(), githubinbound.Check{
		Namespace: "root", Name: "site", CommitSHA: f.head, CheckName: "build",
		Kind: "check_run", Status: "completed", Conclusion: "success", UpdatedAt: "2026-07-18T10:01:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	requestedResult(t, f.srv, "root", "site", f.head, "build", checks.OutcomePass)
	if !f.canMergePR(t, wesToken) {
		t.Fatal("can_merge_pr = false with required checks passing")
	}
	if got := f.mergeAs(t, wesToken, `{}`); got != "200 " {
		t.Fatalf("merge with checks passing = %q; want 200", got)
	}
}

// The merge names the head the gate judged: a pull request whose head
// moved since GitStack read it (the projection is ahead of the review) is
// refused before GitHub is asked, and one GitHub says moved in between is
// refused with the same code.
func TestPRMergeRefusesMovedHead(t *testing.T) {
	t.Parallel()
	f := newPRCLAFixture(t, "")
	prov := f.wb
	ctx := context.Background()

	pr, ok, err := f.gstore.GetPullRequest(ctx, "root", "site", 12)
	if err != nil || !ok {
		t.Fatalf("pr #12: %v %v", ok, err)
	}
	moved := pr
	moved.HeadSHA = fmt.Sprintf("%040x", 1)
	if err := f.gstore.UpsertPullRequest(ctx, moved); err != nil {
		t.Fatal(err)
	}
	if got := f.mergeAs(t, "test-token", `{}`); got != "409 stale_tip" {
		t.Fatalf("merge of a moved pull request = %q; want 409 stale_tip", got)
	}
	if prov.lastMergeMethod != "" {
		t.Fatal("GitHub was asked to merge a pull request whose head moved")
	}

	if err := f.gstore.UpsertPullRequest(ctx, pr); err != nil {
		t.Fatal(err)
	}
	prov.mergeErr = fmt.Errorf("merge pull request: %w", githubapp.ErrPRHeadMoved)
	if got := f.mergeAs(t, "test-token", `{}`); got != "409 stale_tip" {
		t.Fatalf("merge GitHub refused as moved = %q; want 409 stale_tip", got)
	}
	if prov.lastHeadSHA != f.head {
		t.Fatalf("merge sent head sha %q; want %s", prov.lastHeadSHA, f.head)
	}
}
