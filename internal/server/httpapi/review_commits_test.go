package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// reviewContentFixture serves the diffs fixture as tester/diffs, plus R7:
// tester's review of one patchset of two commits on feat (a2 then b1,
// over m1).
func reviewContentFixture(t *testing.T) (*httptest.Server, *Server, reviewfixture.DiffsRepo) {
	t.Helper()
	ts, srv := newTestServer(t)
	fx := reviewfixture.BuildDiffs(t, srv.cfg.RepoRoot, "tester")
	rec := fx.Rec
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	c := fx.Commits
	seedReview(t, srv.cfg.RepoRoot, "tester", reviewfixture.DiffsName, &store.Review{
		ReviewID: "R7", Repo: "tester/" + reviewfixture.DiffsName, BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Title: "two commits", AuthorULID: tester.ULID, Status: store.StatusOpen,
		CreatedAt: "2026-06-01T00:00:00Z", DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial, TipSHA: c["b1"], BaseSHA: c["m1"],
			CommitSHAs: []string{c["a2"], c["b1"]}, BranchPushID: "push-r7", CreatedAt: "2026-06-01T00:00:00Z",
			PushedByULID: reviewfixture.Owner,
		}},
	})
	return ts, srv, fx
}

func getJSON(t *testing.T, url string, out any) *http.Response {
	t.Helper()
	res := authedGet(t, url)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if out != nil && res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("decode %s: %v\n%s", url, err, body)
		}
	}
	return res
}

func TestReviewCommits(t *testing.T) {
	t.Parallel()
	ts, srv, fx := reviewContentFixture(t)
	c := fx.Commits
	api := ts.URL + "/api/v1/repos/tester/diffs/reviews/"

	var got reviewCommitsResponse
	res := getJSON(t, api+"R7/commits", &got)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", res.StatusCode)
	}
	if got.ReviewID != "R7" || got.Patchset != 1 || len(got.Commits) != 2 {
		t.Fatalf("commits = %+v", got)
	}
	first, second := got.Commits[0], got.Commits[1]
	// Oldest first, as the patchset records them.
	if first.SHA != c["a2"] || second.SHA != c["b1"] {
		t.Errorf("order = %s, %s; want a2, b1", first.SHA, second.SHA)
	}
	if first.Subject != "greeter: farewell, rename and tidy" || first.Body != "" ||
		second.Subject != "big: fill" || first.Author != (reviewCommitAuthor{Name: "Fixture"}) {
		t.Errorf("first = %+v, second = %+v", first, second)
	}
	if first.CommittedAt == "" || first.CommittedAt >= second.CommittedAt {
		t.Errorf("committed_at = %q, %q; want increasing RFC 3339", first.CommittedAt, second.CommittedAt)
	}
	stats, err := srv.history.CommitStats(t.Context(), srv.repoID(context.Background(), "tester", "diffs"), []string{c["a2"], c["b1"]})
	if err != nil {
		t.Fatal(err)
	}
	if first.Additions != stats[c["a2"]].Added || first.Deletions != stats[c["a2"]].Deleted ||
		second.Additions != stats[c["b1"]].Added || second.Additions == 0 {
		t.Errorf("line counts = %+v %+v; want %+v", first, second, stats)
	}

	// A body, on an earlier patchset of R1.
	var ps1 reviewCommitsResponse
	getJSON(t, api+"R1/commits?patchset=1", &ps1)
	if len(ps1.Commits) != 1 || ps1.Patchset != 1 || ps1.Commits[0].SHA != c["a1"] ||
		ps1.Commits[0].Subject != "greeter: farewell, rename and tidy" ||
		ps1.Commits[0].Body != "The body explains the change\nover two lines." {
		t.Errorf("R1 patchset 1 = %+v", ps1)
	}
	var latest reviewCommitsResponse
	getJSON(t, api+"R1/commits", &latest)
	if latest.Patchset != 2 || len(latest.Commits) != 1 || latest.Commits[0].SHA != c["a2"] {
		t.Errorf("R1 latest = %+v", latest)
	}

	// Another user's email maps to no handle: only the review author's
	// emails are matched.
	wren := users.User{ULID: reviewfixture.Writer, Handle: "wren", Email: "fixture@example.com", CreatedAt: "2026-06-01T00:00:00Z"}
	if err := srv.users.Add(context.Background(), wren); err != nil {
		t.Fatal(err)
	}
	getJSON(t, api+"R7/commits", &got)
	if got.Commits[0].Author != (reviewCommitAuthor{Name: "Fixture"}) {
		t.Errorf("author = %+v; want no handle for a non-author's email", got.Commits[0].Author)
	}
	wren.Email = "wren@example.com"
	if err := srv.users.Update(context.Background(), wren); err != nil {
		t.Fatal(err)
	}

	// The review author's handle once the commit email is theirs.
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	tester.Email = "FIXTURE@example.com"
	if err := srv.users.Update(context.Background(), *tester); err != nil {
		t.Fatal(err)
	}
	getJSON(t, api+"R7/commits", &got)
	if got.Commits[0].Author != (reviewCommitAuthor{Handle: "tester", Name: "Fixture"}) {
		t.Errorf("author = %+v; want tester's handle", got.Commits[0].Author)
	}

	for _, tc := range []struct {
		path   string
		status int
		code   string
	}{
		{"R99/commits", http.StatusNotFound, "unknown_review_id"},
		{"R1/commits?patchset=9", http.StatusNotFound, "unknown_patchset"},
		{"R1/commits?patchset=0", http.StatusBadRequest, "bad_request"},
		{"R1/commits?patchset=x", http.StatusBadRequest, "bad_request"},
	} {
		res := authedGet(t, api+tc.path)
		var env struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&env)
		res.Body.Close()
		if res.StatusCode != tc.status || env.Error.Code != tc.code {
			t.Errorf("%s = %d %q; want %d %q", tc.path, res.StatusCode, env.Error.Code, tc.status, tc.code)
		}
	}
}

