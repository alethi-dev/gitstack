package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// activityServer is alice/demo with alice as owner, bob and eve as
// writers, and reviews seeded through seed.
type activityServer struct {
	t     *testing.T
	ts    *httptest.Server
	srv   *Server
	alice users.User
	bob   users.User
	eve   users.User
	base  string
}

func newActivityServer(t *testing.T) *activityServer {
	t.Helper()
	alice, bob, eve := aliceUser(), bobUser(), eveUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob, eve})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	mustAddRepoWriter(t, srv, "alice", "demo", eve.ULID)
	return &activityServer{t: t, ts: ts, srv: srv, alice: alice, bob: bob, eve: eve}
}

// seed stores an open review by author, created at minute min of
// 2026-05-01, with reviewers as typed.
func (a *activityServer) seed(id, author string, min int, reviewers ...string) {
	a.t.Helper()
	bare := registeredBare(a.t, a.srv, "alice", "demo")
	if a.base == "" {
		a.base = commitFile(a.t, bare, "", "base.txt", "base\n")
		mustUpdateRef(a.t, bare, "refs/heads/main", a.base)
	}
	tip := commitFile(a.t, bare, a.base, id+".txt", id+"\n")
	r := listReview(id, "b-"+id, author, min)
	r.Repo = "alice/demo"
	r.ReviewerULIDs = reviewers
	ps := &r.Patchsets[0]
	ps.BaseSHA, ps.TipSHA, ps.CommitSHAs = a.base, tip, []string{tip}
	ps.BaseTreeSHA, ps.TipTreeSHA = mustRevParse(a.t, bare, a.base+"^{tree}"), mustRevParse(a.t, bare, tip+"^{tree}")
	mustUpdateRef(a.t, bare, "refs/heads/"+r.BranchName, tip)
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		a.t.Fatal(err)
	}
}

// post runs one mutation as token and decodes its aggregate.
func (a *activityServer) post(path, body, token string) map[string]any {
	a.t.Helper()
	res := doAuthPOST(a.t, a.ts, "/api/v1/repos/alice/demo"+path, body, token)
	return a.decode(res, "POST "+path)
}

func (a *activityServer) decode(res *http.Response, what string) map[string]any {
	a.t.Helper()
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		a.t.Fatalf("%s: %d %s", what, res.StatusCode, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		a.t.Fatalf("%s: %v", what, err)
	}
	return out
}

// rows GETs the list with q as alice, by review id.
func (a *activityServer) rows(q string) (map[string]map[string]any, []string, string) {
	a.t.Helper()
	body := a.decode(doAuthGET(a.t, a.ts, "/api/v1/repos/alice/demo/reviews"+q, aliceToken), "GET reviews"+q)
	out := map[string]map[string]any{}
	var order []string
	list, _ := body["reviews"].([]any)
	for _, r := range list {
		row := r.(map[string]any)
		id := row["review_id"].(string)
		out[id] = row
		order = append(order, id)
	}
	next, _ := body["next_cursor"].(string)
	return out, order, next
}

// comment opens a review-wide thread on id as token and returns its id.
func (a *activityServer) comment(id, body, token string) string {
	a.t.Helper()
	agg := a.post("/reviews/"+id+"/submit",
		`{"ops":[{"op":"comment_created","body":"`+body+`","anchor":{"kind":"review"}}]}`, token)
	comments, _ := agg["comments"].([]any)
	for _, c := range comments {
		m := c.(map[string]any)
		if m["body"] == body {
			return m["comment_id"].(string)
		}
	}
	a.t.Fatalf("comment %q missing from %s's aggregate", body, id)
	return ""
}

