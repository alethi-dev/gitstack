//go:build integration

package integration_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestLaneContributionEndToEnd runs both sides of a contribution through a
// lane: eve, who cannot write alice's public repo, clones it and pushes a
// stack into her lane; bob, a maintainer, checks the lane out, amends it (his
// patchset is recorded as his); eve syncs and takes his edit; bob lands it.
// The repo asks for a CLA: gs submit sends eve to the review page, and the
// land waits until she agrees.
func TestLaneContributionEndToEnd(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf(`signed("CLA.md")`), "CLA.md": "I license my contributions to alice.\n"})
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)

	// eve clones: gs sees she can only push lanes.
	parent := t.TempDir()
	out := mustGSAs(t, "eve", parent, "clone", repo, "eve")
	if !strings.Contains(out, "your own lane") {
		t.Fatalf("gs clone as a non-member did not set up a lane:\n%s", out)
	}
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	if got := strings.TrimSpace(mustGitIn(t, eve, "config", "gitstack.lane")); got != eveULID {
		t.Fatalf("gitstack.lane = %q; want eve's ulid", got)
	}

	// eve's stack goes to her lane, never to refs/heads.
	mustGSAs(t, "eve", eve, "switch", "-c", "fix")
	writeFile(t, eve, "fix.txt", "a fix\n")
	mustGSAs(t, "eve", eve, "add", "fix.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "fix: the bug")
	out = mustGSAs(t, "eve", eve, "review", "create", "-t", "fix: the bug")
	if !strings.Contains(out, "created R") {
		t.Fatalf("review create:\n%s", out)
	}
	reviewID := loadManifest(t, eve).Reviews[0].ReviewID
	bare := suiteBare(t, repo)
	laneTip := "refs/lanes/" + eveULID + "/fix"
	if !refExists(bare, laneTip) || refExists(bare, "refs/heads/fix") {
		t.Fatalf("after eve's push: lane %v, refs/heads/fix %v; want only the lane", refExists(bare, laneTip), refExists(bare, "refs/heads/fix"))
	}
	if !refExists(bare, "refs/gitstack/lanes/"+eveULID+"/fix/manifest") {
		t.Fatal("eve's lane has no manifest on the server")
	}
	out = mustGSAs(t, "eve", eve, "submit")
	if !strings.Contains(out, "a maintainer lands it") || !strings.Contains(out, reviewID) {
		t.Fatalf("contributor gs submit:\n%s", out)
	}
	// The CLA: gs submit names the review page to agree on, the land waits
	// for it, and eve agrees through the API, as an agent of hers could.
	if !strings.Contains(out, "agree to its CLA.md") || !strings.Contains(out, "/reviews/"+reviewID) {
		t.Fatalf("contributor gs submit does not send her to agree to the CLA:\n%s", out)
	}
	if status, body := apiCallRaw(t, "POST", bobToken, "/repos/"+repo+"/reviews/"+reviewID+"/land", map[string]any{"merge_kind": "squash", "message": "fix"}); status != 409 || !strings.Contains(body, "cla_required") {
		t.Fatalf("land before eve agreed = %d %s; want 409 cla_required", status, body)
	}
	apiCall(t, "POST", eveToken, "/repos/"+repo+"/cla/agree", map[string]any{"review": reviewID}, nil)
	if out := mustGSAs(t, "eve", eve, "submit"); strings.Contains(out, "agree to its") {
		t.Fatalf("gs submit still asks eve to agree after she did:\n%s", out)
	}
	out = mustGSAs(t, "eve", eve, "stack")
	if !strings.Contains(out, "lane @eve/fix") {
		t.Fatalf("gs stack does not name the lane:\n%s", out)
	}
	// A direct push to an owner branch without write is refused with the
	// gs submit hint.
	if o, err := runGitAs(t, "eve", eve, "push", "origin", "HEAD:refs/heads/sneaky"); err == nil || !strings.Contains(o, "gs submit") {
		t.Fatalf("raw push to refs/heads by a non-member: err %v\n%s", err, o)
	}

	// bob, a maintainer, checks the lane out and amends it.
	bobParent := t.TempDir()
	mustGSAs(t, "bob", bobParent, "clone", repo, "bob")
	bob := filepath.Join(bobParent, "bob")
	mustGitIn(t, bob, "config", "user.email", "bob@gitstack.test")
	mustGitIn(t, bob, "config", "user.name", "bob")
	out = mustGSAs(t, "bob", bob, "checkout", "@eve/fix")
	if !strings.Contains(out, "checked out @eve/fix") {
		t.Fatalf("maintainer checkout of the lane:\n%s", out)
	}
	writeFile(t, bob, "fix.txt", "a better fix\n")
	mustGSAs(t, "bob", bob, "add", "fix.txt")
	mustGSAs(t, "bob", bob, "amend", "--no-edit")
	out = mustGSAs(t, "bob", bob, "push")
	if !strings.Contains(out, reviewID+" patchset 2") {
		t.Fatalf("maintainer push to the lane:\n%s", out)
	}
	ps := serverPatchsets(t, repo, reviewID)
	if len(ps) != 2 || ps[1].PushedBy.ULID != bobULID {
		t.Fatalf("%s patchsets = %+v; want patchset 2 pushed by bob", reviewID, ps)
	}

	// eve has nothing unpushed: gs sync takes bob's patchset.
	mustGSAs(t, "eve", eve, "sync")
	syncBare(t, bare)
	if got, want := revParse(t, eve, "HEAD"), revParse(t, bare, laneTip); got != want {
		t.Fatalf("eve after sync at %s; want the lane tip %s", got, want)
	}
	if b, err := os.ReadFile(filepath.Join(eve, "fix.txt")); err != nil || string(b) != "a better fix\n" {
		t.Fatalf("eve's fix.txt after sync = %q, %v", b, err)
	}

	// bob lands it; the lane's code lands on main.
	mustGSAs(t, "bob", bob, "submit", reviewID)
	if status := reviewStatus(t, repo, reviewID); status != "landed" {
		t.Fatalf("%s status = %s; want landed", reviewID, status)
	}
	if o := cacheGit(t, bare, "show", "refs/heads/main:fix.txt"); o != "a better fix\n" {
		t.Fatalf("main's fix.txt = %q", o)
	}
	// The whole lane landed, so its tip and manifest are gone.
	for _, ref := range []string{laneTip, "refs/gitstack/lanes/" + eveULID + "/fix/manifest"} {
		if refExists(bare, ref) {
			t.Errorf("%s survived the land of its whole stack", ref)
		}
	}
}

