package registry

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// runStoreContract is the shared contract every Store impl must pass.
// Renamed from TestStoreContract so go vet's tests analyzer (which
// requires func(*testing.T) for any Test*) is happy with the extra arg.
func runStoreContract(t *testing.T, newStore func(t *testing.T) Store) {
	t.Helper()

	r := Repo{
		ID:         repotest.ID("alice", "site"),
		Namespace:  "alice",
		Name:       "site",
		OwnerULID:  "01J000000000000000000000A0",
		CreatedAt:  "2026-05-19T00:00:00Z",
		Visibility: VisibilityPrivate,
	}

	t.Run("CreateAndGet", func(t *testing.T) {
		s := newStore(t)
		if err := s.Create(context.Background(), r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		got, ok := s.Get(context.Background(), "alice", "site")
		if !ok || got.QualifiedName() != "alice/site" || got.ID != r.ID {
			t.Errorf("Get = (%+v, %v)", got, ok)
		}
	})

	t.Run("CreateRejectsMissingOrInvalidID", func(t *testing.T) {
		s := newStore(t)
		for _, id := range []string{"", "not-a-ulid", "../../escape"} {
			bad := r
			bad.ID = id
			if err := s.Create(context.Background(), bad); !errors.Is(err, ErrInvalidID) {
				t.Errorf("Create with id %q: err = %v; want ErrInvalidID", id, err)
			}
		}
	})

	t.Run("CreateRejectsTakenID", func(t *testing.T) {
		s := newStore(t)
		if err := s.Create(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		other := r
		other.Name = "other"
		if err := s.Create(context.Background(), other); !errors.Is(err, ErrAlreadyExists) {
			t.Errorf("Create reusing an id: err = %v; want ErrAlreadyExists", err)
		}
	})

	t.Run("CreateRejectsDuplicate", func(t *testing.T) {
		s := newStore(t)
		_ = s.Create(context.Background(), r)
		if err := s.Create(context.Background(), r); err == nil {
			t.Errorf("dup Create accepted")
		}
	})

	t.Run("CreateRejectsInvalidName", func(t *testing.T) {
		s := newStore(t)
		bad := r
		bad.Name = "../escape"
		if err := s.Create(context.Background(), bad); err == nil {
			t.Errorf("invalid name accepted")
		}
	})

	t.Run("CreateRejectsInvalidNamespace", func(t *testing.T) {
		s := newStore(t)
		bad := r
		bad.Namespace = "Alice"
		if err := s.Create(context.Background(), bad); err == nil {
			t.Errorf("invalid ns accepted")
		}
	})

	t.Run("Delete", func(t *testing.T) {
		s := newStore(t)
		_ = s.Create(context.Background(), r)
		if err := s.Delete(context.Background(), "alice", "site"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if _, ok := s.Get(context.Background(), "alice", "site"); ok {
			t.Errorf("Get after Delete: still present")
		}
	})

	t.Run("ListByNamespace", func(t *testing.T) {
		s := newStore(t)
		_ = s.Create(context.Background(), r)
		_ = s.Create(context.Background(), Repo{
			ID:        repotest.ID("carol", "other"),
			Namespace: "carol", Name: "other",
			OwnerULID: "01J000000000000000000000B0",
			CreatedAt: r.CreatedAt, Visibility: VisibilityPrivate,
		})
		rows, err := s.ListByNamespace(context.Background(), "alice")
		if err != nil {
			t.Fatalf("ListByNamespace: %v", err)
		}
		if len(rows) != 1 || rows[0].QualifiedName() != "alice/site" {
			t.Errorf("ListByNamespace(alice) = %+v; want just alice/site", rows)
		}
		empty, err := s.ListByNamespace(context.Background(), "ghost")
		if err != nil {
			t.Fatalf("ListByNamespace(ghost): %v", err)
		}
		if len(empty) != 0 {
			t.Errorf("ListByNamespace(ghost) = %+v; want empty", empty)
		}
	})

	t.Run("ByIDs", func(t *testing.T) {
		s := newStore(t)
		ctx := context.Background()
		_ = s.Create(ctx, r)
		other := Repo{
			ID:        repotest.ID("carol", "other"),
			Namespace: "carol", Name: "other",
			OwnerULID: "01J000000000000000000000B0",
			CreatedAt: r.CreatedAt, Visibility: VisibilityPublic,
		}
		_ = s.Create(ctx, other)
		got, err := s.ByIDs(ctx, []string{r.ID, other.ID, repotest.ID("ghost", "gone")})
		if err != nil {
			t.Fatalf("ByIDs: %v", err)
		}
		byID := map[string]Repo{}
		for _, rec := range got {
			byID[rec.ID] = rec
		}
		if len(got) != 2 || byID[r.ID].QualifiedName() != "alice/site" || byID[other.ID].QualifiedName() != "carol/other" {
			t.Fatalf("ByIDs = %+v; want alice/site and carol/other", got)
		}
		if none, err := s.ByIDs(ctx, nil); err != nil || len(none) != 0 {
			t.Errorf("ByIDs(nil) = %+v, %v; want none", none, err)
		}
	})

	t.Run("ListIsCopy", func(t *testing.T) {
		s := newStore(t)
		_ = s.Create(context.Background(), r)
		l := s.List(context.Background())
		l[0].Name = "mutated"
		got, _ := s.Get(context.Background(), "alice", "site")
		if got.Name != "site" {
			t.Errorf("store mutated through List() slice")
		}
	})

	t.Run("ListCheckedMatchesList", func(t *testing.T) {
		s := newStore(t)
		_ = s.Create(context.Background(), r)
		got, err := s.ListChecked(context.Background())
		if err != nil || len(got) != 1 || got[0].QualifiedName() != "alice/site" {
			t.Errorf("ListChecked = %+v, %v; want alice/site", got, err)
		}
	})

	t.Run("SetVisibilityPrivateToPublicAndBack", func(t *testing.T) {
		s := newStore(t)
		if err := s.Create(context.Background(), r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := s.SetVisibility(context.Background(), "alice", "site", VisibilityPublic); err != nil {
			t.Fatalf("SetVisibility(public): %v", err)
		}
		got, _ := s.Get(context.Background(), "alice", "site")
		if got.Visibility != VisibilityPublic {
			t.Errorf("Visibility = %q; want public", got.Visibility)
		}
		if err := s.SetVisibility(context.Background(), "alice", "site", VisibilityPrivate); err != nil {
			t.Fatalf("SetVisibility(private): %v", err)
		}
		got, _ = s.Get(context.Background(), "alice", "site")
		if got.Visibility != VisibilityPrivate {
			t.Errorf("Visibility = %q; want private", got.Visibility)
		}
	})

	t.Run("SetVisibilityUnknownRepo", func(t *testing.T) {
		s := newStore(t)
		if err := s.SetVisibility(context.Background(), "alice", "ghost", VisibilityPublic); err == nil {
			t.Errorf("missing repo: no error")
		} else if !errors.Is(err, ErrNotFound) {
			t.Errorf("missing repo: err = %v; want ErrNotFound", err)
		}
	})

	t.Run("SetVisibilityInvalidValue", func(t *testing.T) {
		s := newStore(t)
		_ = s.Create(context.Background(), r)
		if err := s.SetVisibility(context.Background(), "alice", "site", Visibility("weird")); err == nil {
			t.Errorf("invalid value: no error")
		} else if !errors.Is(err, ErrInvalidVisibility) {
			t.Errorf("invalid value: err = %v; want ErrInvalidVisibility", err)
		}
	})

	t.Run("MirrorRefStatusPerRef", func(t *testing.T) {
		s := newStore(t)
		if err := s.Create(context.Background(), r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		// A failure on main followed by a success on another ref must not
		// clear main's failure (#151: the repo-level slot masked this).
		if err := s.SetGitHubMirrorRefStatus(context.Background(), "alice", "site", "refs/heads/main", "aaa", "2026-07-14T00:00:00Z", "push rejected"); err != nil {
			t.Fatalf("Set(main failure): %v", err)
		}
		if err := s.SetGitHubMirrorRefStatus(context.Background(), "alice", "site", "refs/heads/feature", "bbb", "2026-07-14T00:01:00Z", ""); err != nil {
			t.Fatalf("Set(feature ok): %v", err)
		}
		got, err := s.ListGitHubMirrorRefStatus(context.Background(), "alice", "site")
		if err != nil {
			t.Fatalf("List: %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("List = %d rows; want 2 (%+v)", len(got), got)
		}
		// Ordered by ref: feature < main.
		if got[0].Ref != "refs/heads/feature" || got[0].Error != "" {
			t.Errorf("feature row = %+v; want ok", got[0])
		}
		if got[1].Ref != "refs/heads/main" || got[1].Error != "push rejected" || got[1].SHA != "aaa" {
			t.Errorf("main row = %+v; want the recorded failure intact", got[1])
		}

		// Upsert: a later success on main replaces its failure row.
		if err := s.SetGitHubMirrorRefStatus(context.Background(), "alice", "site", "refs/heads/main", "ccc", "2026-07-14T00:02:00Z", ""); err != nil {
			t.Fatalf("Set(main ok): %v", err)
		}
		got, _ = s.ListGitHubMirrorRefStatus(context.Background(), "alice", "site")
		if len(got) != 2 || got[1].Error != "" || got[1].SHA != "ccc" {
			t.Errorf("after upsert main = %+v; want error cleared, sha ccc", got)
		}

		// Delete removes only the named ref's row.
		if err := s.DeleteGitHubMirrorRefStatus(context.Background(), "alice", "site", "refs/heads/feature"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		got, _ = s.ListGitHubMirrorRefStatus(context.Background(), "alice", "site")
		if len(got) != 1 || got[0].Ref != "refs/heads/main" {
			t.Errorf("after delete = %+v; want only main", got)
		}
	})

	t.Run("MirrorRefStatusGoneWithRepo", func(t *testing.T) {
		s := newStore(t)
		if err := s.Create(context.Background(), r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := s.SetGitHubMirrorRefStatus(context.Background(), "alice", "site", "refs/heads/main", "aaa", "2026-07-14T00:00:00Z", "boom"); err != nil {
			t.Fatalf("Set: %v", err)
		}
		if err := s.Delete(context.Background(), "alice", "site"); err != nil {
			t.Fatalf("Delete repo: %v", err)
		}
		got, err := s.ListGitHubMirrorRefStatus(context.Background(), "alice", "site")
		if err != nil {
			t.Fatalf("List after repo delete: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("rows survived repo delete: %+v", got)
		}
	})

	t.Run("TaglineAndIcon", func(t *testing.T) {
		ctx := context.Background()
		s := newStore(t)
		if err := s.Create(ctx, r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, err := s.Icon(ctx, "alice", "site"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Icon before any = %v, want ErrNotFound", err)
		}
		if err := s.SetTagline(ctx, "alice", "site", "Stacked reviews"); err != nil {
			t.Fatalf("SetTagline: %v", err)
		}
		icon := []byte("png bytes")
		if err := s.SetIcon(ctx, "alice", "site", icon); err != nil {
			t.Fatalf("SetIcon: %v", err)
		}
		got, _ := s.Get(ctx, "alice", "site")
		if got.Tagline != "Stacked reviews" || got.IconVersion != IconVersionOf(icon) {
			t.Fatalf("Get = tagline %q, icon version %q", got.Tagline, got.IconVersion)
		}
		if body, err := s.Icon(ctx, "alice", "site"); err != nil || string(body) != "png bytes" {
			t.Fatalf("Icon = %q, %v", body, err)
		}
		if err := s.SetIcon(ctx, "alice", "site", nil); err != nil {
			t.Fatalf("SetIcon(nil): %v", err)
		}
		got, _ = s.Get(ctx, "alice", "site")
		if got.IconVersion != "" {
			t.Fatalf("IconVersion after removal = %q", got.IconVersion)
		}
		if _, err := s.Icon(ctx, "alice", "site"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Icon after removal = %v, want ErrNotFound", err)
		}
		if err := s.SetTagline(ctx, "alice", "nope", "x"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("SetTagline on a missing repo = %v, want ErrNotFound", err)
		}
		if err := s.SetIcon(ctx, "alice", "nope", icon); !errors.Is(err, ErrNotFound) {
			t.Fatalf("SetIcon on a missing repo = %v, want ErrNotFound", err)
		}
	})

	t.Run("RenameRedirectsAndTakeOver", func(t *testing.T) {
		ctx := context.Background()
		s := newStore(t)
		if err := s.Create(ctx, r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := s.Rename(ctx, r.ID, "site", "t1"); !errors.Is(err, ErrSameName) {
			t.Fatalf("Rename to the same name = %v, want ErrSameName", err)
		}
		if err := s.Rename(ctx, r.ID, "bad name", "t1"); !errors.Is(err, ErrInvalidName) {
			t.Fatalf("Rename to an invalid name = %v, want ErrInvalidName", err)
		}
		if err := s.Rename(ctx, r.ID, "site-archive", "t1"); err != nil {
			t.Fatalf("Rename: %v", err)
		}
		if _, ok := s.Get(ctx, "alice", "site"); ok {
			t.Fatal("the old name still finds the repo")
		}
		got, ok := s.ByID(ctx, r.ID)
		if !ok || got.Name != "site-archive" {
			t.Fatalf("ByID = %+v, %v", got, ok)
		}
		d, err := s.Redirect(ctx, "alice", "site")
		if err != nil || d.RepoID != r.ID || !d.Redirects() {
			t.Fatalf("Redirect(old) = %+v, %v", d, err)
		}

		// A repo created at the old name takes it over: the redirect stops
		// and the row records the taker.
		fresh := r
		fresh.ID = repotest.ID("alice", "site-fresh")
		if err := s.Create(ctx, fresh); err != nil {
			t.Fatalf("Create at the old name: %v", err)
		}
		d, err = s.Redirect(ctx, "alice", "site")
		if err != nil || d.Redirects() || d.TakenBy != fresh.ID {
			t.Fatalf("Redirect after the take-over = %+v, %v", d, err)
		}
		taken, err := s.TakenOver(ctx, fresh.ID)
		if err != nil || len(taken) != 1 || taken[0].RepoName != "site-archive" || taken[0].Name != "site" {
			t.Fatalf("TakenOver = %+v, %v", taken, err)
		}
		if err := s.Rename(ctx, r.ID, "site", "t2"); !errors.Is(err, ErrAlreadyExists) {
			t.Fatalf("Rename onto a held name = %v, want ErrAlreadyExists", err)
		}
		// Deleting the repo that took the name hands it back: the old
		// name redirects again until the next repo takes it.
		if err := s.Delete(ctx, "alice", "site"); err != nil {
			t.Fatal(err)
		}
		if d, err := s.Redirect(ctx, "alice", "site"); err != nil || !d.Redirects() || d.RepoID != r.ID {
			t.Fatalf("Redirect after the taker's delete = %+v, %v", d, err)
		}
		if err := s.Create(ctx, fresh); err != nil {
			t.Fatalf("Create at the old name again: %v", err)
		}
		if n, err := s.ReleaseTakenOver(ctx, fresh.ID); err != nil || n != 1 {
			t.Fatalf("ReleaseTakenOver = %d, %v", n, err)
		}
		if _, err := s.Redirect(ctx, "alice", "site"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Redirect after the release = %v, want ErrNotFound", err)
		}

		// Renamed back to a name it had, a repo drops its own redirect.
		if err := s.Rename(ctx, r.ID, "site-two", "t3"); err != nil {
			t.Fatalf("Rename: %v", err)
		}
		if err := s.Rename(ctx, r.ID, "site-archive", "t4"); err != nil {
			t.Fatalf("Rename back: %v", err)
		}
		if _, err := s.Redirect(ctx, "alice", "site-archive"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Redirect of the name it holds again = %v, want ErrNotFound", err)
		}
		if d, err := s.Redirect(ctx, "alice", "site-two"); err != nil || d.RepoID != r.ID {
			t.Fatalf("Redirect(site-two) = %+v, %v", d, err)
		}

		// Redirects go with the repo they point at.
		if err := s.Delete(ctx, "alice", "site-archive"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Redirect(ctx, "alice", "site-two"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("Redirect after the delete = %v, want ErrNotFound", err)
		}
	})

	t.Run("Archive", func(t *testing.T) {
		ctx := context.Background()
		s := newStore(t)
		if err := s.Create(ctx, r); err != nil {
			t.Fatalf("Create: %v", err)
		}
		if err := s.SetArchived(ctx, "alice", "site", "2026-12-02T00:00:00Z", r.OwnerULID); err != nil {
			t.Fatalf("SetArchived: %v", err)
		}
		got, _ := s.Get(ctx, "alice", "site")
		if !got.Archived() || got.ArchivedBy != r.OwnerULID {
			t.Fatalf("Get after archive = %+v", got)
		}
		if err := s.SetArchived(ctx, "alice", "site", "", r.OwnerULID); err != nil {
			t.Fatalf("unarchive: %v", err)
		}
		got, _ = s.Get(ctx, "alice", "site")
		if got.Archived() || got.ArchivedBy != "" {
			t.Fatalf("Get after unarchive = %+v", got)
		}
		if err := s.SetArchived(ctx, "alice", "nope", "t", ""); !errors.Is(err, ErrNotFound) {
			t.Fatalf("SetArchived on a missing repo = %v, want ErrNotFound", err)
		}
	})
}
