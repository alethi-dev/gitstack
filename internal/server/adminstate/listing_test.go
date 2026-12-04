package adminstate

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestListNamespaceFacts(t *testing.T) {
	ctx := context.Background()
	q, _ := seed(t)
	if err := q.UpsertAccountPlan(ctx, db.UpsertAccountPlanParams{Namespace: "alice", Tier: "pro", UpdatedAt: "2026-06-06T00:00:00Z", ManagedBy: "admin"}); err != nil {
		t.Fatalf("UpsertAccountPlan: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "2026-06-07T00:00:00Z"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	if err := q.InsertRepo(ctx, db.InsertRepoParams{ID: repotest.ID("acme", "api"), Namespace: "acme", Name: "api", OwnerULID: ulidAlice, CreatedAt: "2026-06-08T00:00:00Z", Visibility: "public", DefaultBranch: "main"}); err != nil {
		t.Fatalf("InsertRepo: %v", err)
	}

	facts, err := ListNamespaceFacts(ctx, q)
	if err != nil {
		t.Fatalf("ListNamespaceFacts: %v", err)
	}
	if got := facts["alice"]; got != (NamespaceFacts{Tier: "pro", Repos: 1}) {
		t.Errorf("alice = %+v; want pro, 1 repo, not an org", got)
	}
	if got := facts["acme"]; got != (NamespaceFacts{Tier: "free", Repos: 1, Org: true}) {
		t.Errorf("acme = %+v; want free, 1 repo, org", got)
	}
	// bob has no plan row and no repos: absent, which callers read as free.
	if _, ok := facts["bob"]; ok {
		t.Errorf("bob present = %+v; want absent", facts["bob"])
	}
}

func TestListRepoListings(t *testing.T) {
	ctx := context.Background()
	q, root := seed(t)
	bare := repotest.Path(root, "alice", "site")
	for _, r := range []*store.Review{
		{ReviewID: "R1", Repo: "alice/site", BranchName: "a", Status: store.StatusOpen, NeedsRebase: true},
		{ReviewID: "R2", Repo: "alice/site", BranchName: "a", Status: store.StatusOpen},
		{ReviewID: "R3", Repo: "alice/site", BranchName: "b", Status: store.StatusLanded},
	} {
		if _, err := storetest.SaveReview(ctx, bare, r, ""); err != nil {
			t.Fatalf("SaveReview %s: %v", r.ReviewID, err)
		}
	}
	// main's push failed, then an unrelated branch pushed fine: the
	// repo-level slot holds only that later success, the per-branch rows
	// still hold main's failure.
	if err := q.UpsertRepoMirrorRefStatus(ctx, db.UpsertRepoMirrorRefStatusParams{
		Namespace: "alice", Name: "site", Ref: "refs/heads/main", At: "2026-06-09T00:00:00Z", Error: "push rejected",
	}); err != nil {
		t.Fatalf("UpsertRepoMirrorRefStatus main: %v", err)
	}
	if err := q.UpsertRepoMirrorRefStatus(ctx, db.UpsertRepoMirrorRefStatusParams{
		Namespace: "alice", Name: "site", Ref: "refs/heads/feat", SHA: "f1", At: "2026-06-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertRepoMirrorRefStatus feat: %v", err)
	}
	if _, err := q.SetRepoMirrorStatus(ctx, db.SetRepoMirrorStatusParams{
		GHLastMirrorRef: "refs/heads/feat", GHLastMirrorSHA: "f1", GHLastMirrorAt: "2026-06-10T00:00:00Z",
		Namespace: "alice", Name: "site",
	}); err != nil {
		t.Fatalf("SetRepoMirrorStatus: %v", err)
	}

	var measured []string
	listings, err := ListRepoListings(ctx, q, diskRepos(root), func(ns, name string) int64 {
		measured = append(measured, ns+"/"+name)
		return 4096
	})
	if err != nil {
		t.Fatalf("ListRepoListings: %v", err)
	}
	if len(listings) != 1 {
		t.Fatalf("got %d listings; want 1", len(listings))
	}
	l := listings[0]
	if l.Owner != "alice" || l.Collaborators != 1 {
		t.Errorf("summary = %+v; want the ListRepos row", l.RepoSummary)
	}
	if !l.ReviewsKnown || l.OpenReviews != 2 || l.NeedsRebase != 1 {
		t.Errorf("reviews = known %v, open %d, rebase %d; want known, 2 open, 1 needs rebase", l.ReviewsKnown, l.OpenReviews, l.NeedsRebase)
	}
	if l.DiskBytes != 4096 || len(measured) != 1 || measured[0] != "alice/site" {
		t.Errorf("disk = %d via %v; want 4096 measured once for alice/site", l.DiskBytes, measured)
	}
	if !l.MirrorEnabled || l.LastMirrorAt != "2026-06-10T00:00:00Z" || l.LastMirrorErr != "push rejected" || l.GHMirror != "error" {
		t.Errorf("mirror = %v %q %q %q; want enabled, newest time, main's error, status error", l.MirrorEnabled, l.LastMirrorAt, l.LastMirrorErr, l.GHMirror)
	}
}
