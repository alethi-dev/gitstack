//go:build integration

package integration_test

import (
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/login"
)

// TestAgentTokenPushAndLGTM: bob pushes a review with an agent token
// (dev mint-device-token --agent, what gs login --agent mints), and carol
// approves it with hers. The server records the patchset as an agent's
// (pushed_by_agent) and stamps the LGTM client_kind "agent", though gs
// sent nothing of the kind. bob's person token pushes the next patchset,
// which is not an agent's, and alice's person LGTM stays "human".
func TestAgentTokenPushAndLGTM(t *testing.T) {
	t.Parallel()
	env := append(os.Environ(), "HOME="+homeDir)
	bobAgent, err := mintToken(env, "bob", "--agent")
	if err != nil {
		t.Fatal(err)
	}
	carolAgent, err := mintToken(env, "carol", "--agent")
	if err != nil {
		t.Fatal(err)
	}
	agentHome := t.TempDir()
	if err := login.PersistAt(agentHome, serverURL, bobAgent, true); err != nil {
		t.Fatal(err)
	}

	repo, clone := newRepoAndClone(t)
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "config", "--local", "credential.helper", "")
	u, err := url.Parse(serverURL + "/" + repo + ".git")
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword("gs", bobAgent)
	mustGitIn(t, clone, "remote", "set-url", "origin", u.String())
	asAgent := func(args ...string) string {
		t.Helper()
		out, err := runGSHome(agentHome, clone, args...)
		if err != nil {
			t.Fatalf("gs %s (as bob's agent): %v\n%s", strings.Join(args, " "), err, out)
		}
		return out
	}

	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-agent")
	writeFile(t, clone, "a.txt", "a\n")
	mustGitIn(t, clone, "add", "a.txt")
	asAgent("commit", "-m", "agent change")
	if out := asAgent("review", "create", "HEAD~1..HEAD", "-t", "agent change"); !strings.Contains(out, "created R") {
		t.Fatalf("review create: %s", out)
	}
	asAgent("push")

	ps := agentPatchsets(t, repo, "R1")
	if len(ps) != 1 || !ps[0].PushedByAgent || ps[0].PushedBy.ULID != bobULID {
		t.Fatalf("R1 patchsets = %+v; want one pushed by bob's agent", ps)
	}

	lgtmAs(t, carolAgent, repo, "R1")
	lgtmAs(t, aliceToken, repo, "R1")
	kinds := map[string]string{}
	var out struct {
		LGTMs []struct {
			Reviewer struct {
				ULID string `json:"ulid"`
			} `json:"reviewer"`
			ClientKind string `json:"client_kind"`
		} `json:"lgtms"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/R1", nil, &out)
	for _, l := range out.LGTMs {
		kinds[l.Reviewer.ULID] = l.ClientKind
	}
	if kinds[carolULID] != "agent" || kinds[aliceULID] != "human" {
		t.Errorf("LGTM client_kind by reviewer = %v; want carol (agent token) agent, alice human", kinds)
	}

	// bob's person token pushes the next patchset: not an agent's.
	setRemoteForUser(t, clone, repo, "bob")
	writeFile(t, clone, "a.txt", "a2\n")
	mustGitIn(t, clone, "add", "a.txt")
	mustGSAs(t, "bob", clone, "amend", "-m", "agent change")
	mustGSAs(t, "bob", clone, "push")
	ps = agentPatchsets(t, repo, "R1")
	if len(ps) != 2 || !ps[0].PushedByAgent || ps[1].PushedByAgent {
		t.Errorf("R1 patchsets = %+v; want the first an agent's and the second not", ps)
	}
}

type agentPatchset struct {
	Num           int  `json:"num"`
	PushedByAgent bool `json:"pushed_by_agent"`
	PushedBy      struct {
		ULID string `json:"ulid"`
	} `json:"pushed_by"`
}

func agentPatchsets(t *testing.T, repo, reviewID string) []agentPatchset {
	t.Helper()
	var out struct {
		Patchsets []agentPatchset `json:"patchsets"`
	}
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out.Patchsets
}
