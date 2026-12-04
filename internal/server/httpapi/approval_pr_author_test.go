package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// prReview opens a one-commit review as an ejected GitHub pull request
// leaves it: authored by the server's bot, with the PR author's GitHub
// login kept as OriginAuthor. It returns the review's id.
func (f *approvalFixture) prReview(t *testing.T, prAuthorLogin string) string {
	t.Helper()
	bot, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	id := f.review(t, users.User{ULID: bot})
	h := storetest.MustOpen(t, f.bare)
	if err := store.Mutate(context.Background(), h, id, func(rec *store.Review) error {
		rec.OriginAuthor = prAuthorLogin
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// linkGitHub records login as u's linked GitHub login, on an account id
// the test never reads.
func (f *approvalFixture) linkGitHub(t *testing.T, u *users.User, login string) {
	t.Helper()
	u.GitHubLogin = login
	if _, err := f.srv.users.SetGitHubAccount(context.Background(), u.ULID, users.GitHubAccount{ID: 9001, Login: login}); err != nil {
		t.Fatal(err)
	}
}

// The person who wrote an ejected PR is its author for the land gate:
// matched through their linked GitHub login (without case), their LGTM
// does not meet min_lgtms; another writer's does.
func TestLandApprovalPolicyPRAuthorLGTMDoesNotCount(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	f.linkGitHub(t, &f.bob, "Bob-GH")
	id := f.prReview(t, "bob-gh")
	seedLGTM(t, f.bare, id, f.bob.ULID)
	status, ref := f.land(t, id, aliceToken)
	if status != http.StatusConflict || ref.Code != "no_lgtm" {
		t.Fatalf("owner landing a PR its author approved = %d %+v; want 409 no_lgtm", status, ref)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("with another writer's LGTM = %d %+v; want 200", status, ref)
	}
}

// A handle that matches the PR author's login is not a GitHub link: eve
// never linked GitHub, so her LGTM counts on a PR whose author is "eve".
func TestLandApprovalPolicyPRAuthorNeedsGitHubLink(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	id := f.prReview(t, "eve")
	seedLGTM(t, f.bare, id, f.eve.ULID)
	if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("LGTM from an unlinked user whose handle is the login = %d %+v; want 200", status, ref)
	}
}

// Automerge (no owner bypass) holds the same rule.
func TestAutomergeLandPolicyPRAuthorLGTMDoesNotCount(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	f.linkGitHub(t, &f.bob, "bob-gh")
	id := f.prReview(t, "bob-gh")
	seedLGTM(t, f.bare, id, f.bob.ULID)
	ctx := context.Background()
	rec, _ := f.srv.repos.Get(ctx, "alice", "demo")
	file, err := reviewpolicy.LoadFile(ctx, f.bare, rec)
	if err != nil {
		t.Fatal(err)
	}
	plan, lerr := landing.BuildPlan(ctx, storetest.MustOpen(t, f.bare), f.bare, "alice/demo", "feat-"+id, id)
	if lerr != nil {
		t.Fatalf("plan: %+v", lerr)
	}
	ap := landApprovals{File: file, Resolve: reviewpolicy.UserResolver(ctx, f.srv.users),
		PRAuthors: reviewpolicy.NewPRAuthors(f.srv.users), Facts: landFactsFor(t, f.bare, plan)}
	if lerr := automergeLandPolicy(ctx, rec, plan, ap); lerr == nil || lerr.Code != "no_lgtm" {
		t.Fatalf("automerge with only the PR author's LGTM = %+v; want no_lgtm", lerr)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)
	ap.Facts = landFactsFor(t, f.bare, plan)
	if lerr := automergeLandPolicy(ctx, rec, plan, ap); lerr != nil {
		t.Fatalf("automerge with another writer's LGTM = %+v; want allowed", lerr)
	}
}

// getJSON GETs path on the fixture's server as token and decodes the body.
func (f *approvalFixture) getJSON(t *testing.T, path, token string, out any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, f.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("GET %s = %d: %s", path, res.StatusCode, b)
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

// writeManifest records id as the one review of its branch feat-<id>.
func (f *approvalFixture) writeManifest(t *testing.T, id string) {
	t.Helper()
	tip := mustRevParse(t, f.bare, "refs/heads/feat-"+id)
	blob, err := manifest.MarshalBlob(&manifest.Manifest{Branch: "feat-" + id, BranchTip: tip,
		Reviews: []manifest.ManifestRow{{ReviewID: id, TipSHA: tip}}})
	if err != nil {
		t.Fatal(err)
	}
	hc := newGitCmd(f.bare, "hash-object", "-w", "--stdin")
	hc.Stdin = strings.NewReader(string(blob))
	out, err := hc.Output()
	if err != nil {
		t.Fatal(err)
	}
	mustUpdateRef(t, f.bare, "refs/gitstack/branches/feat-"+id+"/manifest", strings.TrimSpace(string(out)))
}

type prAuthorSignals struct {
	ReviewID  string      `json:"review_id"`
	LGTMCount *int        `json:"lgtm_count"`
	Approval  apiApproval `json:"approval"`
}

// The review list's and gs stack's signals count LGTMs and judge approval
// as the land gate does: the PR author's own LGTM is in neither.
func TestReviewSignalsPRAuthorLGTMDoesNotCount(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	f.linkGitHub(t, &f.bob, "bob-gh")
	id := f.prReview(t, "Bob-GH")
	f.writeManifest(t, id)
	seedLGTM(t, f.bare, id, f.bob.ULID)

	check := func(t *testing.T, where string, rows []prAuthorSignals, wantLGTMs int, wantApproved bool) {
		t.Helper()
		if len(rows) != 1 || rows[0].ReviewID != id || rows[0].LGTMCount == nil {
			t.Fatalf("%s rows = %+v; want %s with signals", where, rows, id)
		}
		if got := rows[0]; *got.LGTMCount != wantLGTMs || got.Approval.LGTMs != wantLGTMs || got.Approval.Approved != wantApproved {
			t.Errorf("%s: lgtm_count %d, approval %+v; want %d LGTMs, approved %v", where, *got.LGTMCount, got.Approval, wantLGTMs, wantApproved)
		}
	}
	read := func(t *testing.T, wantLGTMs int, wantApproved bool) {
		t.Helper()
		var list struct {
			Reviews []prAuthorSignals `json:"reviews"`
		}
		f.getJSON(t, "/api/v1/repos/alice/demo/reviews?signals=1&limit=10", aliceToken, &list)
		check(t, "review list", list.Reviews, wantLGTMs, wantApproved)
		var stack struct {
			Reviews []prAuthorSignals `json:"reviews"`
		}
		f.getJSON(t, "/api/v1/repos/alice/demo/branches/feat-"+id+"/manifest?signals=1", aliceToken, &stack)
		check(t, "branch manifest", stack.Reviews, wantLGTMs, wantApproved)
	}
	read(t, 0, false)
	seedLGTM(t, f.bare, id, f.eve.ULID)
	read(t, 1, true)
	if found, nonMember := lgtmNonMember(t, f, id, f.eve.ULID); !found || nonMember {
		t.Errorf("review page: eve's LGTM found %v, non_member %v; want it shown as counted", found, nonMember)
	}
}

// lgtmNonMember reads review id as the review page does and reports
// whether reviewer's LGTM is on it and marked non_member (the policy does
// not count it).
func lgtmNonMember(t *testing.T, f *approvalFixture, id, reviewer string) (found, nonMember bool) {
	t.Helper()
	var agg struct {
		LGTMs []struct {
			Reviewer struct {
				ULID string `json:"ulid"`
			} `json:"reviewer"`
			NonMember bool `json:"non_member"`
		} `json:"lgtms"`
	}
	f.getJSON(t, "/api/v1/repos/alice/demo/reviews/"+id, aliceToken, &agg)
	for _, l := range agg.LGTMs {
		if l.Reviewer.ULID == reviewer {
			return true, l.NonMember
		}
	}
	return false, false
}

// When GitStack can't tell who pushed a pull request's patchset, no LGTM
// counts on its review: the review list and gs stack count none, and say
// why.
func TestReviewSignalsUnknownPusherCountsNoLGTM(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "[approvals]\nmin_lgtms = 1\nowners_bypass = false\n")
	id := f.prReview(t, "bob-gh")
	f.writeManifest(t, id)
	if err := store.Mutate(context.Background(), storetest.MustOpen(t, f.bare), id, func(rec *store.Review) error {
		rec.Patchsets[0].PushedByULID = refs.SystemULID // synced with no webhook naming the push
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedLGTM(t, f.bare, id, f.eve.ULID)

	var list struct {
		Reviews []prAuthorSignals `json:"reviews"`
	}
	f.getJSON(t, "/api/v1/repos/alice/demo/reviews?signals=1&limit=10", aliceToken, &list)
	var stack struct {
		Reviews []prAuthorSignals `json:"reviews"`
	}
	f.getJSON(t, "/api/v1/repos/alice/demo/branches/feat-"+id+"/manifest?signals=1", aliceToken, &stack)
	for where, rows := range map[string][]prAuthorSignals{"review list": list.Reviews, "branch manifest": stack.Reviews} {
		if len(rows) != 1 || rows[0].LGTMCount == nil {
			t.Fatalf("%s rows = %+v; want %s with signals", where, rows, id)
		}
		got := rows[0]
		if *got.LGTMCount != 0 || got.Approval.LGTMs != 0 || got.Approval.Approved || !got.Approval.UnknownPusher ||
			!strings.Contains(got.Approval.Summary, "can't tell who pushed") {
			t.Errorf("%s: lgtm_count %d, approval %+v; want no LGTM counted and the unknown pusher named", where, *got.LGTMCount, got.Approval)
		}
	}
	if found, nonMember := lgtmNonMember(t, f, id, f.eve.ULID); !found || !nonMember {
		t.Errorf("review page: eve's LGTM found %v, non_member %v; want it shown as not counted", found, nonMember)
	}
}

// ?involves= names the user whose linked GitHub account wrote a PR-synced
// or ejected review; a handle that only matches the login does not.
func TestReviewsListInvolvesPRAuthor(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.linkGitHub(t, &f.bob, "Bob-GH")
	bobs := f.prReview(t, "bob-gh")
	eves := f.prReview(t, "eve") // eve never linked GitHub
	f.review(t, f.alice)
	involves := func(who string) []string {
		var list struct {
			Reviews []struct {
				ReviewID string `json:"review_id"`
			} `json:"reviews"`
		}
		f.getJSON(t, "/api/v1/repos/alice/demo/reviews?involves="+who, aliceToken, &list)
		var ids []string
		for _, r := range list.Reviews {
			ids = append(ids, r.ReviewID)
		}
		return ids
	}
	if got := involves("bob"); len(got) != 1 || got[0] != bobs {
		t.Errorf("involves=bob = %v; want [%s], the PR bob-gh wrote", got, bobs)
	}
	if got := involves("eve"); len(got) != 0 {
		t.Errorf("involves=eve = %v; want none: eve has no GitHub link (%s is by login eve)", got, eves)
	}
}
