//go:build integration

package integration_test

import (
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/login"
)

// starPolicy is main's .gitstack/policy.star for the approval tests: an
// agent's review needs a human LGTM, schema queries need a migration, and
// a TODO the review adds shows as a warning.
const starPolicy = `
def review(r):
    reqs = []
    if r.agent:
        reqs.append(lgtms(1, by = HUMANS, reason = "agent change"))
    if r.touches("db/queries/**") and not r.touches("db/migrations/**"):
        reqs.append(block("Schema queries changed without a migration"))
    for f in r.files:
        if [l for l in f.diff().added_lines if "TODO" in l]:
            reqs.append(warn("TODO added in " + f.path))
    if r.is_lane:
        reqs.append(signed("CLA.md"))
    return reqs
`

// starChecksPolicy asks for check "ci" on every review and "lint" on one
// that touches lint/.
const starChecksPolicy = `
def review(r):
    reqs = [check("ci")]
    if r.touches("lint/**"):
        reqs.append(check("lint"))
    return reqs
`

// starAgent points clone at the server with an agent token of user's and
// returns gs run with that token.
func starAgent(t *testing.T, repo, clone, user string) func(args ...string) string {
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
	return func(args ...string) string {
		t.Helper()
		out, err := runGSHome(home, clone, args...)
		if err != nil {
			t.Fatalf("gs %s (as %s's agent): %v\n%s", strings.Join(args, " "), user, err, out)
		}
		return out
	}
}

// starAggregate is the parts of GET .../reviews/{id} the tests read.
type starAggregate struct {
	PolicyWarnings []string `json:"policy_warnings"`
	Approval       *struct {
		Approved bool   `json:"approved"`
		Summary  string `json:"summary"`
	} `json:"approval"`
	Checks *struct {
		Required []struct {
			Name string `json:"name"`
		} `json:"required"`
	} `json:"checks"`
}

func getStarAggregate(t *testing.T, repo, reviewID string) starAggregate {
	t.Helper()
	var out starAggregate
	apiGet(t, aliceToken, repoBase(repo)+"/reviews/"+reviewID, nil, &out)
	return out
}

// TestPolicyStarAgentNeedsHumanLGTM: bob's agent pushes a review, which
// policy.star holds to a human LGTM. carol's LGTM given with her agent
// token doesn't meet it, and gs submit, gs stack and the review page say
// what is missing; gs stack and the page show the TODO warning. alice's
// LGTM (a person token) lands it.
func TestPolicyStarAgentNeedsHumanLGTM(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starPolicy})
	configureGitUser(t, clone, "bob")
	asAgent := starAgent(t, repo, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-agent")
	writeFile(t, clone, "a.txt", "a\n// TODO: tidy\n")
	mustGitIn(t, clone, "add", "a.txt")
	asAgent("commit", "-m", "agent change")
	asAgent("review", "create", "HEAD~1..HEAD", "-t", "agent change")
	asAgent("push")

	carolAgent, err := mintToken(append(os.Environ(), "HOME="+homeDir), "carol", "--agent")
	if err != nil {
		t.Fatal(err)
	}
	lgtmAs(t, carolAgent, repo, "R1")

	setRemoteForUser(t, clone, repo, "bob")
	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	for _, want := range []string{"R1: needs an LGTM (agent change)", "(no_lgtm)"} {
		if !strings.Contains(out, want) {
			t.Errorf("gs submit output lacks %q:\n%s", want, out)
		}
	}
	stack := mustGSAs(t, "bob", clone, "--plain", "stack")
	for _, want := range []string{"needs an LGTM (agent change)", "warning: TODO added in a.txt"} {
		if !strings.Contains(stack, want) {
			t.Errorf("gs stack lacks %q:\n%s", want, stack)
		}
	}
	agg := getStarAggregate(t, repo, "R1")
	if agg.Approval == nil || agg.Approval.Approved || agg.Approval.Summary != "needs an LGTM (agent change)" ||
		!slices.Equal(agg.PolicyWarnings, []string{"TODO added in a.txt"}) {
		t.Errorf("review page: approval %+v, policy_warnings %q", agg.Approval, agg.PolicyWarnings)
	}

	lgtmAs(t, aliceToken, repo, "R1")
	mustGSAs(t, "bob", clone, "submit", "R1", "--squash")
}

// TestPolicyStarBlocksQueriesWithoutMigration: a review that changes
// db/queries/ without db/migrations/ is refused policy_blocked with the
// script's message; adding the migration to it lands it.
func TestPolicyStarBlocksQueriesWithoutMigration(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starPolicy})
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-query")
	commitNewFileAs(t, "bob", clone, "db/queries/users.sql", "SELECT 1;\n", "users query")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "users query")
	mustGSAs(t, "bob", clone, "push")

	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	for _, want := range []string{"R1: Schema queries changed without a migration (policy_blocked)", "next: change the review so the landing policy no longer blocks it, then submit again"} {
		if !strings.Contains(out, want) {
			t.Errorf("gs submit output lacks %q:\n%s", want, out)
		}
	}
	if stack := mustGSAs(t, "bob", clone, "--plain", "stack"); !strings.Contains(stack, "Schema queries changed without a migration") {
		t.Errorf("gs stack does not show the block:\n%s", stack)
	}

	commitNewFileAs(t, "bob", clone, "db/migrations/0001_users.sql", "CREATE TABLE users (id int);\n", "users migration")
	mustGSAs(t, "bob", clone, "push")
	mustGSAs(t, "bob", clone, "submit", "R1", "--squash")
}