// The CLA gate on a land of the contributor's commits: refused while a
// commit names someone else as its author, then until she agrees to the
// CLA the base branch has, then landed.
func TestLaneCLAGate(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf(`signed("CLA.md")`), "CLA.md": "I license my contributions to alice.\n"})
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGitIn(t, eve, "config", "user.email", "mallory@elsewhere.test")
	mustGSAs(t, "eve", eve, "switch", "-c", "cla")
	writeFile(t, eve, "a.txt", "a\n")
	mustGSAs(t, "eve", eve, "add", "a.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "a")
	mustGSAs(t, "eve", eve, "review", "create", "-t", "a")
	reviewID := loadManifest(t, eve).Reviews[0].ReviewID
	land := func() (int, string) {
		return apiCallRaw(t, "POST", bobToken, "/repos/"+repo+"/reviews/"+reviewID+"/land", map[string]any{"merge_kind": "squash", "message": "a"})
	}
	if status, body := land(); status != 409 || !strings.Contains(body, "cla_author_mismatch") || strings.Contains(body, "eve@gitstack.test") {
		t.Fatalf("land of a commit authored as someone else = %d %s; want cla_author_mismatch, without her email", status, body)
	}
	// Her account's emails are hers to see on the review page; bob, a
	// maintainer, sees the refused author and not her addresses.
	claOf := func(token string) map[string]any {
		var r struct {
			CLA map[string]any `json:"cla"`
		}
		apiCall(t, "GET", token, "/repos/"+repo+"/reviews/"+reviewID, nil, &r)
		return r.CLA
	}
	if c := claOf(eveToken); c["unknown_author"] != "mallory@elsewhere.test" || !strings.Contains(fmt.Sprint(c["accepted_emails"]), "eve@gitstack.test") {
		t.Fatalf("eve's CLA check = %v; want the refused author and her accepted emails", c)
	}
	if c := claOf(bobToken); c["unknown_author"] != "mallory@elsewhere.test" || c["accepted_emails"] != nil {
		t.Fatalf("bob's CLA check = %v; want the refused author without eve's emails", c)
	}
	// A commit with no author email names no one: refused the same way.
	mustGitIn(t, eve, "config", "user.email", "")
	mustGSAs(t, "eve", eve, "amend", "--reset-author", "--no-edit")
	mustGSAs(t, "eve", eve, "push")
	if status, body := land(); status != 409 || !strings.Contains(body, "cla_author_mismatch") || !strings.Contains(body, "no email") {
		t.Fatalf("land of a commit authored with no email = %d %s; want cla_author_mismatch", status, body)
	}
	// A noreply address is only ever the lane owner's: bob's is a
	// stranger's here.
	mustGitIn(t, eve, "config", "user.email", "bob@users.noreply.127.0.0.1")
	mustGSAs(t, "eve", eve, "amend", "--reset-author", "--no-edit")
	mustGSAs(t, "eve", eve, "push")
	if status, body := land(); status != 409 || !strings.Contains(body, "cla_author_mismatch") || strings.Contains(body, "accepted_emails") {
		t.Fatalf("land of a commit authored as a writer's noreply = %d %s; want cla_author_mismatch, naming none of eve's emails", status, body)
	}
	// Author emails are self-declared and a maintainer's is public: a
	// lane authored as bob still needs eve's agreement.
	mustGitIn(t, eve, "config", "user.email", "bob@gitstack.test")
	mustGSAs(t, "eve", eve, "amend", "--reset-author", "--no-edit")
	mustGSAs(t, "eve", eve, "push")
	if status, body := land(); status != 409 || !strings.Contains(body, "cla_required") {
		t.Fatalf("land of a lane authored as a maintainer, before eve agreed = %d %s; want cla_required", status, body)
	}
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGSAs(t, "eve", eve, "amend", "--reset-author", "--no-edit")
	mustGSAs(t, "eve", eve, "push")
	if status, body := land(); status != 409 || !strings.Contains(body, "cla_required") {
		t.Fatalf("land before agreeing = %d %s; want cla_required", status, body)
	}
	if out := mustGSAs(t, "eve", eve, "cla"); !strings.Contains(out, "you have not agreed") {
		t.Fatalf("gs cla before agreeing:\n%s", out)
	}
	if out := mustGSAs(t, "eve", eve, "cla", "agree", "--yes"); !strings.Contains(out, "I license my contributions") || !strings.Contains(out, "agreed to") {
		t.Fatalf("gs cla agree does not print the CLA, then agree:\n%s", out)
	}
	if out := mustGSAs(t, "eve", eve, "cla"); !strings.Contains(out, "you agreed") {
		t.Fatalf("gs cla after agreeing:\n%s", out)
	}
	if status, body := land(); status != 200 {
		t.Fatalf("land after agreeing, as eve = %d %s", status, body)
	}
	if status := reviewStatus(t, repo, reviewID); status != "landed" {
		t.Fatalf("%s status = %s; want landed", reviewID, status)
	}
}

