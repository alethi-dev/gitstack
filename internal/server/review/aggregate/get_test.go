package aggregate

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func newDeps(t *testing.T) (Deps, string) {
	t.Helper()
	dir := repocachetest.Root(t)
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	uid, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{
		ULID: uid, Handle: "tester", DisplayName: "Tester",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	rps := registry.NewPostgresStore(sqlDB)
	if err := repotest.Create(dir, "tester", "demo"); err != nil {
		t.Fatal(err)
	}
	if err := rps.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("tester", "demo"),
		Namespace: "tester", Name: "demo", OwnerULID: uid,
		CreatedAt: "2026-05-22T00:00:00Z", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatal(err)
	}
	bare := repotest.Path(dir, "tester", "demo")
	if _, err := storetest.SaveReview(context.Background(), bare, &store.Review{
		ReviewID: "R1", Repo: "tester/demo",
		BranchName: "feat", BaseBranch: "main",
		PositionInStack: 1, Status: store.StatusOpen,
		DefaultMergeKind: "squash",
		CreatedAt:        "2026-05-22T10:00:00Z",
		AuthorULID:       uid,
	}, ""); err != nil {
		t.Fatal(err)
	}
	return Deps{Repos: rps, Users: us, RepoRoot: dir}, uid
}

func TestGetReviewReturnsAggregateWithETag(t *testing.T) {
	resetReviewAggregateCacheForTests()
	deps, callerULID := newDeps(t)
	agg, etag, err := GetReview(context.Background(), deps,
		"tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatalf("GetReview: %v", err)
	}
	if agg == nil {
		t.Fatal("nil aggregate")
	}
	if agg.ReviewID != "R1" {
		t.Errorf("ReviewID = %q; want R1", agg.ReviewID)
	}
	if etag == "" {
		t.Error("empty ETag")
	}
	if agg.Author.ULID != callerULID || agg.Author.Handle != "tester" {
		t.Errorf("Author = %+v; want resolved", agg.Author)
	}
	if agg.Reviewers == nil {
		t.Error("Reviewers is nil; want empty slice")
	}
}

func TestGetReviewUsesETagKeyedCache(t *testing.T) {
	resetReviewAggregateCacheForTests()
	t.Cleanup(resetReviewAggregateCacheForTests)
	deps, callerULID := newDeps(t)
	ctx := context.Background()
	agg1, etag1, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatalf("first GetReview: %v", err)
	}
	agg2, etag2, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatalf("second GetReview: %v", err)
	}
	if agg1 != agg2 {
		t.Fatal("second GetReview did not return cached aggregate")
	}
	if etag1 != etag2 {
		t.Fatalf("etag changed without ref changes: %q -> %q", etag1, etag2)
	}
	if got := reviewAggregateCacheSizeForTests(); got != 1 {
		t.Fatalf("cache size = %d, want 1", got)
	}
	bare := repotest.Path(deps.RepoRoot, "tester", "demo")
	if err := storetest.Mutate(ctx, bare, "R1", func(r *store.Review) error {
		r.Title = "changed title"
		return nil
	}); err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	agg3, etag3, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", callerULID)
	if err != nil {
		t.Fatalf("third GetReview: %v", err)
	}
	if agg3 == agg1 {
		t.Fatal("changed review returned old cached aggregate")
	}
	if etag3 == etag1 {
		t.Fatal("etag did not change after review metadata changed")
	}
	if agg3.Title != "changed title" {
		t.Fatalf("Title = %q, want changed title", agg3.Title)
	}
}

// hangUpAfterSnapshot is the review reads of a request whose client goes
// away while its aggregate is built: the snapshot is read, then the
// request's context is cancelled.
type hangUpAfterSnapshot struct {
	gitserver.ReviewReads
	cancel context.CancelFunc
}

func (h hangUpAfterSnapshot) Snapshot(ctx context.Context, req gitserver.SnapshotRequest) (gitserver.ReviewSnapshot, error) {
	snap, err := h.ReviewReads.Snapshot(ctx, req)
	h.cancel()
	return snap, err
}

