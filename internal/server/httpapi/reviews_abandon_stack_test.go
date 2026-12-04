package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// stack opens a two-review stack on branch "stack", R1 by lower and R2 by
// upper, with its manifest, and returns the two tips.
func (f *approvalFixture) stack(t *testing.T, lower, upper users.User) (string, string) {
	t.Helper()
	c1 := commitFile(t, f.bare, f.base, "one.txt", "one\n")
	c2 := commitFile(t, f.bare, c1, "two.txt", "two\n")
	for i, r := range []*store.Review{
		openReviewWithPatchsetTree(t, f.bare, "R1", "stack", 1, f.base, c1),
		openReviewWithPatchsetTree(t, f.bare, "R2", "stack", 2, c1, c2),
	} {
		r.Repo = "alice/demo"
		r.AuthorULID = []users.User{lower, upper}[i].ULID
		if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
			t.Fatal(err)
		}
	}
	mustUpdateRef(t, f.bare, "refs/heads/stack", c2)
	writeServerManifest(t, f.bare, &manifest.Manifest{
		Branch: "stack", BranchTip: c2,
		Reviews: []manifest.ManifestRow{{ReviewID: "R1", TipSHA: c1}, {ReviewID: "R2", TipSHA: c2}},
	})
	f.reviewSeq = 2
	return c1, c2
}

func (f *approvalFixture) post(t *testing.T, path, token, body string) int {
	t.Helper()
	req, err := http.NewRequest("POST", f.url+"/api/v1/repos/alice/demo"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	return res.StatusCode
}

func storedStatus(t *testing.T, bare, id string) string {
	t.Helper()
	rev, _, err := storetest.LoadReview(context.Background(), bare, id)
	if err != nil {
		t.Fatal(err)
	}
	return rev.Status
}

func TestAbandonAllowsRepoOwner(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	id := f.review(t, f.bob)
	if code := f.post(t, "/reviews/"+id+"/abandon", eveToken, `{}`); code != 403 {
		t.Fatalf("a writer who is not the author: status %d, want 403", code)
	}
	if code := f.post(t, "/reviews/"+id+"/abandon", aliceToken, `{"reason":"owner"}`); code != 200 {
		t.Fatalf("repo owner: status %d, want 200", code)
	}
	if got := storedStatus(t, f.bare, id); got != store.StatusAbandoned {
		t.Fatalf("status = %s", got)
	}
}

func TestAbandonStackByRepoOwner(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	c1, _ := f.stack(t, f.bob, f.bob)
	if code := f.post(t, "/reviews/R1/abandon_stack", eveToken, `{}`); code != 403 {
		t.Fatalf("a writer who wrote none of it: status %d, want 403", code)
	}
	if code := f.post(t, "/reviews/R1/abandon_stack", aliceToken, `{"reason":"scrap"}`); code != 200 {
		t.Fatalf("repo owner: status %d, want 200", code)
	}
	for _, id := range []string{"R1", "R2"} {
		if got := storedStatus(t, f.bare, id); got != store.StatusAbandoned {
			t.Fatalf("%s status = %s, want abandoned", id, got)
		}
	}
	// Abandoned top first: R2's abandon drops its commit from the branch,
	// and R1's, as the only review left, leaves the branch where it is.
	tip, err := refs.ReadTip(context.Background(), f.bare, "refs/heads/stack")
	if err != nil {
		t.Fatal(err)
	}
	if tip != c1 {
		t.Fatalf("refs/heads/stack = %s, want R1's tip %s", tip, c1)
	}
}

func TestAbandonStackByItsAuthor(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.stack(t, f.bob, f.bob)
	if code := f.post(t, "/reviews/R2/abandon_stack", bobToken, `{}`); code != 200 {
		t.Fatalf("author of every review: status %d, want 200", code)
	}
	if storedStatus(t, f.bare, "R1") != store.StatusAbandoned || storedStatus(t, f.bare, "R2") != store.StatusAbandoned {
		t.Fatal("stack not abandoned")
	}
}

func TestAbandonStackRefusesAnAuthorOfPartOfIt(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	f.stack(t, f.bob, f.eve)
	if code := f.post(t, "/reviews/R2/abandon_stack", eveToken, `{}`); code != 403 {
		t.Fatalf("author of only the top: status %d, want 403", code)
	}
	if storedStatus(t, f.bare, "R1") != store.StatusOpen || storedStatus(t, f.bare, "R2") != store.StatusOpen {
		t.Fatal("a refused stack abandon changed a review")
	}
}