// A land of part of a lane's stack keeps the lane: its tip and manifest
// stay for the reviews still open on it.
func TestLanePartialLandKeepsTheLane(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGSAs(t, "eve", eve, "switch", "-c", "two")
	writeFile(t, eve, "one.txt", "one\n")
	mustGSAs(t, "eve", eve, "add", "one.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "first")
	mustGSAs(t, "eve", eve, "review", "create", "-t", "first")
	writeFile(t, eve, "two.txt", "two\n")
	mustGSAs(t, "eve", eve, "add", "two.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "second", "--review", "-t", "second")
	mustGSAs(t, "eve", eve, "push")
	m := loadManifest(t, eve)
	if len(m.Reviews) != 2 {
		t.Fatalf("eve's stack = %+v; want two reviews", m.Reviews)
	}
	lower := m.Reviews[0].ReviewID
	apiCall(t, "POST", bobToken, "/repos/"+repo+"/reviews/"+lower+"/land", map[string]any{"merge_kind": "squash", "message": "first"}, nil)
	if status := reviewStatus(t, repo, lower); status != "landed" {
		t.Fatalf("%s status = %s; want landed", lower, status)
	}
	bare := suiteBare(t, repo)
	for _, ref := range []string{"refs/lanes/" + eveULID + "/two", "refs/gitstack/lanes/" + eveULID + "/two/manifest"} {
		if !refExists(bare, ref) {
			t.Errorf("%s is gone after a land that left a review open on it", ref)
		}
	}
	// bob's squash keeps eve as the author; so does a rebase land.
	if got := strings.TrimSpace(cacheGit(t, bare, "log", "-1", "--format=%an <%ae>", "refs/heads/main")); got != "eve <eve@gitstack.test>" {
		t.Errorf("main after bob's squash land is authored by %q; want eve", got)
	}
	upper := m.Reviews[1].ReviewID
	apiCall(t, "POST", bobToken, "/repos/"+repo+"/reviews/"+upper+"/land", map[string]any{"merge_kind": "rebase"}, nil)
	if got := strings.TrimSpace(cacheGit(t, bare, "log", "-1", "--format=%an <%ae>", "refs/heads/main")); got != "eve <eve@gitstack.test>" {
		t.Errorf("main after bob's rebase land is authored by %q; want eve", got)
	}
}

// When eve has commits she never pushed and a maintainer edited her lane,
// gs sync names the maintainer's patchset and stops; --take-remote takes
// the server's stack and keeps her commits under refs/gitstack/backup/.
func TestLaneSyncTakeRemote(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGSAs(t, "eve", eve, "switch", "-c", "fix")
	writeFile(t, eve, "fix.txt", "a fix\n")
	mustGSAs(t, "eve", eve, "add", "fix.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "fix: the bug")
	mustGSAs(t, "eve", eve, "review", "create", "-t", "fix: the bug")

	bobParent := t.TempDir()
	mustGSAs(t, "bob", bobParent, "clone", repo, "bob")
	bob := filepath.Join(bobParent, "bob")
	mustGitIn(t, bob, "config", "user.email", "bob@gitstack.test")
	mustGitIn(t, bob, "config", "user.name", "bob")
	mustGSAs(t, "bob", bob, "checkout", "@eve/fix")
	writeFile(t, bob, "fix.txt", "bob's fix\n")
	mustGSAs(t, "bob", bob, "add", "fix.txt")
	mustGSAs(t, "bob", bob, "amend", "--no-edit")
	mustGSAs(t, "bob", bob, "push")

	// eve commits on top without pushing.
	writeFile(t, eve, "more.txt", "more\n")
	mustGSAs(t, "eve", eve, "add", "more.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "more")
	local := revParse(t, eve, "HEAD")
	out, err := runGSAs(t, "eve", eve, "sync")
	if err == nil || !strings.Contains(out, "pushed by @bob") || !strings.Contains(out, "--take-remote") {
		t.Fatalf("sync over a maintainer edit with local commits: err %v\n%s", err, out)
	}
	assertNoRawGitHint(t, out)
	out = mustGSAs(t, "eve", eve, "sync", "--take-remote")
	if !strings.Contains(out, "refs/gitstack/backup/") {
		t.Fatalf("take-remote did not name the backup:\n%s", out)
	}
	if b, _ := os.ReadFile(filepath.Join(eve, "fix.txt")); string(b) != "bob's fix\n" {
		t.Fatalf("after take-remote fix.txt = %q", b)
	}
	backups := mustGitIn(t, eve, "for-each-ref", "--format=%(objectname)", "refs/gitstack/backup/")
	if !strings.Contains(backups, local) {
		t.Fatalf("eve's commit %s is not kept: %q", local, backups)
	}
	// The printed pick brings eve's commit back on top of bob's patchset.
	picks := pickArgs(out)
	if len(picks) != 1 || !strings.HasPrefix(local, picks[0]) {
		t.Fatalf("take-remote names picks %v, want only %s:\n%s", picks, local[:7], out)
	}
	mustGSAs(t, "eve", eve, append([]string{"pick"}, picks...)...)
	mustGSAs(t, "eve", eve, "push")
	if b, _ := os.ReadFile(filepath.Join(eve, "more.txt")); string(b) != "more\n" {
		t.Fatalf("after the pick more.txt = %q", b)
	}
}

// runGitAs runs git in dir as a suite user (their HOME, so their gs
// credential helper), returning combined output.
func runGitAs(t *testing.T, user, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "HOME="+homeForUser(t, user))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// A contributor later given write keeps their lane, and gs submit tells
// them how to push owner branches instead.
func TestLaneHintAfterWriteGrant(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGSAs(t, "eve", eve, "switch", "-c", "fix")
	writeFile(t, eve, "fix.txt", "a fix\n")
	mustGSAs(t, "eve", eve, "add", "fix.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "fix: the bug")
	mustGSAs(t, "eve", eve, "review", "create", "-t", "fix: the bug")
	grantCollab(t, repo, eveULID, "write")
	out := mustGSAs(t, "eve", eve, "submit")
	if !strings.Contains(out, "you can now write") || !strings.Contains(out, "gs lane leave") {
		t.Fatalf("gs submit after a write grant did not say how to leave the lane:\n%s", out)
	}
	if !strings.Contains(out, "a maintainer lands it") {
		t.Fatalf("gs submit changed behaviour after the grant:\n%s", out)
	}
	// Leaving keeps the pushed stack in the lane and sends new branches to
	// owner branches.
	out = mustGSAs(t, "eve", eve, "lane", "leave")
	if !strings.Contains(out, "fix stays in your lane") {
		t.Fatalf("gs lane leave:\n%s", out)
	}
	mustGSAs(t, "eve", eve, "switch", "-c", "owner-branch")
	writeFile(t, eve, "own.txt", "own\n")
	mustGSAs(t, "eve", eve, "add", "own.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "an owner branch")
	mustGSAs(t, "eve", eve, "push")
	bare := suiteBare(t, repo)
	if !refExists(bare, "refs/heads/owner-branch") {
		t.Fatal("after gs lane leave, a new branch did not push as an owner branch")
	}
}

// After a lane's whole stack lands, the server retires the lane. The
// contributor's next push on the branch reads as an owner branch's does
// after its stack landed (the review is landed; gs sync), never as a
// lease on a manifest that is gone, and after gs sync the branch takes a
// new stack.
func TestLaneAfterItsStackLanded(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGSAs(t, "eve", eve, "switch", "-c", "fix")
	writeFile(t, eve, "a.txt", "a\n")
	mustGSAs(t, "eve", eve, "add", "a.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "a", "--review", "-t", "a")
	mustGSAs(t, "eve", eve, "push")
	first := loadManifest(t, eve).Reviews[0].ReviewID
	apiCall(t, "POST", bobToken, "/repos/"+repo+"/reviews/"+first+"/land", map[string]any{"merge_kind": "squash", "message": "a"}, nil)

	writeFile(t, eve, "b.txt", "b\n")
	mustGSAs(t, "eve", eve, "add", "b.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "b")
	out, err := runGSAs(t, "eve", eve, "push")
	if err == nil || strings.Contains(out, "stale info") || strings.Contains(out, "force-with-lease") || !strings.Contains(out, "is landed") {
		t.Fatalf("push after the lane's stack landed = %v\n%s\nwant the landed review named, as for an owner branch", err, out)
	}
	if out := mustGSAs(t, "eve", eve, "sync"); !strings.Contains(out, "stack landed") {
		t.Fatalf("gs sync after the land:\n%s", out)
	}
	mustGSAs(t, "eve", eve, "review", "create", "-t", "b")
	mustGSAs(t, "eve", eve, "push")
	m := loadManifest(t, eve)
	if len(m.Reviews) != 1 || m.Reviews[0].ReviewID == first {
		t.Fatalf("eve's stack after the land = %+v; want one new review", m.Reviews)
	}
	if status := reviewStatus(t, repo, m.Reviews[0].ReviewID); status != "open" {
		t.Fatalf("%s = %s; want open on her lane", m.Reviews[0].ReviewID, status)
	}
}

// A commit eve makes on her lane through the API is hers, at GitStack's
// noreply address on the server's host, though her account has an email
// of its own: the commit never carries a private address. Under a CLA
// the noreply address is accepted as hers, and once she agrees bob lands
// it with her kept as the author.
func TestLaneAPICommitIsTheContributors(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starOf(`signed("CLA.md")`), "CLA.md": "I license my contributions to alice.\n"})
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	bare := suiteBare(t, repo)
	status, body := apiCallRaw(t, "POST", eveToken, "/repos/"+repo+"/commits", map[string]any{
		"branch": "@" + eveULID + "/api", "base": strings.TrimSpace(cacheGit(t, bare, "rev-parse", "refs/heads/main")),
		"message": "api: add a file", "new_review": true, "title": "api: add a file",
		"files": []map[string]any{{"path": "api.txt", "content": "from the API\n"}},
	})
	if status != 200 {
		t.Fatalf("eve's API commit to her lane = %d %s", status, body)
	}
	var res struct {
		Commit string `json:"commit"`
		Review struct {
			ReviewID string `json:"review_id"`
		} `json:"review"`
	}
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(cacheGit(t, bare, "log", "-1", "--format=%ae", res.Commit)); got != "eve@users.noreply.127.0.0.1" {
		t.Errorf("eve's lane commit is authored as %q; want her noreply address", got)
	}
	if status, body := apiCallRaw(t, "POST", eveToken, "/repos/"+repo+"/cla/agree", map[string]any{"review": res.Review.ReviewID}); status != 200 {
		t.Fatalf("eve agrees to the CLA = %d %s", status, body)
	}
	if status, body := apiCallRaw(t, "POST", bobToken, "/repos/"+repo+"/reviews/"+res.Review.ReviewID+"/land",
		map[string]any{"merge_kind": "squash"}); status != 200 {
		t.Fatalf("bob lands eve's API commit = %d %s; want her noreply address accepted as hers", status, body)
	}
	if got := strings.TrimSpace(cacheGit(t, bare, "log", "-1", "--format=%ae", "refs/heads/main")); got != "eve@users.noreply.127.0.0.1" {
		t.Errorf("the land is authored as %q; want eve's noreply address", got)
	}
}

// Only the contributor opens a lane under their id. bob, a maintainer,
// cannot create a lane stack under eve's id, by git push or by an API
// commit, even next to a lane she has; once eve opens a lane he commits to
// it as maintainers do.
func TestLaneOnlyTheContributorOpensIt(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	apiCall(t, "PATCH", aliceToken, "/repos/"+repo, map[string]any{"visibility": "public"}, nil)
	bare := suiteBare(t, repo)
	mainTip := strings.TrimSpace(cacheGit(t, bare, "rev-parse", "refs/heads/main"))

	bobParent := t.TempDir()
	mustGSAs(t, "bob", bobParent, "clone", repo, "bob")
	bob := filepath.Join(bobParent, "bob")
	fake := "refs/lanes/" + eveULID + "/fake"
	if out, err := runGitAs(t, "bob", bob, "push", "origin", "HEAD:"+fake); err == nil || !strings.Contains(out, "only its owner can open a lane") {
		t.Fatalf("bob's git push opening a lane under eve's id: err %v\n%s", err, out)
	}
	syncBare(t, bare)
	if refExists(bare, fake) {
		t.Fatalf("%s exists after the refused push", fake)
	}

	n := 0
	commit := func(token, branch, base string, newReview bool) (int, string) {
		n++
		body := map[string]any{"branch": branch, "base": base, "message": "api: a file",
			"files": []map[string]any{{"path": "api.txt", "content": fmt.Sprintf("commit %d\n", n)}}}
		if newReview {
			body["new_review"], body["title"] = true, "api: a file"
		}
		return apiCallRaw(t, "POST", token, "/repos/"+repo+"/commits", body)
	}
	if status, body := commit(bobToken, "@"+eveULID+"/api", mainTip, true); status != 403 || !strings.Contains(body, "lane_not_yours") {
		t.Fatalf("bob's API commit opening a lane under eve's id = %d %s; want 403 lane_not_yours", status, body)
	}
	if status, body := commit(eveToken, "@"+eveULID+"/api", mainTip, true); status != 200 {
		t.Fatalf("eve's API commit opening her lane = %d %s", status, body)
	}
	syncBare(t, bare)
	tip := strings.TrimSpace(cacheGit(t, bare, "rev-parse", "refs/lanes/"+eveULID+"/api"))
	if status, body := commit(bobToken, "@"+eveULID+"/api", tip, false); status != 200 {
		t.Fatalf("bob's API commit to eve's open lane = %d %s; want it taken", status, body)
	}
	if status, body := commit(bobToken, "@"+eveULID+"/other", mainTip, true); status != 403 || !strings.Contains(body, "lane_not_yours") {
		t.Fatalf("bob's API commit opening a second lane branch under eve's id = %d %s; want 403 lane_not_yours", status, body)
	}
}

// A reader of a private repo, where there are no lanes, who pushes is told
// they need write: git prints the server's remote: lines instead of
// "Authentication failed", gs push names the repo and who can grant
// write, and nothing reaches the server.
func TestReaderPushToPrivateRepoSaysWriteIsNeeded(t *testing.T) {
	t.Parallel()
	repo, _ := newRepoAndClone(t)
	grantCollab(t, repo, eveULID, "read")
	parent := t.TempDir()
	mustGSAs(t, "eve", parent, "clone", repo, "eve")
	eve := filepath.Join(parent, "eve")
	mustGitIn(t, eve, "config", "user.email", "eve@gitstack.test")
	mustGitIn(t, eve, "config", "user.name", "eve")
	mustGSAs(t, "eve", eve, "switch", "-c", "fix")
	writeFile(t, eve, "fix.txt", "a fix\n")
	mustGSAs(t, "eve", eve, "add", "fix.txt")
	mustGSAs(t, "eve", eve, "commit", "-m", "fix: the bug")

	want := "remote: error: you have read access to " + repo + ", but pushing to it needs write access."
	out, err := runGitAs(t, "eve", eve, "push", "origin", "HEAD:refs/heads/fix")
	if err == nil || !strings.Contains(out, want) || !strings.Contains(out, "remote: Ask an owner of "+repo+" for write access.") ||
		strings.Contains(out, "Authentication failed") {
		t.Fatalf("raw git push by a reader: err %v\n%s", err, out)
	}
	out, err = runGSAs(t, "eve", eve, "push")
	if err == nil || !strings.Contains(out, "push rejected: you have read access to "+repo+", but pushing to it needs write access") ||
		!strings.Contains(out, "ask an owner of "+repo+" for write access") {
		t.Fatalf("gs push by a reader: err %v\n%s", err, out)
	}
	if refExists(suiteBare(t, repo), "refs/heads/fix") {
		t.Fatal("a reader's push reached the server")
	}
}
