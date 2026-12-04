package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// listPage is one page of the review list as a client reads it.
type listPage struct {
	Reviews []struct {
		ReviewID  string `json:"review_id"`
		Status    string `json:"status"`
		UpdatedAt string `json:"updated_at"`
		StackSize int    `json:"stack_size"`
		Stack     *struct {
			ID, Branch, Base, URL string
		} `json:"stack"`
		Patchsets []map[string]any `json:"patchsets"`
	} `json:"reviews"`
	NextCursor string `json:"next_cursor"`
}

func (p listPage) ids() []string {
	var out []string
	for _, r := range p.Reviews {
		out = append(out, r.ReviewID)
	}
	return out
}

// getList GETs the tester/demo review list with query q and decodes a 200.
func getList(t *testing.T, base, q string) (listPage, *http.Response) {
	t.Helper()
	res := authedGet(t, base+"/api/v1/repos/tester/demo/reviews"+q)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("GET reviews%s = %d: %s", q, res.StatusCode, body)
	}
	var p listPage
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return p, res
}

func listSHA(n int) string { return fmt.Sprintf("%040x", n) }

// listReview is an open review on branch, created at minute min of
// 2026-05-01, with one patchset.
func listReview(id, branch, author string, min int) *store.Review {
	at := time.Date(2026, 5, 1, 0, min, 0, 0, time.UTC).Format(time.RFC3339)
	n := reviewNumber(id)
	return &store.Review{
		ReviewID: id, Repo: "tester/demo", BranchName: branch, BaseBranch: "main",
		PositionInStack: 1, AuthorULID: author, Title: "review " + id,
		Status: store.StatusOpen, CreatedAt: at, DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: "initial", TipSHA: listSHA(n), TipTreeSHA: listSHA(1000 + n),
			BaseSHA: listSHA(2000 + n), BaseTreeSHA: listSHA(3000 + n),
			CommitSHAs: []string{listSHA(n)}, BranchPushID: "p", CreatedAt: at, PushedByULID: author,
		}},
	}
}

// touchReview gives a stored review a new patchset dated at.
func touchReview(t *testing.T, bare, id string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	rev, version, err := storetest.LoadReview(ctx, bare, id)
	if err != nil {
		t.Fatal(err)
	}
	ps := rev.Patchsets[len(rev.Patchsets)-1]
	ps.Num++
	ps.Kind = "revised"
	ps.TipSHA = listSHA(9000 + ps.Num + reviewNumber(id)*10)
	ps.CommitSHAs = []string{ps.TipSHA}
	ps.CreatedAt = at.UTC().Format(time.RFC3339)
	rev.Patchsets = append(rev.Patchsets, ps)
	if _, err := storetest.SaveReview(ctx, bare, rev, version); err != nil {
		t.Fatal(err)
	}
}

// TestReviewsListUnpagedUnchanged: a request without limit or cursor
// answers in the shape it always had (every review by number, full
// patchset history), with only the new row fields added.
func TestReviewsListUnpagedUnchanged(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec := fx.Rec
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"", "?status=open", "?branch=stack", "?author=" + reviewfixture.Writer} {
		res := authedGet(t, ts.URL+"/api/v1/repos/acme/site/reviews"+q)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s: %d %s", q, res.StatusCode, body)
		}
		var got map[string][]map[string]any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 {
			t.Errorf("%s: top-level keys %v, want only reviews", q, got)
		}
		for _, row := range got["reviews"] {
			for _, k := range []string{"updated_at", "activity_at", "stack_size", "stack", "additions", "deletions", "changed_files"} {
				if _, ok := row[k]; !ok {
					t.Errorf("%s: row %v has no %s", q, row["review_id"], k)
				}
				delete(row, k)
			}
		}

		// The old handler: the store's filter, every row as toAPIReview.
		v, _ := url.ParseQuery(strings.TrimPrefix(q, "?"))
		recs, err := srv.reviews.ListReviews(context.Background(), rec.RepoID(), store.Filter{
			Repo: rec.QualifiedName(), Branch: v.Get("branch"), AuthorULID: v.Get("author"), Status: v.Get("status"),
		})
		if err != nil {
			t.Fatal(err)
		}
		legacy := make([]apiReview, len(recs))
		for i := range recs {
			legacy[i] = srv.toAPIReview(context.Background(), &recs[i].Review)
		}
		var want map[string][]map[string]any
		b, _ := json.Marshal(map[string]any{"reviews": legacy})
		_ = json.Unmarshal(b, &want)
		gotB, _ := json.Marshal(got)
		wantB, _ := json.Marshal(want)
		if !bytes.Equal(gotB, wantB) {
			t.Errorf("%s: unpaged list changed beyond the new fields:\ngot  %s\nwant %s", q, gotB, wantB)
		}
	}
}