// An aggregate built while its request was cancelled is never cached: a
// read the cancellation cut short may have failed closed (a killed git
// diff reads as a change to an owner-controlled file) or open (a policy
// script that could not run shows no checks), and a cached copy would
// show that to every later view of the review until its next push.
func TestGetReviewDoesNotCacheACancelledBuild(t *testing.T) {
	resetReviewAggregateCacheForTests()
	t.Cleanup(resetReviewAggregateCacheForTests)
	deps, callerULID := newDeps(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hangUp := deps
	hangUp.Reviews = hangUpAfterSnapshot{ReviewReads: deps.reviewReads(), cancel: cancel}
	_, _, _ = GetReview(ctx, hangUp, "tester", "demo", "R1", "", "", callerULID)
	if got := reviewAggregateCacheSizeForTests(); got != 0 {
		t.Fatalf("cache size = %d after a cancelled build; want 0", got)
	}
	if _, _, err := GetReview(context.Background(), deps, "tester", "demo", "R1", "", "", callerULID); err != nil {
		t.Fatalf("GetReview: %v", err)
	}
	if got := reviewAggregateCacheSizeForTests(); got != 1 {
		t.Fatalf("cache size = %d after a whole build; want 1", got)
	}
}

func TestGetReviewUnknownReviewMapsToSentinel(t *testing.T) {
	deps, callerULID := newDeps(t)
	_, _, err := GetReview(context.Background(), deps,
		"tester", "demo", "R999", "", "", callerULID)
	if err == nil {
		t.Fatal("err = nil; want ErrUnknownReview")
	}
	if !errors.Is(err, ErrUnknownReview) {
		t.Errorf("err = %v; want ErrUnknownReview", err)
	}
}

func TestGetReviewInvalidFilter(t *testing.T) {
	deps, callerULID := newDeps(t)
	_, _, err := GetReview(context.Background(), deps,
		"tester", "demo", "R1", "", "garbage", callerULID)
	if !errors.Is(err, ErrInvalidFilter) {
		t.Errorf("err = %v; want ErrInvalidFilter", err)
	}
}

// A grant change moves no git state, yet it changes what the caller may do,
// so the next read builds a fresh aggregate with a new ETag rather than
// serving the cached one.
func TestGetReviewRebuildsWhenAccessChanges(t *testing.T) {
	resetReviewAggregateCacheForTests()
	t.Cleanup(resetReviewAggregateCacheForTests)
	deps, ownerULID := newDeps(t)
	ctx := context.Background()
	writer, _ := ulid.New()
	if err := deps.Users.Add(ctx, users.User{ULID: writer, Handle: "wren", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	before, etag1, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", writer)
	if err != nil {
		t.Fatal(err)
	}
	if err := deps.Repos.SetGrant(ctx, "tester", "demo", writer, registry.RoleWrite, ownerULID); err != nil {
		t.Fatal(err)
	}
	after, etag2, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", writer)
	if err != nil {
		t.Fatal(err)
	}
	if after == before || etag2 == etag1 {
		t.Fatal("a grant change served the cached aggregate")
	}
	if before.Capabilities.CanLGTM || !after.Capabilities.CanLGTM {
		t.Fatalf("CanLGTM before/after the grant = %v/%v; want false/true", before.Capabilities.CanLGTM, after.Capabilities.CanLGTM)
	}
}

// Becoming a site admin moves no git state, but it changes what the
// caller may do, so an unchanged review must not serve the cached copy.
func TestGetReviewRebuildsWhenCallerBecomesAdmin(t *testing.T) {
	resetReviewAggregateCacheForTests()
	t.Cleanup(resetReviewAggregateCacheForTests)
	deps, _ := newDeps(t)
	ctx := context.Background()
	other, _ := ulid.New()
	if err := deps.Users.Add(ctx, users.User{ULID: other, Handle: "other", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	before, etag1, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", other)
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := deps.Users.SetAccess(ctx, other, users.AccessChange{Admin: &yes}); err != nil {
		t.Fatal(err)
	}
	after, etag2, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", other)
	if err != nil {
		t.Fatal(err)
	}
	if etag2 == etag1 || after == before {
		t.Fatal("becoming a site admin served the cached aggregate")
	}
	if before.Capabilities.CanSkipChecks || !after.Capabilities.CanSkipChecks {
		t.Fatalf("CanSkipChecks before/after admin = %v/%v; want false/true", before.Capabilities.CanSkipChecks, after.Capabilities.CanSkipChecks)
	}
}

// The body's capabilities are the caller's, so the ETag is too: one
// client signed in as two accounts (or signed out) must never get a 304
// onto the other account's copy.
func TestGetReviewETagDiffersPerViewer(t *testing.T) {
	resetReviewAggregateCacheForTests()
	t.Cleanup(resetReviewAggregateCacheForTests)
	deps, author := newDeps(t)
	ctx := context.Background()
	other, _ := ulid.New()
	if err := deps.Users.Add(ctx, users.User{
		ULID: other, Handle: "other", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	etags := map[string]string{}
	for _, caller := range []string{author, other, ""} {
		agg, etag, err := GetReview(ctx, deps, "tester", "demo", "R1", "", "", caller)
		if err != nil {
			t.Fatalf("GetReview(%q): %v", caller, err)
		}
		if prev, dup := etags[etag]; dup {
			t.Errorf("callers %q and %q share ETag %s (capabilities differ: %+v)", prev, caller, etag, agg.Capabilities)
		}
		etags[etag] = caller
		// The same caller again keeps its ETag.
		if _, again, _ := GetReview(ctx, deps, "tester", "demo", "R1", "", "", caller); again != etag {
			t.Errorf("caller %q: ETag moved with nothing changed: %s -> %s", caller, etag, again)
		}
	}
}

func TestCallerKeyNamesWhatCapabilitiesRead(t *testing.T) {
	base := CallerUser{ULID: "01A", Handle: "a"}
	for name, c := range map[string]CallerUser{
		"another user": {ULID: "01B", Handle: "a"},
		"site admin":   {ULID: "01A", Handle: "a", IsAdmin: true},
		"github link":  {ULID: "01A", Handle: "a", GitHubID: 7, GitHubLogin: "a-gh"},
		"anonymous":    {},
	} {
		if callerKey(c) == callerKey(base) {
			t.Errorf("%s: callerKey unchanged", name)
		}
	}
	if callerKey(CallerUser{ULID: "01A", Handle: "renamed", Name: "X"}) != callerKey(base) {
		t.Error("callerKey moved on a field capabilities never read")
	}
}