// TestReviewCommitsVerifiedEmails: a commit written with a verified email
// beyond the account email maps to the review author, never to another
// user's, and an email two users verified maps to no one.
func TestReviewCommitsVerifiedEmails(t *testing.T) {
	t.Parallel()
	ts, srv, _ := reviewContentFixture(t)
	url := ts.URL + "/api/v1/repos/tester/diffs/reviews/R7/commits"
	author := func() reviewCommitAuthor {
		t.Helper()
		var got reviewCommitsResponse
		if res := getJSON(t, url, &got); res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", res.StatusCode)
		}
		return got.Commits[0].Author // written as Fixture <fixture@example.com>
	}
	signIn := func(id int64, login string, verified ...string) {
		t.Helper()
		gh := users.GitHubProfile{
			// Never nil: none verified is an empty list, not an unread one.
			ID: id, Login: login, Email: login + "@home.example", VerifiedEmails: append([]string{}, verified...),
		}
		// A sign-in, or a signup for an account GitHub has not signed in.
		_, err := srv.users.RefreshGitHub(context.Background(), gh)
		if errors.Is(err, users.ErrNotFound) {
			_, err = srv.users.Create(context.Background(), users.NewGitHubUser(gh, "", ""))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	tester, _ := srv.users.ByHandle(context.Background(), "tester")
	if _, err := srv.users.SetGitHubAccount(context.Background(), tester.ULID, users.GitHubAccount{ID: 501, Login: "tester"}); err != nil {
		t.Fatal(err)
	}

	// Another user's verified email: not the review author's, so no handle.
	signIn(502, "wren", "Fixture@Example.com")
	if got := author(); got.Handle != "" {
		t.Errorf("author = %+v; want no handle for another user's verified email", got)
	}
	// Both verified it: nobody's.
	signIn(501, "tester", "tester@work.example", "fixture@example.com")
	if got := author(); got.Handle != "" {
		t.Errorf("author = %+v; want no handle for an email two users verified", got)
	}
	// wren's GitHub no longer verifies it: only the review author's now.
	signIn(502, "wren")
	if got := author(); got != (reviewCommitAuthor{Handle: "tester", Name: "Fixture"}) {
		t.Errorf("author = %+v; want tester's handle by a verified email", got)
	}
}

func TestReviewCommitsETag(t *testing.T) {
	t.Parallel()
	ts, _, _ := reviewContentFixture(t)
	url := ts.URL + "/api/v1/repos/tester/diffs/reviews/R7/commits"
	res := authedGet(t, url)
	res.Body.Close()
	etag := res.Header.Get("ETag")
	if res.StatusCode != http.StatusOK || etag == "" {
		t.Fatalf("status = %d, ETag = %q", res.StatusCode, etag)
	}
	again := authedGetWithETag(t, url, etag)
	again.Body.Close()
	if again.StatusCode != http.StatusNotModified {
		t.Errorf("matching If-None-Match = %d; want 304", again.StatusCode)
	}
	other := authedGetWithETag(t, url+"?patchset=1", `"stale"`)
	other.Body.Close()
	if other.StatusCode != http.StatusOK {
		t.Errorf("stale If-None-Match = %d; want 200", other.StatusCode)
	}
}
