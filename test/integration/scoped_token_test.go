//go:build integration

package integration_test

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// scopedJob runs gs as an unattended job does: a HOME of its own with no
// gs login, and only GS_TOKEN and GS_SERVER to go on.
type scopedJob struct {
	t     *testing.T
	home  string
	git   string
	token string
}

func newScopedJob(t *testing.T, token string) *scopedJob {
	t.Helper()
	j := &scopedJob{t: t, home: t.TempDir(), git: filepath.Join(t.TempDir(), "gitconfig"), token: token}
	if err := os.WriteFile(j.git, []byte("[user]\n\tname = sync bot\n\temail = sync@gitstack.test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return j
}

// run is gs args in dir with the job's environment: stdout, stderr and the
// error.
func (j *scopedJob) run(dir string, args ...string) (string, string, error) {
	j.t.Helper()
	cmd := exec.Command(binGS, args...)
	cmd.Dir = gsCwd(dir)
	cmd.Env = append(os.Environ(),
		"HOME="+j.home,
		"GIT_CONFIG_GLOBAL="+j.git,
		"GS_PROFILE=",
		"GS_SKILL_REFRESH=off",
		"GS_TOKEN="+j.token,
		"GS_SERVER="+serverURL,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (j *scopedJob) must(dir string, args ...string) string {
	j.t.Helper()
	stdout, stderr, err := j.run(dir, args...)
	if err != nil {
		j.t.Fatalf("gs %s (scoped token): %v\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), err, stdout, stderr)
	}
	return stdout
}

// refused runs gs args, which must fail, and returns what it printed,
// stdout then stderr (whoami prints its summary on stdout).
func (j *scopedJob) refused(dir string, args ...string) string {
	j.t.Helper()
	stdout, stderr, err := j.run(dir, args...)
	if err == nil {
		j.t.Fatalf("gs %s with a scoped token succeeded; want a refusal\nstdout:\n%s\nstderr:\n%s", strings.Join(args, " "), stdout, stderr)
	}
	return stdout + stderr
}

// wantAll fails unless out holds every one of wants.
func wantAll(t *testing.T, what, out string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(out, w) {
			t.Errorf("%s: missing %q in:\n%s", what, w, out)
		}
	}
}

// makeScopedToken makes a token as alice with gs token create --json and
// returns its id and plaintext.
func makeScopedToken(t *testing.T, args ...string) (string, string) {
	t.Helper()
	out := mustGS(t, "", append([]string{"token", "create", "--json"}, args...)...)
	var tok struct {
		ID     string `json:"id"`
		Token  string `json:"token"`
		Server string `json:"server"`
	}
	if err := json.Unmarshal([]byte(out), &tok); err != nil {
		t.Fatalf("gs token create --json: %v\n%s", err, out)
	}
	if !strings.HasPrefix(tok.Token, "gst_") || tok.Server != serverURL {
		t.Fatalf("gs token create --json = %s", out)
	}
	return tok.ID, tok.Token
}

// TestScopedTokenSyncJob is the job scoped tokens are for: a scheduled CI
// run that holds only a token for one repo and one branch, clones the
// repo, opens a review on that branch or pushes a new patchset to it,
// and deletes the branch once a person has landed the review.
func TestScopedTokenSyncJob(t *testing.T) {
	repo, aliceClone := newRepoAndClone(t)
	id, token := makeScopedToken(t, "--repo", repo, "--push", "sync-upstream", "--name", "upstream sync")
	job := newScopedJob(t, token)

	// whoami names the user, the repo, the branches and the expiry.
	who := job.must("", "whoami")
	wantAll(t, "whoami", who, "Signed in as alice", "with a scoped token", "Repo:        "+repo,
		"Scopes:      read, push", "Push:        sync-upstream", "Expires:     "+time.Now().UTC().Add(90*24*time.Hour).Format("2006-01-02"))
	var whoJSON struct {
		Handle string `json:"handle"`
		Token  struct {
			ID       string   `json:"id"`
			Repo     string   `json:"repo"`
			Branches []string `json:"branches"`
		} `json:"token"`
	}
	if err := json.Unmarshal([]byte(job.must("", "whoami", "--json")), &whoJSON); err != nil ||
		whoJSON.Handle != "alice" || whoJSON.Token.ID != id || whoJSON.Token.Repo != repo || strings.Join(whoJSON.Token.Branches, ",") != "sync-upstream" {
		t.Errorf("whoami --json = %+v (err %v)", whoJSON, err)
	}

	// The job: clone, look for an open review, open one.
	clone := filepath.Join(t.TempDir(), "job")
	job.must("", "clone", repo, clone)
	var open []struct {
		ID string `json:"id"`
	}
	listed := job.must(clone, "review", "list", "--branch", "sync-upstream", "--status", "open", "--json")
	if err := json.Unmarshal([]byte(listed), &open); err != nil || len(open) != 0 {
		t.Fatalf("review list before the first run = %s (err %v); want none", listed, err)
	}
	job.must(clone, "switch", "-c", "sync-upstream")
	writeFile(t, clone, "upstream.txt", "upstream v1\n")
	job.must(clone, "add", "upstream.txt")
	job.must(clone, "commit", "-m", "sync: upstream v1")
	job.must(clone, "review", "create", "-t", "Sync from upstream")

	listed = job.must(clone, "review", "list", "--branch", "sync-upstream", "--status", "open", "--json")
	if err := json.Unmarshal([]byte(listed), &open); err != nil || len(open) != 1 {
		t.Fatalf("review list after create = %s (err %v); want one review", listed, err)
	}
	reviewID := open[0].ID

	// A later run, from a clone of its own as every CI run is, finds the
	// open review and pushes a second patchset to it.
	run2 := filepath.Join(t.TempDir(), "run2")
	job.must("", "clone", repo, run2)
	listed = job.must(run2, "review", "list", "--branch", "sync-upstream", "--status", "open", "--json")
	if err := json.Unmarshal([]byte(listed), &open); err != nil || len(open) != 1 {
		t.Fatalf("review list on the second run = %s (err %v); want one review", listed, err)
	}
	job.must(run2, "switch", "sync-upstream")
	job.must(run2, "sync")
	writeFile(t, run2, "upstream.txt", "upstream v2\n")
	job.must(run2, "add", "upstream.txt")
	job.must(run2, "commit", "-m", "sync: upstream v2")
	job.must(run2, "push")
	if ps := serverPatchsets(t, repo, reviewID); len(ps) != 2 {
		t.Errorf("%s has %d patchsets; want 2", reviewID, len(ps))
	}

	// What the token may not do, before the land.
	wantAll(t, "submit", job.refused(clone, "submit", reviewID),
		"this token may read "+repo+" and push only sync-upstream there", "next: run it with your own login instead (unset GS_TOKEN)")
	wantAll(t, "review approve", job.refused(clone, "review", "approve", reviewID),
		"this token may read "+repo+" and push only sync-upstream there", "next: run it with your own login instead (unset GS_TOKEN)")

	// Another branch: the review the token cannot open, and its push.
	job.must(clone, "switch", "-c", "feature")
	writeFile(t, clone, "feature.txt", "not the token's\n")
	job.must(clone, "add", "feature.txt")
	job.must(clone, "commit", "-m", "feature: not the token's")
	pushFeature := []string{
		"push rejected: this token may push only sync-upstream on " + repo + ", not feature",
		"next: push sync-upstream, or make a token that allows feature: gs token create --repo " + repo + " --push feature --name <name>",
	}
	// gs review create pushes the branch before it carves, so the push is
	// what refuses it.
	wantAll(t, "review create on another branch", job.refused(clone, "review", "create", "-t", "Not the token's"), pushFeature...)
	wantAll(t, "push of another branch", job.refused(clone, "push"), pushFeature...)
	job.must(clone, "switch", "sync-upstream")

	// The base branch, from a clone of its own: the commit left on main
	// is not the job's to keep.
	mainClone := filepath.Join(t.TempDir(), "main")
	job.must("", "clone", repo, mainClone)
	writeFile(t, mainClone, "main.txt", "straight to main\n")
	job.must(mainClone, "add", "main.txt")
	job.must(mainClone, "commit", "-m", "main: straight to main")
	wantAll(t, "push of the base branch", job.refused(mainClone, "push"),
		"push rejected: this token may push only sync-upstream on "+repo+", not main (the base branch, which changes only through a land)",
		"next: push a branch the token allows and open a review; a person lands it into the base branch")

	// Another repo, even one alice owns, is not there for the token.
	other, _ := newRepoAndClone(t)
	wantAll(t, "another repo", job.refused("", "review", "list", "--repo", other), "not found")
	wantAll(t, "clone of another repo", job.refused("", "clone", other, filepath.Join(t.TempDir(), "other")), "not found")

	// A person lands it with their own credentials. The next run, from a
	// fresh clone, finds no open review and the landed branch still on
	// the server, cleans it up and starts a new review.
	mustGS(t, aliceClone, "submit", reviewID, "--repo", repo)
	if got := reviewStatus(t, repo, reviewID); got != "landed" {
		t.Fatalf("%s is %s after the land; want landed", reviewID, got)
	}
	run3 := filepath.Join(t.TempDir(), "run3")
	job.must("", "clone", repo, run3)
	listed = job.must(run3, "review", "list", "--branch", "sync-upstream", "--status", "open", "--json")
	if err := json.Unmarshal([]byte(listed), &open); err != nil || len(open) != 0 {
		t.Fatalf("review list on the third run = %s (err %v); want none", listed, err)
	}
	if out, err := exec.Command("git", "-C", run3, "rev-parse", "-q", "--verify", "refs/remotes/origin/sync-upstream").CombinedOutput(); err != nil {
		t.Fatalf("the third run's clone has no origin/sync-upstream (err %v):\n%s", err, out)
	}
	job.must(run3, "cleanup", "sync-upstream", "--force")
	bare := serverBare(t, suiteServer(), "alice", strings.TrimPrefix(repo, "alice/"))
	if out, err := exec.Command("git", "--git-dir", bare, "show-ref", "--verify", "refs/heads/sync-upstream").CombinedOutput(); err == nil {
		t.Errorf("sync-upstream is still on the server after gs cleanup --force:\n%s", out)
	}
	job.must(run3, "switch", "-c", "sync-upstream")
	writeFile(t, run3, "upstream.txt", "upstream v3\n")
	job.must(run3, "add", "upstream.txt")
	job.must(run3, "commit", "-m", "sync: upstream v3")
	job.must(run3, "review", "create", "-t", "Sync from upstream")
	listed = job.must(run3, "review", "list", "--branch", "sync-upstream", "--status", "open", "--json")
	if err := json.Unmarshal([]byte(listed), &open); err != nil || len(open) != 1 || open[0].ID == reviewID {
		t.Fatalf("review list after the third run = %s (err %v); want one new review, not %s", listed, err, reviewID)
	}

	// The token's last use shows in its maker's list.
	var list struct {
		Tokens []struct {
			ID         string `json:"id"`
			LastUsedAt string `json:"last_used_at"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal([]byte(mustGS(t, "", "token", "list", "--json")), &list); err != nil {
		t.Fatal(err)
	}
	used := false
	for _, tok := range list.Tokens {
		used = used || (tok.ID == id && tok.LastUsedAt != "")
	}
	if !used {
		t.Errorf("gs token list does not show %s as used: %+v", id, list.Tokens)
	}
}

// TestScopedTokenExpiredAndRevoked: an expired token says when it expired
// and what to do; a revoked one stops at once.
func TestScopedTokenExpiredAndRevoked(t *testing.T) {
	repo, _ := newRepoAndClone(t)
	id, token := makeScopedToken(t, "--repo", repo, "--push", "sync-*", "--name", "short lived")
	job := newScopedJob(t, token)
	clone := filepath.Join(t.TempDir(), "job")
	job.must("", "clone", repo, clone)

	if got := pgtest.Exec(t, reviewDBURL, `UPDATE scoped_tokens SET expires_at = $2 WHERE id = $1`, id, "2026-01-02T03:04:05Z"); got != 1 {
		t.Fatalf("expire the token: %d rows", got)
	}
	expired := "this token expired on 2026-01-02"
	next := "next: make a new one (gs token create, or Settings > Tokens) and store it as GS_TOKEN"
	wantAll(t, "whoami, expired", job.refused("", "whoami"), expired, next)
	wantAll(t, "review list, expired", job.refused(clone, "review", "list", "--branch", "sync-upstream", "--status", "open", "--json"), "token_expired", expired)
	// On git the refusal is a 403 git prints, never "Authentication failed".
	wantAll(t, "fetch, expired", job.refused(clone, "fetch"), "gs-token-scope: "+expired)
	job.must(clone, "switch", "-c", "sync-a")
	writeFile(t, clone, "a.txt", "a\n")
	job.must(clone, "add", "a.txt")
	job.must(clone, "commit", "-m", "a")
	wantAll(t, "push, expired", job.refused(clone, "push"), expired, next)
	if t.Failed() {
		return
	}

	// A token revoked by its maker stops on its next request.
	if got := pgtest.Exec(t, reviewDBURL, `UPDATE scoped_tokens SET expires_at = $2 WHERE id = $1`, id, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); got != 1 {
		t.Fatalf("renew the token: %d rows", got)
	}
	job.must(clone, "review", "list")
	wantAll(t, "revoke", mustGS(t, "", "token", "revoke", id), "revoked token "+id)
	wantAll(t, "whoami, revoked", job.refused("", "whoami"), "the server rejected this token: it was revoked", next)
	wantAll(t, "review list, revoked", job.refused(clone, "review", "list"), "the server rejected this token: it was revoked", next)
	wantAll(t, "fetch, revoked", job.refused(clone, "fetch"), "gs-token-scope: this token is not valid: it was revoked, or it does not exist")
	pushed := job.refused(clone, "push")
	wantAll(t, "push, revoked", pushed, "it was revoked", next)
	if strings.Contains(pushed, "unset GS_TOKEN") {
		t.Errorf("push, revoked: tells a job to unset GS_TOKEN:\n%s", pushed)
	}
}

// TestScopedTokenCannotMakeTokens: the token commands need a person's
// login, and gs login and logout still refuse while GS_TOKEN is set.
func TestScopedTokenCannotMakeTokens(t *testing.T) {
	repo, _ := newRepoAndClone(t)
	_, token := makeScopedToken(t, "--repo", repo, "--name", "reader")
	job := newScopedJob(t, token)

	wantAll(t, "token create with a token", job.refused("", "token", "create", "--repo", repo, "--push", "x", "--name", "x"),
		"this token may only read "+repo, "next: run it with your own login instead (unset GS_TOKEN)")
	wantAll(t, "token list with a token", job.refused("", "token", "list"), "this token may only read "+repo, "it cannot be used for GET /api/v1/tokens", "next: run it with your own login instead (unset GS_TOKEN)")
	wantAll(t, "logout", job.refused("", "logout"), "GS_TOKEN is set")
	wantAll(t, "login", job.refused("", "login", "--server", serverURL), "GS_TOKEN is set")
	wantAll(t, "whoami, read only", job.must("", "whoami"), "Push:        none (it may only read)")
}