// TestReviewsListPagingKeyset walks the paged list while reviews change
// under it. Each page lists the reviews that sort after the cursor as
// they are when it is read: a review not yet listed that changes moves
// ahead of the cursor and the walk skips it, one already listed that
// changes is not listed again, and one created mid-walk is not listed.
// A fresh walk's first page shows them all at once.
func TestReviewsListPagingKeyset(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	bare := repotest.Path(srv.cfg.RepoRoot, "tester", "demo")
	for i := 1; i <= 7; i++ {
		minute := i
		if i == 6 {
			minute = 5 // ties with R5: the higher number lists first
		}
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", listReview(fmt.Sprintf("R%d", i), fmt.Sprintf("b%d", i), tester.ULID, minute))
	}
	// R2 was updated last of all: it leads.
	touchReview(t, bare, "R2", time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC))

	first, _ := getList(t, ts.URL, "?limit=3")
	if got := strings.Join(first.ids(), ","); got != "R2,R7,R6" {
		t.Fatalf("first page = %s, want R2,R7,R6", got)
	}
	if first.NextCursor == "" {
		t.Fatal("first page has no next_cursor")
	}
	// Mid-walk: R3 (not listed yet) and R7 (listed) change, R8 appears.
	touchReview(t, bare, "R3", time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC))
	touchReview(t, bare, "R7", time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC))
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", listReview("R8", "b8", tester.ULID, 60*24*4))

	order := append([]string(nil), first.ids()...)
	cursor := first.NextCursor
	for pages := 0; cursor != ""; pages++ {
		if pages > 10 {
			t.Fatal("walk does not end")
		}
		p, _ := getList(t, ts.URL, "?limit=3&cursor="+url.QueryEscape(cursor))
		order = append(order, p.ids()...)
		cursor = p.NextCursor
	}
	if got := strings.Join(order, ","); got != "R2,R7,R6,R5,R4,R1" {
		t.Errorf("walk = %s, want R2,R7,R6,R5,R4,R1", got)
	}

	// A fresh walk reads the order as it is now.
	fresh, _ := getList(t, ts.URL, "?limit=3")
	if got := strings.Join(fresh.ids(), ","); got != "R8,R7,R3" {
		t.Errorf("fresh first page = %s, want R8,R7,R3", got)
	}
	touchReview(t, bare, "R1", time.Now())
	now, _ := getList(t, ts.URL, "?limit=1")
	if got := strings.Join(now.ids(), ","); got != "R1" {
		t.Errorf("first page right after a change = %s, want R1", got)
	}
}

func TestReviewsListPagingBadCursor(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	for i := 1; i <= 3; i++ {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", listReview(fmt.Sprintf("R%d", i), "feat", tester.ULID, i))
	}
	first, _ := getList(t, ts.URL, "?limit=1&status=open")
	for name, q := range map[string]string{
		"garbage":       "?limit=1&cursor=not-a-cursor",
		"other filters": "?limit=1&status=landed&cursor=" + url.QueryEscape(first.NextCursor),
	} {
		res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews"+q)
		body := readJSON(t, res)
		if res.StatusCode != 400 || body["error"].(map[string]any)["code"] != "invalid_cursor" {
			t.Errorf("%s: %d %v, want 400 invalid_cursor", name, res.StatusCode, body)
		}
	}
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews?limit=0")
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Errorf("limit=0: %d, want 400", res.StatusCode)
	}
}

