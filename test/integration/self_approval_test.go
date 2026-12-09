//go:build integration

package integration_test

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/login"
)

// selfPolicy holds a review to a person's LGTM and lets the one who sent
// the agent give it (lgtms(self = True)).
var selfPolicy = starOf("lgtms(1, by = HUMANS, self = True)")

// agentRunner points clone at the server with an agent token of user's
// and returns gs run with that token, its error returned.
func agentRunner(t *testing.T, repo, clone, user string) func(args ...string) (string, error) {
	t.Helper()
	token, err := mintToken(append(os.Environ(), "HOME="+homeDir), user, "--agent")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := login.PersistAt(home, serverURL, token, true); err != nil {
		t.Fatal(err)
	}
	mustGitIn(t, clone, "config", "--local", "credential.helper", "")
	u, err := url.Parse(serverURL + "/" + repo + ".git")
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("gs", token)
	mustGitIn(t, clone, "remote", "set-url", "origin", u.String())
	return func(args ...string) (string, error) { return runGSHome(home, clone, args...) }
}

// agentPushesReview has run (an agent's gs) commit and push one review on
// branch.
func agentPushesReview(t *testing.T, clone, branch string, run func(args ...string) (string, error)) {
	t.Helper()
	must := func(args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil {
			t.Fatalf("gs %s (as an agent): %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	mustGitIn(t, clone, "checkout", "-q", "-b", branch)
	writeFile(t, clone, branch+".txt", "a\n")
	mustGitIn(t, clone, "add", branch+".txt")
	must("commit", "-m", "agent change")
	must("review", "create", "HEAD~1..HEAD", "-t", "agent change")
	must("push")
}

// TestSelfApproval: bob's agent writes a review under lgtms(1, by =
// HUMANS, self = True). Its own LGTM doesn't count; bob's, given with his
// person token, does, gs stack says so, and the agent lands it. On a second review bob
// pushes a change himself, and from then on his LGTM doesn't count.
func TestSelfApproval(t *testing.T) {
	t.Parallel()

	t.Run("the person approves the agent's work", func(t *testing.T) {
		t.Parallel()
		repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": selfPolicy})
		configureGitUser(t, clone, "bob")
		agent := agentRunner(t, repo, clone, "bob")
		agentPushesReview(t, clone, "feat-self", agent)

		if out, err := agent("submit", "R1", "--squash"); err == nil || !strings.Contains(out, "(no_lgtm)") {
			t.Fatalf("agent's submit before any LGTM: %v\n%s\nwant no_lgtm", err, out)
		}
		if out, err := agent("review", "approve", "R1"); err != nil {
			t.Fatalf("agent's LGTM: %v\n%s", err, out)
		}
		if out, err := agent("submit", "R1", "--squash"); err == nil || !strings.Contains(out, "(no_lgtm)") {
			t.Fatalf("agent's submit after its own LGTM: %v\n%s\nwant no_lgtm", err, out)
		}
		lgtmAs(t, bobToken, repo, "R1")
		if out, err := agent("--plain", "stack"); err != nil || !strings.Contains(out, "approved by bob (self, agent-written)") {
			t.Errorf("gs stack after bob's LGTM: %v\n%s\nwant the self-approval line", err, out)
		}
		if out, err := agent("submit", "R1", "--squash"); err != nil {
			t.Fatalf("agent's submit after bob's LGTM: %v\n%s", err, out)
		}
	})

	t.Run("a push of the person's own ends it", func(t *testing.T) {
		t.Parallel()
		repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": selfPolicy})
		configureGitUser(t, clone, "bob")
		agentPushesReview(t, clone, "feat-hand", agentRunner(t, repo, clone, "bob"))

		setRemoteForUser(t, clone, repo, "bob")
		writeFile(t, clone, "feat-hand.txt", "by hand\n")
		mustGitIn(t, clone, "add", "feat-hand.txt")
		mustGSAs(t, "bob", clone, "amend", "-m", "agent change")
		mustGSAs(t, "bob", clone, "push")
		lgtmAs(t, bobToken, repo, "R1")
		if out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash"); !strings.Contains(out, "(no_lgtm)") {
			t.Fatalf("bob's submit after his own push and LGTM:\n%s\nwant no_lgtm", out)
		}
		lgtmAs(t, carolToken, repo, "R1")
		mustGSAs(t, "bob", clone, "submit", "R1", "--squash")
	})
}

// TestAgentsBypassFalse: with AGENTS_BYPASS = False alice's agent, on a
// repo she owns, neither lands past the policy nor skips its checks; alice
// herself still does both.
func TestAgentsBypassFalse(t *testing.T) {
	t.Parallel()
	policy := "AGENTS_BYPASS = False\n\n" + starOf(`lgtms(1, by = HUMANS, self = True), check("ci")`)
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": policy})
	agent := agentRunner(t, repo, clone, "alice")
	agentPushesReview(t, clone, "feat-strict", agent)

	if out, err := agent("submit", "R1", "--squash"); err == nil || !strings.Contains(out, "(no_lgtm)") {
		t.Fatalf("owner's agent, unapproved: %v\n%s\nwant no_lgtm", err, out)
	}
	lgtmAs(t, aliceToken, repo, "R1")
	if out, err := agent("submit", "R1", "--squash", "--skip-checks"); err == nil || !strings.Contains(out, "agent_cannot_skip_checks") {
		t.Fatalf("owner's agent, --skip-checks: %v\n%s\nwant agent_cannot_skip_checks", err, out)
	}
	setRemoteForUser(t, clone, repo, "alice")
	mustGS(t, clone, "submit", "R1", "--squash", "--skip-checks")
}
