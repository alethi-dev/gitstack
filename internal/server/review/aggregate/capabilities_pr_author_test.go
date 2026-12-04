package aggregate

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// All lists the writers, for the PR author lookup (reviewpolicy.PRAuthors).
func (s policyUsers) All(ctx context.Context) ([]users.User, error) {
	var out []users.User
	for _, u := range s.byULID {
		out = append(out, *u)
	}
	return out, nil
}

// prPolicyDeps is depsWithPolicy with U_REVIEWER's GitHub account linked
// as rev-gh, and an ejected review by the bot whose PR rev-gh wrote.
func prPolicyDeps(t *testing.T, policy string) (Deps, *store.Review) {
	t.Helper()
	deps := depsWithPolicy(t, policy)
	deps.Users.(policyUsers).byULID["U_REVIEWER"].GitHubLogin = "Rev-GH"
	rev := policyReview("U_BOT")
	rev.OriginAuthor = "rev-gh"
	deps.prAuthors = readPRAuthors(context.Background(), deps.Users, nil, rev, nil)
	return deps, rev
}

// The review page judges an ejected PR as the land gate does: the PR
// author's LGTM is not an approval, and they are not offered the LGTM.
func TestCapabilitiesPRAuthorLGTMDoesNotCount(t *testing.T) {
	deps, rev := prPolicyDeps(t, "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	owner := CallerUser{ULID: "U_AUTHOR"}

	caps := computeCapabilities(context.Background(), deps, rev, nil, nil, activeLGTMs("U_REVIEWER"), nil, nil, owner)
	if caps.CanLand || caps.LandBlockedBy == nil || *caps.LandBlockedBy != reviewpolicy.CodeNoLGTM {
		t.Fatalf("owner, only the PR author's LGTM: can_land %v blocked %v; want no_lgtm", caps.CanLand, deref(caps.LandBlockedBy))
	}
	if caps.LandApproval == nil || caps.LandApproval.LGTMs != 0 {
		t.Errorf("land_approval = %+v; want 0 LGTMs counted", caps.LandApproval)
	}
	if caps := computeCapabilities(context.Background(), deps, rev, nil, nil, activeLGTMs("U_REVIEWER", "U_DEV2"), nil, nil, owner); !caps.CanLand {
		t.Errorf("owner, another writer's LGTM: can_land false (blocked %v); want true", deref(caps.LandBlockedBy))
	}

	rec, _ := deps.Repos.Get(context.Background(), "tester", "demo")
	if st := reviewApproval(context.Background(), deps, rec, reviewPolicyFile(deps, rec), rev, activeLGTMs("U_REVIEWER")); st.Approved() || st.LGTMs != 0 {
		t.Errorf("approval verdict = %+v; want not approved, 0 LGTMs", st)
	}

	if caps := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, CallerUser{ULID: "U_REVIEWER"}); caps.CanLGTM {
		t.Error("PR author: can_lgtm = true; want false, their LGTM would not count")
	}
	if caps := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, CallerUser{ULID: "U_DEV2"}); !caps.CanLGTM {
		t.Error("another writer: can_lgtm = false; want true")
	}
	// Being the PR's author is not authorship for what the author may do.
	if caps := computeCapabilities(context.Background(), deps, rev, nil, nil, nil, nil, nil, CallerUser{ULID: "U_REVIEWER"}); caps.CanAbandon || caps.CanSetAutomerge {
		t.Errorf("PR author: can_abandon %v can_set_automerge %v; want both false", caps.CanAbandon, caps.CanSetAutomerge)
	}
}

// GetReview reads the PR author's accounts for the capabilities: the
// writer whose linked GitHub login wrote the ejected PR is not offered
// the LGTM; the owner is.
func TestGetReviewPRAuthorCannotLGTM(t *testing.T) {
	resetReviewAggregateCacheForTests()
	deps, owner := newDeps(t)
	prAuthor, _ := ulid.New()
	if err := deps.Users.Add(context.Background(), users.User{ULID: prAuthor, Handle: "contributor", GitHubLogin: "Octo", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := deps.Repos.SetGrant(context.Background(), "tester", "demo", prAuthor, registry.RoleWrite, owner); err != nil {
		t.Fatal(err)
	}
	bot, _ := ulid.New()
	bare := repotest.Path(deps.RepoRoot, "tester", "demo")
	if err := storetest.Mutate(context.Background(), bare, "R1", func(r *store.Review) error {
		r.AuthorULID, r.OriginAuthor = bot, "octo"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		caller string
		want   bool
	}{{prAuthor, false}, {owner, true}} {
		agg, _, err := GetReview(context.Background(), deps, "tester", "demo", "R1", "", "", tt.caller)
		if err != nil {
			t.Fatal(err)
		}
		if agg.Capabilities.CanLGTM != tt.want {
			t.Errorf("caller %s: can_lgtm = %v; want %v", tt.caller, agg.Capabilities.CanLGTM, tt.want)
		}
	}
}

// The review page reads the PR author's accounts on every view: a writer
// who links the PR's GitHub login after their LGTM stops it counting at
// once, and the ETag changes, so neither the server cache nor a client's
// If-None-Match keeps the old verdict.
func TestGetReviewPRAuthorLinkedLaterChangesVerdict(t *testing.T) {
	resetReviewAggregateCacheForTests()
	deps, owner := newDeps(t)
	bare := repotest.Path(deps.RepoRoot, "tester", "demo")
	git := func(stdin string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"--git-dir", bare}, args...)...)
		cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	policy := git("[approvals]\nmin_lgtms = 1\n", "hash-object", "-w", "--stdin")
	sub := git("100644 blob "+policy+"\tpolicy.toml\n", "mktree")
	mainTip := git("", "commit-tree", git("040000 tree "+sub+"\t.gitstack\n", "mktree"), "-m", "main")
	git("", "update-ref", "refs/heads/main", mainTip)

	writer, _ := ulid.New()
	if err := deps.Users.Add(context.Background(), users.User{ULID: writer, Handle: "contributor", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := deps.Repos.SetGrant(context.Background(), "tester", "demo", writer, registry.RoleWrite, owner); err != nil {
		t.Fatal(err)
	}
	bot, _ := ulid.New()
	if err := storetest.Mutate(context.Background(), bare, "R1", func(r *store.Review) error {
		r.AuthorULID, r.OriginAuthor = bot, "octo"
		r.Patchsets = []store.Patchset{{Num: 1, TipSHA: mainTip}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	appendOps(t, bare, "R1", writer, []map[string]any{{"op": "lgtm_given", "patchset": 1}})

	agg, etag1, err := GetReview(context.Background(), deps, "tester", "demo", "R1", "", "", owner)
	if err != nil {
		t.Fatal(err)
	}
	if agg.Approval == nil || !agg.Approval.Approved {
		t.Fatalf("unlinked writer's LGTM: approval = %+v; want approved", agg.Approval)
	}

	if _, err := deps.Users.SetGitHubAccount(context.Background(), writer, users.GitHubAccount{ID: 9001, Login: "Octo"}); err != nil {
		t.Fatal(err)
	}
	agg, etag2, err := GetReview(context.Background(), deps, "tester", "demo", "R1", "", "", owner)
	if err != nil {
		t.Fatal(err)
	}
	if agg.Approval == nil || agg.Approval.Approved {
		t.Errorf("writer linked as the PR author: approval = %+v; want not approved", agg.Approval)
	}
	if etag1 == etag2 {
		t.Errorf("ETag %q unchanged after the PR author linked GitHub", etag1)
	}
}