// TestReviewsListFilters: author and reviewer take a handle or a ULID, and
// combine with status and branch. A reviewer entry a record still spells
// as a handle matches once the start-up fix rewrites it as a ULID.
func TestReviewsListFilters(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	root, _ := srv.users.ByHandle(context.Background(), "root")
	r1 := listReview("R1", "feat", tester.ULID, 1)
	r1.ReviewerULIDs = []string{root.ULID}
	r2 := listReview("R2", "feat", root.ULID, 2)
	r2.ReviewerULIDs = []string{tester.ULID}
	r3 := listReview("R3", "other", tester.ULID, 3)
	r3.ReviewerULIDs = []string{root.ULID}
	r3.Status, r3.LandedAt = store.StatusLanded, "2026-05-01T01:00:00Z"
	for _, r := range []*store.Review{r1, r2, r3} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", r)
	}
	for q, want := range map[string]string{
		"?author=tester":                      "R1,R3",
		"?author=" + tester.ULID:              "R1,R3",
		"?author=nobody":                      "",
		"?reviewer=root":                      "R1,R3",
		"?reviewer=" + root.ULID:              "R1,R3",
		"?reviewer=tester":                    "R2",
		"?reviewer=root&status=open":          "R1",
		"?author=tester&branch=other":         "R3",
		"?author=tester&status=open&limit=10": "R1",
		"?reviewer=root&branch=feat&limit=10": "R1",
	} {
		p, _ := getList(t, ts.URL, q)
		got := strings.Join(p.ids(), ",")
		if strings.Contains(q, "limit") {
			// Paged: newest first, so compare as sets.
			got = strings.Join(sortedIDs(p.ids()), ",")
		}
		if got != want {
			t.Errorf("%s = %q, want %q", q, got, want)
		}
	}
}

func sortedIDs(ids []string) []string {
	out := append([]string(nil), ids...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// TestReviewsListSummaryAndETag: ?fields=summary sends the latest
// patchset alone, without its commits; the list answers If-None-Match
// with 304 until a review changes.
func TestReviewsListSummaryAndETag(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	bare := repotest.Path(srv.cfg.RepoRoot, "tester", "demo")
	seedReview(t, srv.cfg.RepoRoot, "tester", "demo", listReview("R1", "feat", tester.ULID, 1))
	touchReview(t, bare, "R1", time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC))

	p, _ := getList(t, ts.URL, "?fields=summary")
	if len(p.Reviews) != 1 || len(p.Reviews[0].Patchsets) != 1 {
		t.Fatalf("summary = %+v, want one review with one patchset", p.Reviews)
	}
	ps := p.Reviews[0].Patchsets[0]
	if ps["num"] != float64(2) {
		t.Errorf("summary patchset num = %v, want the latest (2)", ps["num"])
	}
	if _, ok := ps["commit_shas"]; ok {
		t.Errorf("summary patchset carries commit_shas: %v", ps)
	}
	full, _ := getList(t, ts.URL, "")
	if len(full.Reviews[0].Patchsets) != 2 || full.Reviews[0].Patchsets[0]["commit_shas"] == nil {
		t.Errorf("full list lost its history: %+v", full.Reviews[0].Patchsets)
	}
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews?fields=bogus")
	res.Body.Close()
	if res.StatusCode != 400 {
		t.Errorf("fields=bogus: %d, want 400", res.StatusCode)
	}

	for _, q := range []string{"", "?fields=summary&limit=5"} {
		_, res := getList(t, ts.URL, q)
		etag := res.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("%q: no ETag", q)
		}
		cond := func() int {
			req, _ := http.NewRequest("GET", ts.URL+"/api/v1/repos/tester/demo/reviews"+q, nil)
			req.Header.Set("Authorization", "Bearer test-token")
			req.Header.Set("If-None-Match", `W/`+etag)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			return res.StatusCode
		}
		if got := cond(); got != http.StatusNotModified {
			t.Errorf("%q: If-None-Match current ETag = %d, want 304", q, got)
		}
		touchReview(t, bare, "R1", time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC))
		if got := cond(); got != 200 {
			t.Errorf("%q: after an update, If-None-Match old ETag = %d, want 200", q, got)
		}
	}
}