// TestReviewsActivityAt: activity_at moves on a comment, an approval and
// a title edit, which updated_at does not count, and the list and the
// detail agree.
func TestReviewsActivityAt(t *testing.T) {
	t.Parallel()
	a := newActivityServer(t)
	for i, id := range []string{"R1", "R2", "R3", "R4"} {
		a.seed(id, a.alice.ULID, i+1)
	}
	before, _, _ := a.rows("")
	for id, row := range before {
		if row["activity_at"] != row["updated_at"] {
			t.Errorf("%s untouched: activity_at %v, updated_at %v; want equal", id, row["activity_at"], row["updated_at"])
		}
	}

	a.comment("R1", "a comment", bobToken)
	a.post("/reviews/R2/submit", `{"verdict":"lgtm","ops":[]}`, bobToken)
	a.post("/reviews/R3/retitle", `{"new_title":"renamed"}`, aliceToken)

	after, _, _ := a.rows("")
	for _, id := range []string{"R1", "R2", "R3"} {
		row := after[id]
		if row["updated_at"] != before[id]["updated_at"] {
			t.Errorf("%s: updated_at moved %v -> %v", id, before[id]["updated_at"], row["updated_at"])
		}
		if !(row["activity_at"].(string) > before[id]["activity_at"].(string)) {
			t.Errorf("%s: activity_at %v did not move past %v", id, row["activity_at"], before[id]["activity_at"])
		}
		detail := a.decode(doAuthGET(t, a.ts, "/api/v1/repos/alice/demo/reviews/"+id, aliceToken), "GET "+id)
		if detail["activity_at"] != row["activity_at"] {
			t.Errorf("%s: detail activity_at %v, list %v", id, detail["activity_at"], row["activity_at"])
		}
	}
	if after["R4"]["activity_at"] != before["R4"]["activity_at"] {
		t.Errorf("R4 untouched, yet activity_at moved %v -> %v", before["R4"]["activity_at"], after["R4"]["activity_at"])
	}

	// A later op never moves it back, and withdrawing counts as activity.
	a.post("/lgtms/withdraw", `{"review_id":"R2"}`, bobToken)
	again, _, _ := a.rows("?limit=10")
	for id, row := range again {
		if row["activity_at"].(string) < after[id]["activity_at"].(string) {
			t.Errorf("%s: activity_at went back %v -> %v", id, after[id]["activity_at"], row["activity_at"])
		}
	}
}

// TestReviewsListSortActivity: sort=activity pages by activity_at, newest
// first, ties by number, and its cursors belong to its own walk.
func TestReviewsListSortActivity(t *testing.T) {
	t.Parallel()
	a := newActivityServer(t)
	for i, id := range []string{"R1", "R2", "R3", "R4"} {
		a.seed(id, a.alice.ULID, i+1)
	}
	a.comment("R1", "bump", bobToken)
	a.post("/reviews/R2/retitle", `{"new_title":"renamed"}`, aliceToken)

	_, byUpdate, _ := a.rows("?limit=10")
	if got := strings.Join(byUpdate, ","); got != "R4,R3,R2,R1" {
		t.Errorf("default order = %s, want R4,R3,R2,R1 (updated_at)", got)
	}
	_, first, next := a.rows("?sort=activity&limit=2")
	if got := strings.Join(first, ","); got != "R2,R1" || next == "" {
		t.Fatalf("sort=activity first page = %s (next %q), want R2,R1 and a cursor", got, next)
	}
	_, second, last := a.rows("?sort=activity&limit=2&cursor=" + url.QueryEscape(next))
	if got := strings.Join(second, ","); got != "R4,R3" || last != "" {
		t.Errorf("sort=activity second page = %s (next %q), want R4,R3 and no cursor", got, last)
	}
	// sort alone pages, at the default page size.
	if _, all, _ := a.rows("?sort=activity"); strings.Join(all, ",") != "R2,R1,R4,R3" {
		t.Errorf("sort=activity unpaged = %v, want all four by activity", all)
	}
	if _, upd, _ := a.rows("?sort=updated"); strings.Join(upd, ",") != "R4,R3,R2,R1" {
		t.Errorf("sort=updated = %v", upd)
	}

	// A cursor does not cross orders, either way.
	_, _, updNext := a.rows("?limit=2")
	for name, q := range map[string]string{
		"activity cursor, default order": "?limit=2&cursor=" + url.QueryEscape(next),
		"default cursor, activity order": "?sort=activity&limit=2&cursor=" + url.QueryEscape(updNext),
	} {
		res := doAuthGET(t, a.ts, "/api/v1/repos/alice/demo/reviews"+q, aliceToken)
		body := readJSON(t, res)
		if res.StatusCode != 400 || body["error"].(map[string]any)["code"] != "invalid_cursor" {
			t.Errorf("%s: %d %v, want 400 invalid_cursor", name, res.StatusCode, body)
		}
	}
	res := doAuthGET(t, a.ts, "/api/v1/repos/alice/demo/reviews?sort=newest", aliceToken)
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Errorf("sort=newest: %d, want 400", res.StatusCode)
	}
}

