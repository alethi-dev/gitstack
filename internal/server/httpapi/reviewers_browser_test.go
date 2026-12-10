package httpapi

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestReviewersFromBrowser drives the reviewer endpoints the review page's
// picker calls, as a signed-in browser calls them: a session cookie and the
// page's CSRF token in X-CSRF-Token. A post without the token is refused
// and changes nothing; a writer may add a reviewer and list who to offer,
// a reader may do neither; the author and a repo owner may remove one,
// another writer may not.
func TestReviewersFromBrowser(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	owner, _ := srv.users.ByHandle(ctx, "tester")
	dana := users.User{ULID: "01HPDANA000000000000000000", Handle: "dana", CreatedAt: "2026-12-01T00:00:00Z"}
	sam := users.User{ULID: "01HPSAM0000000000000000000", Handle: "sam", CreatedAt: "2026-12-01T00:00:00Z"}
	rowan := users.User{ULID: "01HPR0WAN00000000000000000", Handle: "rowan", CreatedAt: "2026-12-01T00:00:00Z"}
	for _, u := range []users.User{dana, sam, rowan} {
		if err := srv.users.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	mustAddRepoWriter(t, srv, "tester", "demo", dana.ULID)
	mustAddRepoWriter(t, srv, "tester", "demo", sam.ULID)
	mustAddRepoReader(t, srv, "tester", "demo", rowan.ULID)
	bare := registeredBare(t, srv, "tester", "demo")
	storetest.SaveReview(ctx, bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo", BranchName: "f", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen, DefaultMergeKind: "squash",
		AuthorULID: dana.ULID, CreatedAt: "2026-12-01T00:00:00Z",
	}, "")

	// One session per user; each session's CSRF token is "csrf-<handle>".
	for _, u := range []users.User{*owner, dana, sam, rowan} {
		srv.sessions.Put(ctx, "sess-"+u.Handle, sessions.Session{
			UserULID: u.ULID, CSRFToken: "csrf-" + u.Handle, ExpiresAt: time.Now().Add(time.Hour),
		})
	}
	browser := func(who, method, path, body string, withToken bool) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, ts.URL+"/api/v1/repos/tester/demo"+path, rd)
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sess-" + who})
		if withToken {
			req.Header.Set("X-CSRF-Token", "csrf-"+who)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(raw)
	}
	reviewers := func() []string {
		t.Helper()
		got, _, err := storetest.LoadReview(ctx, bare, "R1")
		if err != nil {
			t.Fatal(err)
		}
		return got.ReviewerULIDs
	}

	// Adding: the token is required, a reader is refused, a writer adds.
	if code, body := browser("dana", "POST", "/reviews/R1/reviewers", `{"reviewer_ulid":"sam"}`, false); code != 403 || !strings.Contains(body, `"csrf_invalid"`) {
		t.Fatalf("add without the token: %d %s; want 403 csrf_invalid", code, body)
	}
	if code, body := browser("rowan", "POST", "/reviews/R1/reviewers", `{"reviewer_ulid":"sam"}`, true); code != 403 || !strings.Contains(body, `"forbidden"`) {
		t.Fatalf("add as a reader: %d %s; want 403 forbidden", code, body)
	}
	if got := reviewers(); len(got) != 0 {
		t.Fatalf("refused adds left reviewers %v", got)
	}
	if code, body := browser("dana", "POST", "/reviews/R1/reviewers", `{"reviewer_ulid":"sam"}`, true); code != 200 {
		t.Fatalf("add as the author, a writer: %d %s", code, body)
	}
	if got := reviewers(); !slices.Equal(got, []string{sam.ULID}) {
		t.Fatalf("reviewers = %v; want sam's ULID", got)
	}

	// Who to offer: a writer may list the candidates, a reader may not.
	if code, body := browser("dana", "GET", "/reviewer-candidates", "", false); code != 200 || !strings.Contains(body, `"handle":"sam"`) {
		t.Fatalf("candidates as a writer: %d %s", code, body)
	}
	if code, _ := browser("rowan", "GET", "/reviewer-candidates", "", false); code != 403 {
		t.Fatalf("candidates as a reader: %d; want 403", code)
	}

	// Removing is the author's (the review's policy returns no
	// reviewers()) and a repo owner's: another writer is refused, and so
	// is an owner without the token.
	if code, _ := browser("sam", "DELETE", "/reviews/R1/reviewers/"+sam.ULID+"?scope=review", "", true); code != 403 {
		t.Fatalf("remove as a writer who is not the author: %d; want 403", code)
	}
	if code, body := browser("tester", "DELETE", "/reviews/R1/reviewers/"+sam.ULID, "", false); code != 403 || !strings.Contains(body, `"csrf_invalid"`) {
		t.Fatalf("remove without the token: %d %s; want 403 csrf_invalid", code, body)
	}
	if got := reviewers(); !slices.Equal(got, []string{sam.ULID}) {
		t.Fatalf("refused removes changed reviewers to %v", got)
	}
	if code, body := browser("dana", "DELETE", "/reviews/R1/reviewers/"+sam.ULID+"?scope=review", "", true); code != 200 {
		t.Fatalf("remove as the author: %d %s", code, body)
	}
	if got := reviewers(); len(got) != 0 {
		t.Fatalf("reviewers = %v after the author removed sam", got)
	}
	if code, body := browser("dana", "POST", "/reviews/R1/reviewers", `{"reviewer":"sam","scope":"review"}`, true); code != 200 {
		t.Fatalf("add sam again: %d %s", code, body)
	}
	if code, body := browser("tester", "DELETE", "/reviews/R1/reviewers/"+sam.ULID+"?scope=review", "", true); code != 200 {
		t.Fatalf("remove as the owner: %d %s", code, body)
	}
	if got := reviewers(); len(got) != 0 {
		t.Fatalf("reviewers = %v after the owner removed sam", got)
	}
}