// TestReviewsStackFields: list rows and the review detail name the stack
// by the review that opened it, which stays put as the stack lands, and
// stack_size counts the stack's open reviews.
func TestReviewsStackFields(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	// feat: R1 landed (an earlier stack), then R2 and R3 stacked; R2 landed
	// while R3 is still open.
	r1 := listReview("R1", "feat", tester.ULID, 1)
	r1.Status, r1.LandedAt = store.StatusLanded, "2026-05-01T00:05:00Z"
	r2 := listReview("R2", "feat", tester.ULID, 10)
	r2.Status, r2.LandedAt = store.StatusLanded, "2026-05-01T00:30:00Z"
	r3 := listReview("R3", "feat", tester.ULID, 11)
	r3.PositionInStack = 2
	for _, r := range []*store.Review{r1, r2, r3} {
		seedReview(t, srv.cfg.RepoRoot, "tester", "demo", r)
	}
	p, _ := getList(t, ts.URL, "")
	want := map[string]struct {
		id   string
		size int
	}{"R1": {"R1", 0}, "R2": {"R2", 1}, "R3": {"R2", 1}}
	for _, r := range p.Reviews {
		w := want[r.ReviewID]
		if r.Stack == nil || r.Stack.ID != w.id || r.StackSize != w.size {
			t.Errorf("%s: stack %+v size %d, want id %s size %d", r.ReviewID, r.Stack, r.StackSize, w.id, w.size)
			continue
		}
		if r.Stack.Branch != "feat" || r.Stack.Base != "main" || r.Stack.URL != "/tester/demo/branches/feat" {
			t.Errorf("%s: stack %+v", r.ReviewID, r.Stack)
		}
	}

	// A status filter reads the rows' branches again for the stack
	// fields: landed R2 is not in ?status=open's read, yet names R3's
	// stack.
	type stackWant struct {
		id   string
		size int
	}
	for q, want := range map[string]map[string]stackWant{
		"?status=open":         {"R3": {"R2", 1}},
		"?status=landed":       {"R1": {"R1", 0}, "R2": {"R2", 1}},
		"?status=open&limit=1": {"R3": {"R2", 1}},
	} {
		p, _ := getList(t, ts.URL, q)
		if len(p.Reviews) != len(want) {
			t.Errorf("%s: rows %v, want %d", q, p.ids(), len(want))
		}
		for _, r := range p.Reviews {
			w, ok := want[r.ReviewID]
			if !ok || r.Stack == nil || r.Stack.ID != w.id || r.StackSize != w.size {
				t.Errorf("%s: %s stack %+v size %d, want %+v", q, r.ReviewID, r.Stack, r.StackSize, w)
			}
		}
	}

	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R3")
	body := readJSON(t, res)
	stack, _ := body["stack"].(map[string]any)
	if res.StatusCode != 200 || stack["id"] != "R2" || stack["url"] != "/tester/demo/branches/feat" {
		t.Errorf("GET R3: %d stack %v, want id R2", res.StatusCode, body["stack"])
	}
	if body["updated_at"] != "2026-05-01T00:11:00Z" {
		t.Errorf("GET R3 updated_at = %v", body["updated_at"])
	}
}