// TestReviewsListInvolves: involves lists the reviews a user wrote, was
// asked to review, commented or replied on, or approved, and no others;
// it combines with status and pages.
func TestReviewsListInvolves(t *testing.T) {
	t.Parallel()
	a := newActivityServer(t)
	alice, bob, eve := a.alice.ULID, a.bob.ULID, a.eve.ULID
	a.seed("R1", alice, 1)    // alice wrote it
	a.seed("R2", eve, 2, bob) // bob is asked to review
	a.seed("R3", eve, 3)      // bob comments
	a.seed("R4", eve, 4)      // bob approves
	a.seed("R5", eve, 5)      // alice opens a thread, bob replies
	a.seed("R6", eve, 6)      // eve comments, bob only resolves
	a.seed("R7", eve, 7)      // untouched
	a.seed("R8", eve, 8, bob) // bob is asked to review (by ULID)
	a.comment("R3", "from bob", bobToken)
	a.post("/reviews/R4/submit", `{"verdict":"lgtm","ops":[]}`, bobToken)
	root := a.comment("R5", "from alice", aliceToken)
	a.post("/threads/"+root+"/reply?review_id=R5", `{"body":"bob replies"}`, bobToken)
	// The API lets only the thread's or the change's author resolve, so
	// bob's resolve is written to the op log directly.
	eves := a.comment("R6", "from eve", eveToken)
	now := time.Now()
	resolve, _, err := ops.ApplyServerOverrides([]byte(`{"op":"thread_resolved","thread_id":"`+eves+`"}`),
		ops.OverrideArgs{AuthorULID: bob, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := a.srv.repos.Get(context.Background(), "alice", "demo")
	if _, err := a.srv.reviewWrites.AppendOps(context.Background(), gitserver.AppendOpsRequest{
		Repo: rec.RepoID(), ReviewID: "R6", ActorULID: bob, Ops: []json.RawMessage{resolve}, At: now, Message: "resolve",
	}); err != nil {
		t.Fatal(err)
	}

	// R8 lands, for the status filter.
	bare := registeredBare(t, a.srv, "alice", "demo")
	r8, version, err := storetest.LoadReview(context.Background(), bare, "R8")
	if err != nil {
		t.Fatal(err)
	}
	r8.Status, r8.LandedAt = store.StatusLanded, "2026-05-02T00:00:00Z"
	if _, err := storetest.SaveReview(context.Background(), bare, r8, version); err != nil {
		t.Fatal(err)
	}

	for q, want := range map[string]string{
		"?involves=bob":                                     "R2,R3,R4,R5,R8",
		"?involves=" + bob:                                  "R2,R3,R4,R5,R8",
		"?involves=alice":                                   "R1,R5",
		"?involves=" + alice:                                "R1,R5",
		"?involves=eve":                                     "R2,R3,R4,R5,R6,R7,R8",
		"?involves=nobody":                                  "",
		"?involves=bob&status=open":                         "R2,R3,R4,R5",
		"?involves=bob&status=landed":                       "R8",
		"?involves=bob&author=alice":                        "",
		"?involves=alice&author=eve":                        "R5",
		"?involves=bob&reviewer=bob":                        "R2,R8",
		"?involves=bob&sort=activity":                       "R2,R3,R4,R5,R8",
		"?involves=bob&status=open&fields=summary&limit=10": "R2,R3,R4,R5",
	} {
		_, ids, _ := a.rows(q)
		if got := strings.Join(sortedIDs(ids), ","); got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}

	// Paging: a walk of involves=bob lists each of its reviews once, in
	// the paged order, and its cursor is refused without the filter.
	var walk []string
	_, ids, next := a.rows("?involves=bob&sort=activity&limit=2")
	walk = append(walk, ids...)
	first := next
	for pages := 0; next != ""; pages++ {
		if pages > 5 {
			t.Fatal("walk does not end")
		}
		_, ids, next = a.rows("?involves=bob&sort=activity&limit=2&cursor=" + url.QueryEscape(next))
		walk = append(walk, ids...)
	}
	if got := strings.Join(sortedIDs(walk), ","); got != "R2,R3,R4,R5,R8" || len(walk) != 5 {
		t.Errorf("involves=bob walk = %v, want R2,R3,R4,R5,R8 once each", walk)
	}
	// The ops are newer than every record: bob's three reviews with ops (R3, R4, R5) lead.
	if got := strings.Join(sortedIDs(walk[:3]), ","); got != "R3,R4,R5" {
		t.Errorf("involves=bob walk = %v, want the reviews with ops first", walk)
	}
	res := doAuthGET(t, a.ts, "/api/v1/repos/alice/demo/reviews?sort=activity&limit=2&cursor="+url.QueryEscape(first), aliceToken)
	body := readJSON(t, res)
	if res.StatusCode != 400 || body["error"].(map[string]any)["code"] != "invalid_cursor" {
		t.Errorf("involves cursor without involves: %d %v, want 400 invalid_cursor", res.StatusCode, body)
	}
}
