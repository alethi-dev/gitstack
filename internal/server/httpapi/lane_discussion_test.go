package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// laneDiscussion is reviewfixture's acme/site made public and owned by
// alice, with eve a signed-in non-member and R3 moved into eve's lane.
type laneDiscussion struct {
	srv   *Server
	ts    *httptest.Server
	alice users.User
	eve   users.User
	fx    reviewfixture.Repo
}

func newLaneDiscussion(t *testing.T) laneDiscussion {
	t.Helper()
	alice, eve := aliceUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, eve}, nil)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	rec.OwnerULID = alice.ULID
	rec.Visibility = registry.VisibilityPublic
	if err := srv.repos.Create(t.Context(), rec); err != nil {
		t.Fatal(err)
	}
	if err := storetest.Mutate(context.Background(), fx.Bare, "R3", func(r *store.Review) error {
		r.BranchName = refs.LaneStack(eve.ULID, "solo").Key()
		r.AuthorULID = eve.ULID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return laneDiscussion{srv: srv, ts: ts, alice: alice, eve: eve, fx: fx}
}

// post sends body to the acme/site API path as tok's user and returns the
// status and error code.
func (d laneDiscussion) post(t *testing.T, path, body, tok string) (int, string) {
	t.Helper()
	res := doAuthPOST(t, d.ts, "/api/v1/repos/acme/site"+path, body, tok)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var env struct {
		Error struct{ Code string } `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	return res.StatusCode, env.Error.Code
}

func commentBody(id string) string {
	return `{"ops":[{"op":"comment_created","comment_id":"` + id + `","body":"a thought","anchor":{"kind":"change"}}]}`
}

// A non-member may LGTM: it is shown and never counts toward the landing
// policy (Approvers lists only owners and writers). They may not approve
// their own lane.
func TestNonMemberLGTM(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	if c := d.view(t, "R2", eveToken).Capabilities; !c.CanLGTM || c.CanWithdrawLGTM {
		t.Errorf("non-member on an owner review = %+v; want the LGTM control", c)
	}
	if c := d.view(t, "R3", eveToken).Capabilities; c.CanLGTM {
		t.Errorf("non-member on their own lane = %+v; want no LGTM control", c)
	}
	if status, code := d.post(t, "/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, eveToken); status != http.StatusOK {
		t.Fatalf("non-member LGTM on an owner review = %d %s; want 200", status, code)
	}
	if c := d.view(t, "R2", eveToken).Capabilities; c.CanLGTM || !c.CanWithdrawLGTM {
		t.Errorf("non-member after their LGTM = %+v; want withdraw only", c)
	}
	for _, l := range d.view(t, "R2", aliceToken).LGTMs {
		reviewer, _ := l["reviewer"].(map[string]any)
		if want := reviewer["ulid"] == d.eve.ULID; (l["non_member"] == true) != want {
			t.Errorf("LGTM %+v non_member = %v; want %v", reviewer, l["non_member"], want)
		}
	}
	if status, code := d.post(t, "/reviews/R3/submit", `{"verdict":"lgtm","ops":[]}`, eveToken); status != http.StatusForbidden || code != "lane_self_approve" {
		t.Fatalf("LGTM on one's own lane = %d %s; want 403 lane_self_approve", status, code)
	}
	if status, code := d.post(t, "/reviews/R2/submit", `{"ops":[],"resolves":["01HY0000000000000000000P06"]}`, eveToken); status != http.StatusForbidden {
		t.Fatalf("non-member resolves via submit = %d %s; want 403", status, code)
	}
}

// A non-member resolves threads only on their own lane.
func TestNonMemberResolvesOnlyOnTheirLane(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	onOwner, onLane := newID(t), newID(t)
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(onOwner), eveToken); status != http.StatusOK {
		t.Fatalf("comment on R2 = %d %s", status, code)
	}
	if status, code := d.post(t, "/reviews/R3/submit", commentBody(onLane), eveToken); status != http.StatusOK {
		t.Fatalf("comment on R3 = %d %s", status, code)
	}
	if status, code := d.post(t, "/threads/"+onOwner+"/resolve?review_id=R2", `{}`, eveToken); status != http.StatusForbidden || code != "lane_only" {
		t.Errorf("resolve on an owner review = %d %s; want 403 lane_only", status, code)
	}
	if status, code := d.post(t, "/threads/"+onLane+"/resolve?review_id=R3", `{}`, eveToken); status != http.StatusOK {
		t.Errorf("resolve on their own lane = %d %s; want 200", status, code)
	}
	if c := d.view(t, "R2", eveToken).Capabilities; c.CanResolveThreads || len(c.Resolvable) != 0 {
		t.Errorf("non-member's resolve capability on an owner review = %+v; want none", c)
	}
	if c := d.view(t, "R3", eveToken).Capabilities; !c.CanResolveThreads {
		t.Errorf("non-member's resolve capability on their own lane = %+v; want it", c)
	}
	if c := d.view(t, "R2", aliceToken).Capabilities; !c.CanResolveThreads {
		t.Errorf("a writer's resolve capability = %+v; want it", c)
	}
}

// A new account's comments on a repo it cannot write are capped per day.
func TestNewAccountCommentCap(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	d.srv.WithNewAccounts(newaccount.New(d.srv.sqlDB, newaccount.Limits{Comments: 1}))
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(newID(t)), eveToken); status != http.StatusOK {
		t.Fatalf("first comment = %d %s", status, code)
	}
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(newID(t)), eveToken); status != http.StatusTooManyRequests || code != "new_account_daily" {
		t.Fatalf("second comment = %d %s; want 429 new_account_daily", status, code)
	}
	if status, code := d.post(t, "/threads/"+reviewfixture.SiblingComment+"/reply?review_id=R2", `{"body":"me too"}`, eveToken); status != http.StatusTooManyRequests {
		t.Fatalf("reply past the cap = %d %s; want 429", status, code)
	}
	// The repo's owner is not held to it.
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(newID(t)), aliceToken); status != http.StatusOK {
		t.Fatalf("owner comment = %d %s", status, code)
	}
}

func newID(t *testing.T) string {
	t.Helper()
	id, err := ulid.New()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// A blocked user cannot comment, reply or LGTM on the repo.
func TestBlockedUserCannotDiscuss(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	if err := d.srv.Blocks().Block(context.Background(), "acme", "site", d.eve.ULID, d.alice.ULID); err != nil {
		t.Fatal(err)
	}
	for name, try := range map[string]func() (int, string){
		"comment": func() (int, string) { return d.post(t, "/reviews/R2/submit", commentBody(newID(t)), eveToken) },
		"reply": func() (int, string) {
			return d.post(t, "/threads/"+reviewfixture.SiblingComment+"/reply?review_id=R2", `{"body":"me too"}`, eveToken)
		},
		"lgtm": func() (int, string) { return d.post(t, "/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, eveToken) },
	} {
		if status, code := try(); status != http.StatusForbidden || code != "blocked" {
			t.Errorf("%s by a blocked user = %d %s; want 403 blocked", name, status, code)
		}
	}
}

// laneView is the part of a review aggregate the lane and moderation view
// decorates.
type laneView struct {
	Comments     []map[string]any `json:"comments"`
	LGTMs        []map[string]any `json:"lgtms"`
	Capabilities struct {
		CanLand           bool     `json:"can_land"`
		Blocked           bool     `json:"blocked"`
		Denounced         bool     `json:"denounced"`
		CanComment        bool     `json:"can_comment"`
		CanResolveThreads bool     `json:"can_resolve_threads"`
		Resolvable        []string `json:"resolvable_thread_ids"`
		LandBlockedBy     string   `json:"land_blocked_by"`
		CanLGTM           bool     `json:"can_lgtm"`
		CanWithdrawLGTM   bool     `json:"can_withdraw_lgtm"`
		CanHideComments   bool     `json:"can_hide_comments"`
		BlockableAuthors  []string `json:"blockable_authors"`
		BlockedAuthors    []string `json:"blocked_authors"`
	} `json:"capabilities"`
}

// view returns R's aggregate as tok's user sees it.
func (d laneDiscussion) view(t *testing.T, reviewID, tok string) laneView {
	t.Helper()
	res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/reviews/"+reviewID, tok)
	defer res.Body.Close()
	var agg laneView
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatal(err)
	}
	return agg
}

// commentsAs returns R's comments by id as tok's user sees them.
func (d laneDiscussion) commentsAs(t *testing.T, reviewID, tok string) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	for _, c := range d.view(t, reviewID, tok).Comments {
		out[c["comment_id"].(string)] = c
	}
	return out
}

// comments returns R's comments as a signed-out visitor sees them.
func (d laneDiscussion) comments(t *testing.T, reviewID string) map[string]map[string]any {
	t.Helper()
	return d.commentsAs(t, reviewID, "")
}

// A maintainer hides a comment: it is served with no body until unhidden.
// Only someone with write may.
func TestHideComment(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	id := newID(t)
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(id), eveToken); status != http.StatusOK {
		t.Fatalf("comment = %d %s", status, code)
	}
	if status, _ := d.post(t, "/comments/"+id+"/hide?review_id=R2", `{}`, eveToken); status != http.StatusForbidden {
		t.Fatalf("non-member hide = %d; want 403", status)
	}
	if status, code := d.post(t, "/comments/"+id+"/hide?review_id=R2", `{}`, aliceToken); status != http.StatusOK {
		t.Fatalf("owner hide = %d %s", status, code)
	}
	c := d.comments(t, "R2")[id]
	if c["hidden"] != true || c["body"] != "" || c["body_html"] != "" {
		t.Fatalf("hidden comment served to a non-member as %+v", c)
	}
	// Its author still reads what they wrote.
	if c := d.commentsAs(t, "R2", eveToken)[id]; c["hidden"] != true || c["body"] != "a thought" {
		t.Fatalf("hidden comment served to its author as %+v", c)
	}
	// A maintainer still reads it, marked hidden, to show it again.
	if c := d.commentsAs(t, "R2", aliceToken)[id]; c["hidden"] != true || c["body"] != "a thought" {
		t.Fatalf("hidden comment served to a maintainer as %+v", c)
	}
	if status, code := d.post(t, "/comments/"+id+"/unhide?review_id=R2", `{}`, aliceToken); status != http.StatusOK {
		t.Fatalf("unhide = %d %s", status, code)
	}
	if c := d.comments(t, "R2")[id]; c["hidden"] == true || c["body"] != "a thought" {
		t.Fatalf("unhidden comment served as %+v", c)
	}
}

// Blocking a user hides their comments, drops their lanes and refuses
// their discussion; only a repo owner may block, and never someone with
// write. Unblocking shows the comments again.
func TestBlockUser(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	id := newID(t)
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(id), eveToken); status != http.StatusOK {
		t.Fatalf("comment = %d %s", status, code)
	}
	if status, code := d.post(t, "/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, eveToken); status != http.StatusOK {
		t.Fatalf("lgtm = %d %s", status, code)
	}
	if status, _ := d.post(t, "/blocks", `{"user":"alice"}`, eveToken); status != http.StatusForbidden {
		t.Fatalf("non-member block = %d; want 403", status)
	}
	if status, code := d.post(t, "/blocks", `{"user":"alice"}`, aliceToken); status != http.StatusConflict || code != "cannot_block" {
		t.Fatalf("blocking yourself = %d %s; want 409 cannot_block", status, code)
	}
	before := d.view(t, "R2", aliceToken).Capabilities
	if !before.CanHideComments || !slices.Contains(before.BlockableAuthors, d.eve.ULID) || slices.Contains(before.BlockableAuthors, d.alice.ULID) {
		t.Fatalf("owner's moderation capabilities before the block = %+v; want eve blockable", before)
	}
	if eves := d.view(t, "R2", eveToken).Capabilities; eves.CanHideComments || len(eves.BlockableAuthors) > 0 {
		t.Fatalf("non-member's moderation capabilities = %+v; want none", eves)
	}
	sub := d.srv.bus.Subscribe(events.ReviewTopic(repotest.ID("acme", "site"), "R3"))
	defer sub.Close()
	if status, code := d.post(t, "/blocks", `{"user":"eve"}`, aliceToken); status != http.StatusOK {
		t.Fatalf("block = %d %s", status, code)
	}
	// Open pages of eve's lane review refresh: it was abandoned.
	if payload := awaitEvent(t, sub, "review.abandoned"); payload["review_id"] != "R3" {
		t.Errorf("abandoned event = %v", payload)
	}
	after := d.view(t, "R2", aliceToken)
	if !slices.Equal(after.Capabilities.BlockedAuthors, []string{d.eve.ULID}) || len(after.Capabilities.BlockableAuthors) > 0 {
		t.Fatalf("owner's moderation capabilities after the block = %+v; want eve blocked", after.Capabilities)
	}
	for _, l := range after.LGTMs {
		if reviewer, _ := l["reviewer"].(map[string]any); reviewer["ulid"] == d.eve.ULID {
			t.Errorf("a blocked user's LGTM is still served: %+v", l)
		}
	}
	if c := d.view(t, "R2", eveToken).Capabilities; c.CanLGTM || c.CanComment || !c.Blocked {
		t.Errorf("a blocked user's capabilities = %+v; want blocked, no comment or LGTM", c)
	}
	if c := d.comments(t, "R2")[id]; c["hidden"] != true || c["body"] != "" {
		t.Fatalf("a blocked user's comment served as %+v", c)
	}
	rev, err := d.srv.reviews.Review(context.Background(), repoID(&registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"}), "R3")
	if err != nil || rev.Review.Status != store.StatusAbandoned {
		t.Fatalf("eve's lane review R3 after the block = %+v, %v; want abandoned", rev.Review.Status, err)
	}
	if status, code := d.post(t, "/reviews/R2/submit", commentBody(newID(t)), eveToken); status != http.StatusForbidden || code != "blocked" {
		t.Fatalf("comment after the block = %d %s", status, code)
	}
	res := doAuthReq(t, d.ts, "DELETE", "/api/v1/repos/acme/site/blocks/eve", "", aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("unblock = %d", res.StatusCode)
	}
	if c := d.comments(t, "R2")[id]; c["hidden"] == true {
		t.Fatalf("comment still hidden after unblock: %+v", c)
	}
}

// A lane contributor works their own lane through the API as a writer
// works a branch (retitle, abandon, carve, describe, move its ready
// line), and nothing else.
func TestLaneOwnerStackAPI(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	lane := url.PathEscape(refs.LaneStack(d.eve.ULID, "solo").Key())
	cases := []struct {
		name, path, body string
		allowed          bool
	}{
		{"retitle own lane", "/reviews/R3/retitle", `{"new_title":"mine"}`, true},
		{"retitle owner review", "/reviews/R2/retitle", `{"new_title":"theirs"}`, false},
		{"ready own lane", "/reviews/R3/ready", `{"ready":true}`, true},
		{"ready an owner review", "/reviews/R2/ready", `{"ready":true}`, false},
		{"abandon owner review", "/reviews/R1/abandon", `{"reason":"x"}`, false},
		{"carve on an owner branch", "/reviews", `{"branch":"stack","title":"x"}`, false},
		{"carve on someone else's lane", "/reviews", `{"branch":"@01HQABCDEFGHJKMNPQRSTVWXYZ/solo","title":"x"}`, false},
		{"reorder an owner branch", "/reviews/reorder", `{"branch":"stack","order":["R2","R1"]}`, false},
		{"fold owner reviews", "/reviews/merge_adjacent", `{"lower_review_id":"R1","upper_review_id":"R2"}`, false},
		{"describe own lane", "/branches/" + lane + "/description", `{"description":"why"}`, true},
		{"describe an owner branch", "/branches/stack/description", `{"description":"why"}`, false},
		{"commit to an owner branch", "/commits", `{"branch":"stack","base":"main","message":"x","files":[]}`, false},
		// The handlers decode JSON keys without case and the last one wins,
		// so a body naming the stack twice, in two spellings, is refused
		// before the gate could read one and the handler the other.
		{"carve: own lane, then an owner branch in capitals", "/reviews", `{"branch":"` + refs.LaneStack(d.eve.ULID, "solo").Key() + `","BRANCH":"stack","title":"x"}`, false},
		{"reorder: own lane, then an owner branch in capitals", "/reviews/reorder", `{"branch":"` + refs.LaneStack(d.eve.ULID, "solo").Key() + `","Branch":"stack","order":["R2","R1"]}`, false},
		{"fold: own lane review, then owner reviews in capitals", "/reviews/merge_adjacent", `{"lower_review_id":"R3","LOWER_REVIEW_ID":"R1","upper_review_id":"R2"}`, false},
		{"commit: own lane, then an owner branch in capitals", "/commits", `{"branch":"` + refs.LaneStack(d.eve.ULID, "solo").Key() + `","bRANCH":"stack","base":"main","message":"x","files":[]}`, false},
	}
	for _, c := range cases {
		status, code := d.post(t, c.path, c.body, eveToken)
		if c.allowed && (status == http.StatusForbidden || status == http.StatusUnauthorized) {
			t.Errorf("%s: %d %s; want admitted", c.name, status, code)
		}
		if !c.allowed && (status != http.StatusForbidden || code != "lane_only") && (status != http.StatusBadRequest || code != "bad_request") {
			t.Errorf("%s: %d %s; want 403 lane_only or 400", c.name, status, code)
		}
	}
	if status, code := d.post(t, "/reviews/R3/abandon", `{"reason":"done"}`, eveToken); status != http.StatusOK {
		t.Errorf("abandon own lane review = %d %s; want 200", status, code)
	}
}

// GET /lanes lists a repo's lanes with their owners, for a maintainer's
// fetch on demand (gs checkout @eve/solo) and for agents; ?owner= narrows
// it to one contributor.
func TestLanesAPI(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	lane := refs.LaneStack(d.eve.ULID, "solo")
	if out, err := exec.Command("git", "--git-dir", d.fx.Bare, "update-ref", lane.TipRef(), d.fx.Commits["c4"]).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	for _, q := range []string{"", "?owner=eve"} {
		res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/lanes"+q, "")
		var body struct {
			Lanes []struct {
				Key, Name, Branch string
				TipSHA            string `json:"tip_sha"`
				Owner             struct{ Handle string }
			} `json:"lanes"`
		}
		_ = json.NewDecoder(res.Body).Decode(&body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK || len(body.Lanes) != 1 {
			t.Fatalf("lanes%s = %d %+v", q, res.StatusCode, body)
		}
		l := body.Lanes[0]
		if l.Key != lane.Key() || l.Name != "@eve/solo" || l.Branch != "solo" || l.TipSHA != d.fx.Commits["c4"] || l.Owner.Handle != "eve" {
			t.Errorf("lane = %+v", l)
		}
	}
	res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/lanes?owner=alice", "")
	var body struct{ Lanes []any }
	_ = json.NewDecoder(res.Body).Decode(&body)
	res.Body.Close()
	if len(body.Lanes) != 0 {
		t.Errorf("alice's lanes = %+v; want none", body.Lanes)
	}
}

// Deleting an account deletes its lanes.
func TestAccountDeleteDropsLanes(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	lane := refs.LaneStack(d.eve.ULID, "solo")
	if out, err := exec.Command("git", "--git-dir", d.fx.Bare, "update-ref", lane.TipRef(), d.fx.Commits["c4"]).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	dropped := d.srv.dropUserLanes(context.Background(), d.eve.ULID, "deleted")
	if len(dropped) != 1 || dropped[0] != "acme/site:"+lane.Key() {
		t.Fatalf("dropped = %v", dropped)
	}
	if out, _ := exec.Command("git", "--git-dir", d.fx.Bare, "for-each-ref", lane.TipRef()).CombinedOutput(); len(out) != 0 {
		t.Errorf("lane still there: %s", out)
	}
	rev, err := d.srv.reviews.Review(context.Background(), repoID(&registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"}), "R3")
	if err != nil || rev.Review.Status != store.StatusAbandoned {
		t.Errorf("R3 = %v, %v; want abandoned", rev.Review.Status, err)
	}
}

// Behind the route gate, the git side refuses a contributor's stack
// operation on any stack but their own lane, so a route that let one
// through still writes nothing.
func TestStackOpsRefuseAnotherStack(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	ctx := context.Background()
	repo := repoID(&registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"})
	_, err := d.srv.gitStacks().FoldReviews(ctx, gitserver.FoldRequest{Repo: repo, Lower: "R1", Upper: "R2", ActorULID: d.eve.ULID})
	var se *gitserver.StackError
	if !errors.As(err, &se) || se.Code != "lane_only" {
		t.Fatalf("a contributor's fold of owner reviews = %v; want lane_only", err)
	}
	if _, err := d.srv.gitStacks().ReorderStack(ctx, gitserver.ReorderRequest{Repo: repo, Branch: "stack", Order: []string{"R2", "R1"}, ActorULID: d.eve.ULID}); !errors.As(err, &se) || se.Code != "lane_only" {
		t.Fatalf("a contributor's reorder of an owner branch = %v; want lane_only", err)
	}
}

// A public repo going private drops its contributors' lanes, which a
// private repo cannot have: the flip asks for drop_lanes when there are
// any, and says how many went.
func TestPrivateFlipDropsLanes(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	lane := refs.LaneStack(d.eve.ULID, "solo")
	if out, err := exec.Command("git", "--git-dir", d.fx.Bare, "update-ref", lane.TipRef(), d.fx.Commits["c4"]).CombinedOutput(); err != nil {
		t.Fatalf("update-ref: %v\n%s", err, out)
	}
	flip := func(body string) (int, map[string]any) {
		t.Helper()
		res := doAuthReq(t, d.ts, "PATCH", "/api/v1/repos/acme/site", body, aliceToken)
		defer res.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	if status, out := flip(`{"visibility":"private"}`); status != http.StatusConflict || !strings.Contains(fmt.Sprint(out), "lanes_open") {
		t.Fatalf("private flip with a lane, unconfirmed = %d %v; want 409 lanes_open", status, out)
	}
	status, out := flip(`{"visibility":"private","drop_lanes":true}`)
	if status != http.StatusOK || out["lanes_dropped"] != float64(1) || out["visibility"] != "private" {
		t.Fatalf("private flip confirmed = %d %v; want private, 1 lane dropped", status, out)
	}
	rev, err := d.srv.reviews.Review(context.Background(), repoID(&registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"}), "R3")
	if err != nil || rev.Review.Status != store.StatusAbandoned {
		t.Fatalf("eve's lane review R3 after the flip = %v, %v; want abandoned", rev.Review.Status, err)
	}
	if out, _ := exec.Command("git", "--git-dir", d.fx.Bare, "for-each-ref", "refs/lanes/").Output(); len(out) != 0 {
		t.Fatalf("lane refs after the flip: %s", out)
	}
}

// A lane the flip's count could not see (here an open lane review whose
// refs are gone) is dropped all the same: the flip drops every lane after
// the repo is private, not the ones it listed before.
func TestPrivateFlipDropsUnlistedLanes(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	res := doAuthReq(t, d.ts, "PATCH", "/api/v1/repos/acme/site", `{"visibility":"private"}`, aliceToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("private flip with no lane refs = %d; want 200 without a confirmation", res.StatusCode)
	}
	rev, err := d.srv.reviews.Review(context.Background(), repoID(&registry.Repo{ID: repotest.ID("acme", "site"), Namespace: "acme", Name: "site"}), "R3")
	if err != nil || rev.Review.Status != store.StatusAbandoned {
		t.Fatalf("eve's lane review R3 after the flip = %v, %v; want abandoned", rev.Review.Status, err)
	}
}

// A lane has no branch page, so its stack links to a review page.
func TestLaneStackURL(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/reviews/R3", aliceToken)
	defer res.Body.Close()
	var agg struct {
		Stack struct{ URL string } `json:"stack"`
	}
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(agg.Stack.URL, "/acme/site/reviews/R3") {
		t.Fatalf("lane stack URL = %q; want R3's review page", agg.Stack.URL)
	}
}

// An LGTM's answer says whether the landing policy counts it, so a
// non-member's gs review approve can say it does not and why.
func TestSubmitLGTMSaysWhetherItCounts(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	lgtm := func(tok string) (int, map[string]any) {
		res := doAuthPOST(t, d.ts, "/api/v1/repos/acme/site/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, tok)
		defer res.Body.Close()
		var out struct {
			LGTM map[string]any `json:"lgtm"`
		}
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, out.LGTM
	}
	if status, got := lgtm(eveToken); status != http.StatusOK || got["counts"] != false || got["reason"] != "no_write" {
		t.Errorf("non-member LGTM = %d %v; want counts false, reason no_write", status, got)
	}
	if status, got := lgtm(aliceToken); status != http.StatusOK || got["counts"] != true || got["reason"] != nil {
		t.Errorf("owner LGTM = %d %v; want counts true, no reason", status, got)
	}
	if res := doAuthPOST(t, d.ts, "/api/v1/repos/acme/site/reviews/R2/submit", commentBody("01HY0000000000000000000C77"), aliceToken); res.StatusCode != http.StatusOK {
		t.Fatalf("comment = %d", res.StatusCode)
	} else {
		var out map[string]any
		_ = json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		if _, ok := out["lgtm"]; ok {
			t.Errorf("a submit with no LGTM answers lgtm %v; want none", out["lgtm"])
		}
	}
}