// TestReviewsListSignals: ?signals=1 adds the open rows' LGTM, thread
// and approval signals and leaves closed rows without them.
func TestReviewsListSignals(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec := fx.Rec
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	res := authedGet(t, ts.URL+"/api/v1/repos/acme/site/reviews?signals=1&limit=10")
	var out struct {
		Reviews []map[string]any `json:"reviews"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if len(out.Reviews) == 0 {
		t.Fatal("no reviews")
	}
	for _, r := range out.Reviews {
		_, hasLGTMs := r["lgtm_count"]
		_, hasApproval := r["approval"]
		if open := r["status"] == "open"; hasLGTMs != open || hasApproval != open {
			t.Errorf("%v (%v): lgtm_count %v approval %v", r["review_id"], r["status"], hasLGTMs, hasApproval)
		}
	}
	// Without signals=1 none are sent.
	p := authedGet(t, ts.URL+"/api/v1/repos/acme/site/reviews?limit=10")
	b, _ := io.ReadAll(p.Body)
	p.Body.Close()
	if bytes.Contains(b, []byte(`"lgtm_count"`)) {
		t.Errorf("signals sent unasked")
	}
}

// TestReviewsListPrivateRepoAuthz: a reader of a private repo pages its
// reviews; a signed-in non-reader gets the same 404 as for a repo that
// does not exist.
func TestReviewsListPrivateRepoAuthz(t *testing.T) {
	t.Parallel()
	alice, bob, eve := aliceUser(), bobUser(), eveUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob, eve}, []registry.Repo{{
		ID: repotest.ID("alice", "secret"), Namespace: "alice", Name: "secret", OwnerULID: alice.ULID,
		CreatedAt: "t", Visibility: registry.VisibilityPrivate, DefaultBranch: "main",
	}})
	mustSeedGrants(t, srv, "alice", "secret", `readers = ["`+bob.ULID+`"]`)
	r := listReview("R1", "feat", alice.ULID, 1)
	r.Repo = "alice/secret"
	seedReview(t, srv.cfg.RepoRoot, "alice", "secret", r)

	path := "/api/v1/repos/alice/secret/reviews?limit=5&fields=summary"
	res := doAuthGET(t, ts, path, bobToken)
	body := readJSON(t, res)
	if res.StatusCode != 200 || len(body["reviews"].([]any)) != 1 {
		t.Errorf("reader: %d %v, want 200 with R1", res.StatusCode, body)
	}
	res = doAuthGET(t, ts, path, eveToken)
	body = readJSON(t, res)
	if res.StatusCode != 404 {
		t.Errorf("non-reader: %d %v, want 404", res.StatusCode, body)
	}
	res = doAuthGET(t, ts, "/api/v1/repos/alice/secret/reviews/R1", eveToken)
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("non-reader detail: %d, want 404", res.StatusCode)
	}
}

// TestReviewsListSignalsScriptChecksBelowThePage: under a policy.star a
// row's checks_state is held to the union of check(...) over it and the
// open reviews below it on its branch, read even when they are on another
// page. R1 asks for lint and R2 nothing, so R2's row is held to lint
// whichever page holds it.
func TestReviewsListSignalsScriptChecksBelowThePage(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec := fx.Rec
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	gittest.WriteCommits(t, fx.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: fx.Commits["main"], Message: "policy.star",
		Files: map[string]string{reviewpolicy.PolicyPath: "", // min_lgtms beside a policy.star is invalid
			policyscript.Path: "def review(r):\n    return [check(\"lint\")] if r.id == \"R1\" else []\n"}})
	states := map[string]any{}
	cursor := ""
	for range 10 {
		res := authedGet(t, ts.URL+"/api/v1/repos/acme/site/reviews?status=open&signals=1&limit=1&cursor="+url.QueryEscape(cursor))
		var page struct {
			Reviews    []map[string]any `json:"reviews"`
			NextCursor string           `json:"next_cursor"`
		}
		if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		for _, r := range page.Reviews {
			states[r["review_id"].(string)] = r["checks_state"]
		}
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	// No checks are reported here, so lint reads missing; R3 (on solo)
	// asks for none and has no checks state.
	if states["R1"] != "missing" || states["R2"] != "missing" || states["R3"] != nil {
		t.Errorf("checks_state R1 %v, R2 %v, R3 %v; want R1 and R2 missing lint, R3 none", states["R1"], states["R2"], states["R3"])
	}
}
