package users

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func TestSQLiteStoreContract(t *testing.T) {
	runStoreContract(t, func(t *testing.T) Store {
		return NewSQLiteStore(dbtest.Open(t))
	})
}

// TestHandleTakenIncludesOrgNamespaces proves the handle-collision invariant
// is enforced in the user-to-org direction too: authz keys org membership by
// repo namespace, so a user handle aliasing an org handle would give org
// members access to that user's personal repos.
func TestHandleTakenIncludesOrgNamespaces(t *testing.T) {
	sqlDB := dbtest.Open(t)
	store := NewSQLiteStore(sqlDB)
	q := db.New(sqlDB)
	if err := q.InsertOrgNamespace(context.Background(), db.InsertOrgNamespaceParams{
		Handle: "acme", CreatedByULID: "creator", CreatedAt: "2026-07-10T00:00:00Z",
	}); err != nil {
		t.Fatalf("seed org: %v", err)
	}
	uid, _ := ulid.New()
	if err := store.Add(context.Background(), User{ULID: uid, Handle: "someone", CreatedAt: "2026-07-10T00:00:00Z"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if _, err := store.Create(context.Background(), NewGitHubUser(GitHubProfile{ID: 777, Login: "acme"}, "", "")); !errors.Is(err, ErrHandleTaken) {
		t.Fatalf("GitHub signup with an org-colliding handle = %v; want ErrHandleTaken", err)
	}

	// Add must enforce the same invariant (admin POST /users and dev-auth
	// minting go through it without any prior handleTaken check).
	uid2, _ := ulid.New()
	if err := store.Add(context.Background(), User{ULID: uid2, Handle: "acme", CreatedAt: "2026-07-10T00:00:00Z"}); err == nil {
		t.Fatal("Add with an org-colliding handle must fail")
	}

	// Update changing the handle onto an org handle must fail...
	got, ok := store.ByULID(context.Background(), uid)
	if !ok {
		t.Fatal("ByULID after Add")
	}
	moved := *got
	moved.Handle = "acme"
	if err := store.Update(context.Background(), moved); err == nil {
		t.Fatal("Update moving the handle onto an org handle must fail")
	}
	// ...but an Update that keeps the handle unchanged still works.
	same := *got
	same.DisplayName = "Someone Renamed"
	if err := store.Update(context.Background(), same); err != nil {
		t.Fatalf("Update with unchanged handle: %v", err)
	}
	after, _ := store.ByULID(context.Background(), uid)
	if after.Handle != "someone" || after.DisplayName != "Someone Renamed" {
		t.Fatalf("after Update: handle=%q display=%q; want someone/Someone Renamed", after.Handle, after.DisplayName)
	}
}

// TestSQLiteStoreByGitHubIDSurfacesReadErrors is the reason ByGitHubID
// returns an error: before #201's follow-up, a failed read silently
// collapsed to "not found", which the OAuth callback then treated as a
// NEW user, spending signup-throttle budget on (or refusing the login
// of) someone who already has an account.
func TestSQLiteStoreByGitHubIDSurfacesReadErrors(t *testing.T) {
	sqlDB := dbtest.Open(t)
	store := NewSQLiteStore(sqlDB)
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.ByGitHubID(context.Background(), 99); err == nil {
		t.Fatalf("ByGitHubID on a failed DB = (ok=%v, err=nil); the callback would misclassify an existing user as new", ok)
	}
}

// TestSQLiteStoreAllSurfacesReadErrors is the reason All() returns an error:
// before #175, a failed read silently collapsed to an empty slice, which the
// admin list/tree endpoints then served as a misleading 200 ("no users").
// Same DB-close injection recipe as registry's
// TestSQLiteListByNamespaceSurfacesReadErrors.
func TestSQLiteStoreAllSurfacesReadErrors(t *testing.T) {
	sqlDB := dbtest.Open(t)
	store := NewSQLiteStore(sqlDB)
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := store.All(context.Background()); err == nil {
		t.Fatalf("All on a failed DB returned nil error (got %v); admin endpoints would serve a misleading empty 200", got)
	}
}

func TestPostAsSelfRoundTrips(t *testing.T) {
	store := NewSQLiteStore(dbtest.Open(t))
	uid, err := ulid.New()
	if err != nil {
		t.Fatalf("ulid.New: %v", err)
	}
	u := User{ULID: uid, Handle: "round", CreatedAt: "2026-06-23T00:00:00Z", PostAsSelf: true}
	if err := store.Add(context.Background(), u); err != nil {
		t.Fatalf("Add: %v", err)
	}
	got, ok := store.ByULID(context.Background(), u.ULID)
	if !ok || !got.PostAsSelf {
		t.Fatalf("ByULID after Add: ok=%v PostAsSelf=%v; want true/true", ok, got.PostAsSelf)
	}
	if err := store.SetPostAsSelf(context.Background(), u.ULID, false); err != nil {
		t.Fatalf("SetPostAsSelf: %v", err)
	}
	again, _ := store.ByULID(context.Background(), u.ULID)
	if again.PostAsSelf {
		t.Fatalf("PostAsSelf after SetPostAsSelf(false) = true; want false")
	}
}

// TestChangelogSeenAtRoundTrips: a new user has no seen time, the setter
// records one, and a full-row Update (which every profile write goes
// through) leaves it alone.
func TestChangelogSeenAtRoundTrips(t *testing.T) {
	store := NewSQLiteStore(dbtest.Open(t))
	uid, err := ulid.New()
	if err != nil {
		t.Fatalf("ulid.New: %v", err)
	}
	if err := store.Add(context.Background(), User{ULID: uid, Handle: "reader", CreatedAt: "2026-06-23T00:00:00Z"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	got, _ := store.ByULID(context.Background(), uid)
	if got.ChangelogSeenAt != "" {
		t.Fatalf("new user ChangelogSeenAt = %q; want empty", got.ChangelogSeenAt)
	}
	const at = "2026-10-02T12:00:00Z"
	if err := store.SetChangelogSeenAt(context.Background(), uid, at); err != nil {
		t.Fatalf("SetChangelogSeenAt: %v", err)
	}
	got, _ = store.ByULID(context.Background(), uid)
	if got.ChangelogSeenAt != at {
		t.Fatalf("ChangelogSeenAt = %q; want %q", got.ChangelogSeenAt, at)
	}
	got.ChangelogSeenAt = ""
	got.DisplayName = "Reader"
	if err := store.Update(context.Background(), *got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	again, _ := store.ByULID(context.Background(), uid)
	if again.ChangelogSeenAt != at {
		t.Fatalf("ChangelogSeenAt after Update = %q; want %q", again.ChangelogSeenAt, at)
	}
	if err := store.SetChangelogSeenAt(context.Background(), "missing", at); err != ErrNotFound {
		t.Fatalf("SetChangelogSeenAt(missing) = %v; want ErrNotFound", err)
	}
}

// TestGitHubPRQueueRoundTrips: a new user reads the default mode, the setter
// records a choice, a full-row Update leaves it alone, and an unknown mode
// or a missing user is refused.
func TestGitHubPRQueueRoundTrips(t *testing.T) {
	store := NewSQLiteStore(dbtest.Open(t))
	uid, err := ulid.New()
	if err != nil {
		t.Fatalf("ulid.New: %v", err)
	}
	if err := store.Add(context.Background(), User{ULID: uid, Handle: "reviewer", CreatedAt: "2026-06-23T00:00:00Z"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	got, _ := store.ByULID(context.Background(), uid)
	if got.GitHubPRQueue != "" || got.PRQueue() != PRQueueUntilApproved {
		t.Fatalf("new user = %q / %q; want empty / %q", got.GitHubPRQueue, got.PRQueue(), PRQueueUntilApproved)
	}
	if err := store.SetGitHubPRQueue(context.Background(), uid, PRQueueWhileRequested); err != nil {
		t.Fatalf("SetGitHubPRQueue: %v", err)
	}
	got, _ = store.ByULID(context.Background(), uid)
	if got.PRQueue() != PRQueueWhileRequested {
		t.Fatalf("PRQueue = %q; want %q", got.PRQueue(), PRQueueWhileRequested)
	}
	got.GitHubPRQueue = ""
	got.DisplayName = "Reviewer"
	if err := store.Update(context.Background(), *got); err != nil {
		t.Fatalf("Update: %v", err)
	}
	again, _ := store.ByULID(context.Background(), uid)
	if again.PRQueue() != PRQueueWhileRequested {
		t.Fatalf("PRQueue after Update = %q; want %q", again.PRQueue(), PRQueueWhileRequested)
	}
	if err := store.SetGitHubPRQueue(context.Background(), uid, "forever"); err == nil {
		t.Fatal("SetGitHubPRQueue(forever) = nil; want an error")
	}
	if err := store.SetGitHubPRQueue(context.Background(), "missing", PRQueueAuthorResponds); err != ErrNotFound {
		t.Fatalf("SetGitHubPRQueue(missing) = %v; want ErrNotFound", err)
	}
}
