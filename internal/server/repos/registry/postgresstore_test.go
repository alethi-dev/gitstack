package registry

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestPostgresStoreContract(t *testing.T) {
	runStoreContract(t, func(t *testing.T) Store {
		return NewPostgresStore(dbtest.Open(t))
	})
}

func TestByGitHubRepoID(t *testing.T) {
	s := NewPostgresStore(dbtest.Open(t))
	rec := Repo{
		ID:        repotest.ID("acme", "site"),
		Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-06-13T00:00:00Z", Visibility: VisibilityPrivate, DefaultBranch: "main",
		GitHubLink: GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9},
	}
	if err := s.Create(context.Background(), rec); err != nil {
		t.Fatalf("create: %v", err)
	}
	got, ok := s.ByGitHubRepoID(context.Background(), 4242)
	if !ok || got.Name != "site" || got.GitHubLink.RepoID != 4242 {
		t.Fatalf("ByGitHubRepoID = %+v, ok=%v", got, ok)
	}
	if _, ok := s.ByGitHubRepoID(context.Background(), 999999); ok {
		t.Fatalf("expected miss for unknown repo id")
	}
}

// TestListByNamespaceSurfacesReadErrors is the reason the method
// exists: List swallows read failures into an empty slice, which a deletion
// safety gate would misread as "no repos". ListByNamespace must return the
// error instead.
func TestListByNamespaceSurfacesReadErrors(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewPostgresStore(sqlDB)
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListByNamespace(context.Background(), "alice"); err == nil {
		t.Fatal("ListByNamespace on a failed DB returned nil error; gates would fail open")
	}
}