// TestPolicyStarRequiredChecksUnion: the land of a stack needs the union
// of its reviews' check(...) names on the batch boundary's tip. R1 asks
// for "lint" and R2 does not, but landing R2 (with R1) is refused
// checks_missing for both, and R2's page lists both as required.
func TestPolicyStarRequiredChecksUnion(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starChecksPolicy})
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat")
	commitNewFile(t, clone, "lint/rules.txt", "r\n", "lint rules")
	commitNewFile(t, clone, "b.txt", "b\n", "b")
	mustGS(t, clone, "push")
	reviewCreate(t, clone, "HEAD~2..HEAD~1", "lint rules")
	reviewCreate(t, clone, "HEAD~1..HEAD", "b")
	mustGS(t, clone, "push")

	status, r := landAPI(t, repo, "R2")
	if status != 409 || r.Error.Code != "checks_missing" {
		t.Fatalf("land R2 = %d %+v; want 409 checks_missing", status, r)
	}
	if got := anyStrings(r.Error.Details["checks"]); !slices.Contains(got, "ci") || !slices.Contains(got, "lint") || r.Error.Details["review_id"] != "R2" {
		t.Fatalf("checks_missing details = %v; want ci and lint on R2", r.Error.Details)
	}

	agg := getStarAggregate(t, repo, "R2")
	var names []string
	if agg.Checks != nil {
		for _, c := range agg.Checks.Required {
			names = append(names, c.Name)
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"ci", "lint"}) {
		t.Errorf("R2's required checks = %v; want ci and lint", names)
	}
}

func anyStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, e := range list {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// TestPolicyStarSelfCheck: a review that brings a broken policy.star is
// run on itself and blocked, even with the owner's LGTM it needs.
func TestPolicyStarSelfCheck(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": starPolicy})
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-policy")
	commitNewFileAs(t, "bob", clone, ".gitstack/policy.star", "def review(r):\n    return [r.nope]\n", "break the policy")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "break the policy")
	mustGSAs(t, "bob", clone, "push")
	lgtmAs(t, aliceToken, repo, "R1")

	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	for _, want := range []string{"this review's policy.star fails: .gitstack/policy.star:2:14", "(policy_blocked)", "next: fix the review's .gitstack/policy.star, then submit again"} {
		if !strings.Contains(out, want) {
			t.Errorf("gs submit output lacks %q:\n%s", want, out)
		}
	}
}

// TestPolicyStarBrokenOnMain: with a broken policy.star on main a
// writer's land is refused policy_invalid, and the owner lands the fix
// past it; the writer's review then lands under the fixed script.
func TestPolicyStarBrokenOnMain(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{".gitstack/policy.star": "def review(r):\n    return [r.nope]\n"})
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-bob")
	commitNewFileAs(t, "bob", clone, "b.txt", "b\n", "b")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "b")
	mustGSAs(t, "bob", clone, "push")

	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	for _, want := range []string{".gitstack/policy.star:2:14", "(policy_invalid)", "next: ask a repo owner to land a fix to .gitstack/policy.star"} {
		if !strings.Contains(out, want) {
			t.Errorf("gs submit output lacks %q:\n%s", want, out)
		}
	}

	fix := t.TempDir()
	if out, err := exec.Command("git", "clone", "-q", serverURL+"/"+repo+".git", fix).CombinedOutput(); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	configureGitUser(t, fix, "alice")
	mustGitIn(t, fix, "checkout", "-q", "-b", "fix-policy")
	writeFile(t, fix, ".gitstack/policy.star", "def review(r):\n    return []\n")
	mustGitIn(t, fix, "add", ".gitstack/policy.star")
	mustGS(t, fix, "commit", "-m", "fix the policy")
	reviewCreate(t, fix, "HEAD~1..HEAD", "fix the policy")
	mustGS(t, fix, "push")
	mustGS(t, fix, "submit", "R2", "--squash")

	mustGSAs(t, "bob", clone, "submit", "R1", "--squash")
}

// TestPolicyStarBesideTOMLRules: policy.star beside a policy.toml that
// still sets min_lgtms is an invalid policy, so nothing is silently
// ignored.
func TestPolicyStarBesideTOMLRules(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndCloneWith(t, map[string]string{
		".gitstack/policy.star": starPolicy,
		".gitstack/policy.toml": "[approvals]\nmin_lgtms = 1\n",
	})
	setRemoteForUser(t, clone, repo, "bob")
	configureGitUser(t, clone, "bob")
	mustGitIn(t, clone, "checkout", "-q", "-b", "feat-both")
	commitNewFileAs(t, "bob", clone, "b.txt", "b\n", "b")
	reviewCreateAs(t, "bob", clone, "HEAD~1..HEAD", "b")
	mustGSAs(t, "bob", clone, "push")
	lgtmAs(t, aliceToken, repo, "R1")

	out := mustSubmitFailAs(t, "bob", clone, "R1", "--squash")
	if !strings.Contains(out, "(policy_invalid)") || !strings.Contains(out, "min_lgtms") {
		t.Errorf("gs submit output:\n%s", out)
	}
}
