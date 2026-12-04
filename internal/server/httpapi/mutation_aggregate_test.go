package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// testerULID returns the seeded "tester" user's ULID.
func testerULID(t *testing.T, srv *Server) string {
	t.Helper()
	u, ok := srv.users.ByHandle(context.Background(), "tester")
	if !ok {
		t.Fatal("seed: tester user missing")
	}
	return u.ULID
}

// seedOpenReview seeds an open review owned by the tester user. Returns the
// bare repo path.
func seedOpenReview(t *testing.T, srv *Server, ns, name, reviewID string) string {
	t.Helper()
	bare := registeredBare(t, srv, ns, name)
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: reviewID, Repo: ns + "/" + name,
		BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen,
		DefaultMergeKind: "squash",
		CreatedAt:        "2026-05-22T10:00:00Z",
		AuthorULID:       testerULID(t, srv),
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial",
			TipSHA: fakeSHA("aa"), TipTreeSHA: fakeSHA("tt"),
			BaseSHA: fakeSHA("bb"), BaseTreeSHA: fakeSHA("bt"),
			CommitSHAs:   []string{fakeSHA("aa")},
			BranchPushID: "P1",
			CreatedAt:    "2026-05-22T10:01:00Z",
			PushedByULID: testerULID(t, srv),
		}},
	}, ""); err != nil {
		t.Fatal(err)
	}
	return bare
}

// submitCommentAndReturnID drives /submit to create one comment on R1 and
// returns the new comment's ULID.
func submitCommentAndReturnID(t *testing.T, tsURL string) string {
	t.Helper()
	res := authedPost(t, tsURL+"/api/v1/repos/tester/demo/reviews/R1/submit",
		`{"ops":[{"op":"comment_created","body":"hi","anchor":{"kind":"change"}}]}`)
	if res.StatusCode != 200 {
		t.Fatalf("submit create status %d", res.StatusCode)
	}
	var agg aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatal(err)
	}
	if len(agg.Comments) == 0 {
		t.Fatal("submit did not return a comment")
	}
	return agg.Comments[0].CommentID
}

func authedPostToken(t *testing.T, url, body, token string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestReviewsSubmitRejectsUnknownFields(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/submit",
		`{"unknown_field":["01HV0000000000000000000001"]}`)
	if res.StatusCode != 400 {
		t.Fatalf("status %d, want 400", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "unknown field") {
		t.Fatalf("body %s, want unknown field error", body)
	}
}

func TestReadCollaboratorCanCommentButCannotLGTM(t *testing.T) {
	t.Parallel()
	owner := aliceUser()
	reader := bobUser()
	ts, srv := newServerWithUsers(t, []users.User{owner, reader})
	mustCreateRepo(t, srv, owner.Handle, "demo")
	mustSeedGrants(t, srv, owner.Handle, "demo", "readers = [\""+reader.ULID+"\"]\n")
	seedReview(t, srv.cfg.RepoRoot, owner.Handle, "demo", &store.Review{
		ReviewID: "R1", Repo: owner.Handle + "/demo",
		BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen,
		DefaultMergeKind: "squash",
		CreatedAt:        "2026-05-22T10:00:00Z",
		AuthorULID:       owner.ULID,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial",
			TipSHA: fakeSHA("aa"), TipTreeSHA: fakeSHA("tt"),
			BaseSHA: fakeSHA("bb"), BaseTreeSHA: fakeSHA("bt"),
			CommitSHAs:   []string{fakeSHA("aa")},
			BranchPushID: "P1",
			CreatedAt:    "2026-05-22T10:01:00Z",
			PushedByULID: owner.ULID,
		}},
	})

	comment := authedPostToken(t, ts.URL+"/api/v1/repos/"+owner.Handle+"/demo/reviews/R1/submit",
		`{"ops":[{"op":"comment_created","body":"read collab comment","anchor":{"kind":"change"}}]}`, bobToken)
	if comment.StatusCode != http.StatusOK {
		t.Fatalf("comment status %d", comment.StatusCode)
	}
	var body aggregate.Aggregate
	if err := json.NewDecoder(comment.Body).Decode(&body); err != nil {
		t.Fatalf("decode comment aggregate: %v", err)
	}
	if len(body.Comments) != 1 {
		t.Fatalf("comments = %d; want 1", len(body.Comments))
	}
	rootID := body.Comments[0].CommentID

	reply := authedPostToken(t, ts.URL+"/api/v1/repos/"+owner.Handle+"/demo/threads/"+rootID+"/reply?review_id=R1",
		`{"body":"read collab reply"}`, bobToken)
	if reply.StatusCode != http.StatusOK {
		t.Fatalf("reply status %d", reply.StatusCode)
	}

	lgtm := authedPostToken(t, ts.URL+"/api/v1/repos/"+owner.Handle+"/demo/reviews/R1/submit",
		`{"verdict":"lgtm"}`, bobToken)
	if lgtm.StatusCode != http.StatusForbidden {
		t.Fatalf("lgtm status %d; want 403", lgtm.StatusCode)
	}
}

func TestReviewsAbandonReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/abandon", `{"reason":"wip"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var body aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Status != store.StatusAbandoned {
		t.Errorf("Status = %q; want abandoned", body.Status)
	}
	if body.AbandonedReason != "wip" {
		t.Errorf("AbandonedReason = %q; want wip", body.AbandonedReason)
	}
}

func TestReviewsSubmitReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")

	payload := `{"ops":[{"op":"comment_created","body":"hi","anchor":{"kind":"change"}}]}`
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/submit", payload)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var body aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.ReviewID != "R1" {
		t.Errorf("ReviewID = %q; want R1", body.ReviewID)
	}
	if len(body.Comments) == 0 {
		t.Fatal("comments empty; want the new comment in aggregate")
	}
	if body.Comments[0].BodyHTML == "" {
		t.Errorf("BodyHTML empty for comment %q (raw body=%q)",
			body.Comments[0].CommentID, body.Comments[0].Body)
	}
}

func TestCommentEditReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")
	cid := submitCommentAndReturnID(t, ts.URL)

	body := `{"body":"edited **body**","review_id":"R1"}`
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/comments/"+cid+"/edit?review_id=R1", body)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var agg aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var found bool
	for _, c := range agg.Comments {
		if c.CommentID == cid && c.Body == "edited **body**" {
			found = true
			if !strings.Contains(c.BodyHTML, "<strong>body</strong>") {
				t.Errorf("BodyHTML did not render edited markdown: %q", c.BodyHTML)
			}
		}
	}
	if !found {
		t.Errorf("edited comment not found in aggregate (cid=%s)", cid)
	}
}

func TestCommentDeleteReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")
	cid := submitCommentAndReturnID(t, ts.URL)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/comments/"+cid+"/delete?review_id=R1", `{"review_id":"R1"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var agg aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, c := range agg.Comments {
		if c.CommentID == cid && c.Body != "" {
			t.Errorf("comment %s still has body after delete: %+v", cid, c)
		}
	}
}

func TestThreadResolveReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")
	cid := submitCommentAndReturnID(t, ts.URL)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/threads/"+cid+"/resolve?review_id=R1", `{"review_id":"R1"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var agg aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var found bool
	for _, c := range agg.Comments {
		if c.CommentID == cid {
			found = true
			if !c.Thread.Resolved {
				t.Errorf("thread on %s not Resolved=true", cid)
			}
		}
	}
	if !found {
		t.Errorf("comment %s missing from aggregate", cid)
	}
}

func TestThreadUnresolveReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")
	cid := submitCommentAndReturnID(t, ts.URL)
	authedPost(t, ts.URL+"/api/v1/repos/tester/demo/threads/"+cid+"/resolve?review_id=R1", `{"review_id":"R1"}`)

	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/threads/"+cid+"/unresolve?review_id=R1", `{"review_id":"R1"}`)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var agg aggregate.Aggregate
	json.NewDecoder(res.Body).Decode(&agg)
	for _, c := range agg.Comments {
		if c.CommentID == cid && c.Thread.Resolved {
			t.Errorf("thread on %s still Resolved=true after unresolve", cid)
		}
	}
}

func TestThreadReplyReturnsAggregateAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	seedOpenReview(t, srv, "tester", "demo", "R1")
	rootID := submitCommentAndReturnID(t, ts.URL)

	body := `{"body":"reply **text**","review_id":"R1"}`
	res := authedPost(t, ts.URL+"/api/v1/repos/tester/demo/threads/"+rootID+"/reply?review_id=R1", body)
	if res.StatusCode != 200 {
		t.Fatalf("status %d", res.StatusCode)
	}
	if etag := res.Header.Get("ETag"); etag == "" {
		t.Error("missing ETag")
	}
	var agg aggregate.Aggregate
	if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var replyFound bool
	for _, c := range agg.Comments {
		if c.ParentID == rootID && c.Body == "reply **text**" {
			replyFound = true
			if !strings.Contains(c.BodyHTML, "<strong>text</strong>") {
				t.Errorf("reply BodyHTML did not render: %q", c.BodyHTML)
			}
		}
	}
	if !replyFound {
		t.Error("reply not found in aggregate")
	}
}

// TestMutationETagMatchesSubsequentGet locks the conditional-GET guarantee
// the review page relies on: the ETag a mutation returns must equal the one
// GET /reviews/{id} returns next, so the SSE-triggered re-fetch that follows
// every mutation answers 304 instead of resending the aggregate.
func TestMutationETagMatchesSubsequentGet(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	bare := registeredBare(t, srv, "alice", "demo")
	base := commitFile(t, bare, "", "base.txt", "base\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "a.txt", "a\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = alice.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}

	const api = "/api/v1/repos/alice/demo"
	// post runs one mutation and returns its response ETag.
	post := func(t *testing.T, path, body, token string) (string, aggregate.Aggregate) {
		t.Helper()
		res := doAuthPOST(t, ts, api+path, body, token)
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			raw, _ := io.ReadAll(res.Body)
			t.Fatalf("POST %s: status %d; body %s", path, res.StatusCode, raw)
		}
		var agg aggregate.Aggregate
		if err := json.NewDecoder(res.Body).Decode(&agg); err != nil {
			t.Fatalf("POST %s: decode: %v", path, err)
		}
		return res.Header.Get("ETag"), agg
	}
	comment := func(t *testing.T, body string) (string, aggregate.Aggregate) {
		return post(t, "/reviews/R1/submit",
			`{"ops":[{"op":"comment_created","body":"`+body+`","anchor":{"kind":"review"}}]}`, aliceToken)
	}

	// The ETag names its viewer, so each mutation is compared with the
	// mutating caller's own GET.
	cases := []struct {
		name  string
		token string
		do    func(t *testing.T) string // runs the mutation, returns its ETag
	}{
		{"comment_create_via_submit", aliceToken, func(t *testing.T) string {
			etag, _ := comment(t, "etag-test")
			return etag
		}},
		{"thread_resolve", aliceToken, func(t *testing.T) string {
			_, agg := comment(t, "to-resolve")
			var cid string
			for _, c := range agg.Comments {
				if c.Body == "to-resolve" {
					cid = c.CommentID
				}
			}
			if cid == "" {
				t.Fatal("new comment missing from the submit aggregate")
			}
			etag, _ := post(t, "/threads/"+cid+"/resolve?review_id=R1", `{}`, aliceToken)
			return etag
		}},
		{"lgtm_withdraw", bobToken, func(t *testing.T) string {
			post(t, "/reviews/R1/submit", `{"verdict":"lgtm","ops":[]}`, bobToken)
			etag, _ := post(t, "/lgtms/withdraw", `{"review_id":"R1"}`, bobToken)
			return etag
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mutETag := tc.do(t)
			if mutETag == "" {
				t.Fatal("mutation returned no ETag")
			}
			res := doAuthGET(t, ts, api+"/reviews/R1", tc.token)
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("GET status %d", res.StatusCode)
			}
			if got := res.Header.Get("ETag"); got != mutETag {
				t.Errorf("ETag mismatch: mutation=%q subsequent GET=%q", mutETag, got)
			}
		})
	}
}
