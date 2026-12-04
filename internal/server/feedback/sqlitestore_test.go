package feedback

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func itemIDs(items []Item) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return out
}

func newSQLite(t *testing.T) *SQLiteStore {
	t.Helper()
	return NewSQLiteStore(dbtest.Open(t))
}

func TestSQLiteCreateGetList(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	a, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "first", Details: "d", AuthorULID: author})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	s.SetNow(func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) })
	b, err := s.Create(context.Background(), CreateInput{Kind: KindFeature, Title: "second", AuthorULID: author})
	if err != nil {
		t.Fatalf("Create 2: %v", err)
	}

	got, ok := s.Get(context.Background(), a.ID)
	if !ok || got.Title != "first" || got.Kind != KindBug {
		t.Errorf("Get = (%+v, %v)", got, ok)
	}
	list := s.List(context.Background())
	if len(list) != 2 {
		t.Fatalf("List len = %d; want 2", len(list))
	}
	if list[0].ID != b.ID {
		t.Errorf("List not newest-first: [0]=%s want %s", list[0].ID, b.ID)
	}
}

// TestSQLiteCreateStoresDebugContext pins that the build, browser and gs
// version round-trip, normalized to one capped line each.
func TestSQLiteCreateStoresDebugContext(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	ua := "Mozilla/5.0 (Macintosh) Chrome/129.0 " + strings.Repeat("x", MaxUserAgentLen)
	item, err := s.Create(context.Background(), CreateInput{
		Kind: KindBug, Title: "broken", AuthorULID: author, Page: "/acme/api/stacks",
		Build: " 2026.10.02-01ad601 ", UserAgent: ua, GSVersion: "0.7.1\nInjected: yes",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, ok := s.Get(context.Background(), item.ID)
	if !ok {
		t.Fatal("Get: missing")
	}
	if got.Build != "2026.10.02-01ad601" || got.Page != "/acme/api/stacks" {
		t.Errorf("build/page = %q/%q", got.Build, got.Page)
	}
	if len(got.UserAgent) != MaxUserAgentLen || !strings.HasPrefix(got.UserAgent, "Mozilla/5.0") {
		t.Errorf("user agent = %d chars %q, want capped at %d", len(got.UserAgent), got.UserAgent[:20], MaxUserAgentLen)
	}
	if got.GSVersion != "" {
		t.Errorf("multi-line gs version stored as %q, want dropped", got.GSVersion)
	}
}

func TestSQLiteUpvote(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	voter, _ := ulid.New()
	feat, err := s.Create(context.Background(), CreateInput{Kind: KindFeature, Title: "feat", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	bug, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "bug", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	publicBug, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "public bug", AuthorULID: author, Visibility: VisibilityPublic})
	if err != nil {
		t.Fatal(err)
	}

	item, err := s.Upvote(context.Background(), feat.ID, voter)
	if err != nil || item.VoteCount() != 1 {
		t.Errorf("Upvote = (%+v, %v); want 1 vote", item, err)
	}
	// Idempotent.
	item, err = s.Upvote(context.Background(), feat.ID, voter)
	if err != nil || item.VoteCount() != 1 {
		t.Errorf("repeat Upvote = (%+v, %v); want still 1 vote", item, err)
	}
	// Any public item takes votes, bugs included; a private one never does.
	if item, err := s.Upvote(context.Background(), publicBug.ID, voter); err != nil || item.VoteCount() != 1 {
		t.Errorf("Upvote(public bug) = (%+v, %v); want 1 vote", item, err)
	}
	if _, err := s.Upvote(context.Background(), bug.ID, voter); !errors.Is(err, ErrPublicVotesOnly) {
		t.Errorf("Upvote(private bug) err = %v; want ErrPublicVotesOnly", err)
	}
	if got, _ := s.Get(context.Background(), bug.ID); got.VoteCount() != 0 {
		t.Errorf("private bug votes = %d; want 0", got.VoteCount())
	}
	if _, err := s.Upvote(context.Background(), "01J000000000000000000000ZZ", voter); !errors.Is(err, ErrNotFound) {
		t.Errorf("Upvote(missing) err = %v; want ErrNotFound", err)
	}
	if _, err := s.Upvote(context.Background(), feat.ID, "not-a-ulid"); !errors.Is(err, ErrVoterRequired) {
		t.Errorf("Upvote(bad voter) err = %v; want ErrVoterRequired", err)
	}
}

func TestSQLiteUnvote(t *testing.T) {
	s := newSQLite(t)
	ctx := context.Background()
	author, _ := ulid.New()
	voter, _ := ulid.New()
	other, _ := ulid.New()
	feat, err := s.Create(ctx, CreateInput{Kind: KindFeature, Title: "feat", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	private, err := s.Create(ctx, CreateInput{Kind: KindBug, Title: "private bug", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{voter, other} {
		if _, err := s.Upvote(ctx, feat.ID, v); err != nil {
			t.Fatal(err)
		}
	}

	item, err := s.Unvote(ctx, feat.ID, voter)
	if err != nil || item.VoteCount() != 1 || item.VoterULIDs[0] != other {
		t.Fatalf("Unvote = (%+v, %v); want only the other vote left", item, err)
	}
	// Idempotent: taking back a vote that is already gone, or never was.
	item, err = s.Unvote(ctx, feat.ID, voter)
	if err != nil || item.VoteCount() != 1 {
		t.Errorf("repeat Unvote = (%+v, %v); want still 1 vote", item, err)
	}
	// Voting again after taking it back counts again.
	if item, err := s.Upvote(ctx, feat.ID, voter); err != nil || item.VoteCount() != 2 {
		t.Errorf("re-Upvote = (%+v, %v); want 2 votes", item, err)
	}
	if _, err := s.Unvote(ctx, private.ID, voter); !errors.Is(err, ErrPublicVotesOnly) {
		t.Errorf("Unvote(private) err = %v; want ErrPublicVotesOnly", err)
	}
	if _, err := s.Unvote(ctx, "01J000000000000000000000ZZ", voter); !errors.Is(err, ErrNotFound) {
		t.Errorf("Unvote(missing) err = %v; want ErrNotFound", err)
	}
	if _, err := s.Unvote(ctx, feat.ID, "not-a-ulid"); !errors.Is(err, ErrVoterRequired) {
		t.Errorf("Unvote(bad voter) err = %v; want ErrVoterRequired", err)
	}
}

func TestSQLiteCreateStoresScreenshot(t *testing.T) {
	s := NewSQLiteStore(dbtest.Open(t))
	author, _ := ulid.New()
	item, err := s.Create(context.Background(), CreateInput{
		Kind: KindBug, Title: "shot", AuthorULID: author,
		Screenshot: &ScreenshotInput{MIME: "image/png", Bytes: []byte("png-bytes")},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if item.Screenshot != item.ID+".png" {
		t.Errorf("Screenshot = %q; want %s.png", item.Screenshot, item.ID)
	}
	mime, body, err := s.Screenshot(context.Background(), item.ID)
	if err != nil || mime != "image/png" || string(body) != "png-bytes" {
		t.Errorf("Screenshot = (%q, %q, %v); want image/png png-bytes", mime, body, err)
	}
	plain, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "no shot", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Screenshot(context.Background(), plain.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("Screenshot of an item with none = %v; want ErrNotFound", err)
	}
}

func TestSQLiteRespond(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	admin, _ := ulid.New()
	item, err := s.Create(context.Background(), CreateInput{Kind: KindFeature, Title: "feat", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	s.SetNow(func() time.Time { return time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) })

	got, err := s.Respond(context.Background(), item.ID, RespondInput{Response: " shipped in alpha ", ResponderULID: admin})
	if err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if got.Response != "shipped in alpha" || got.ResponderULID != admin || got.RespondedAt != "2030-01-02T03:04:05Z" {
		t.Fatalf("response fields = %+v", got)
	}
	got, ok := s.Get(context.Background(), item.ID)
	if !ok || got.Response != "shipped in alpha" {
		t.Fatalf("Get after Respond = (%+v, %v)", got, ok)
	}
	if _, err := s.Respond(context.Background(), "01J000000000000000000000ZZ", RespondInput{Response: "x", ResponderULID: admin}); !errors.Is(err, ErrNotFound) {
		t.Errorf("Respond(missing) err = %v; want ErrNotFound", err)
	}
	if _, err := s.Respond(context.Background(), item.ID, RespondInput{Response: " ", ResponderULID: admin}); !errors.Is(err, ErrResponseRequired) {
		t.Errorf("Respond(empty) err = %v; want ErrResponseRequired", err)
	}
	if _, err := s.Respond(context.Background(), item.ID, RespondInput{Response: "x"}); !errors.Is(err, ErrResponderRequired) {
		t.Errorf("Respond(no responder) err = %v; want ErrResponderRequired", err)
	}
}

func TestSQLiteDelete(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewSQLiteStore(sqlDB)
	author, _ := ulid.New()
	voter, _ := ulid.New()
	item, err := s.Create(context.Background(), CreateInput{
		Kind: KindFeature, Title: "feat", AuthorULID: author,
		Screenshot: &ScreenshotInput{MIME: "image/png", Bytes: []byte("png-bytes")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upvote(context.Background(), item.ID, voter); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(context.Background(), item.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := s.Get(context.Background(), item.ID); ok {
		t.Fatalf("deleted item still returned")
	}
	if _, err := db.New(sqlDB).GetFeedbackScreenshot(context.Background(), item.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("screenshot after delete err = %v; want no row", err)
	}
	if err := s.Delete(context.Background(), item.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete missing err = %v; want ErrNotFound", err)
	}
}

func TestSQLiteSetStatus(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	item, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "bug", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	// New items default to open.
	if got, _ := s.Get(context.Background(), item.ID); got.Status != StatusOpen {
		t.Fatalf("new item Status = %q; want %q", got.Status, StatusOpen)
	}
	if err := s.SetStatus(context.Background(), item.ID, StatusResolved); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if got, _ := s.Get(context.Background(), item.ID); got.Status != StatusResolved {
		t.Fatalf("Status after SetStatus = %q; want %q", got.Status, StatusResolved)
	}
	// Round-trip back to open.
	if err := s.SetStatus(context.Background(), item.ID, StatusOpen); err != nil {
		t.Fatalf("SetStatus back to open: %v", err)
	}
	if got, _ := s.Get(context.Background(), item.ID); got.Status != StatusOpen {
		t.Fatalf("Status after reopen = %q; want %q", got.Status, StatusOpen)
	}
	// Invalid status is rejected before touching the row.
	if err := s.SetStatus(context.Background(), item.ID, "weird"); !errors.Is(err, ErrInvalidStatus) {
		t.Errorf("SetStatus(weird) err = %v; want ErrInvalidStatus", err)
	}
	// Unknown id.
	if err := s.SetStatus(context.Background(), "01J000000000000000000000ZZ", StatusOpen); !errors.Is(err, ErrNotFound) {
		t.Errorf("SetStatus(missing) err = %v; want ErrNotFound", err)
	}
}

func TestSQLiteArchiveRestore(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	keep, err := s.Create(context.Background(), CreateInput{Kind: KindFeature, Title: "keep", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	gone, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "gone", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	// Resolve the item we will archive, to prove status survives archive+restore.
	if err := s.SetStatus(context.Background(), gone.ID, StatusResolved); err != nil {
		t.Fatal(err)
	}

	s.SetNow(func() time.Time { return time.Date(2030, 5, 6, 7, 8, 9, 0, time.UTC) })
	if err := s.Archive(context.Background(), gone.ID); err != nil {
		t.Fatalf("Archive: %v", err)
	}

	// List excludes the archived item.
	list := s.List(context.Background())
	if len(list) != 1 || list[0].ID != keep.ID {
		t.Fatalf("List after archive = %v; want only %s", itemIDs(list), keep.ID)
	}
	// ListArchived returns only the archived item, stamped with the timestamp.
	arch := s.ListArchived(context.Background())
	if len(arch) != 1 || arch[0].ID != gone.ID {
		t.Fatalf("ListArchived = %v; want only %s", itemIDs(arch), gone.ID)
	}
	if arch[0].ArchivedAt != "2030-05-06T07:08:09Z" {
		t.Fatalf("ArchivedAt = %q; want 2030-05-06T07:08:09Z", arch[0].ArchivedAt)
	}
	// Get still returns an archived item (unlike List).
	got, ok := s.Get(context.Background(), gone.ID)
	if !ok || got.ArchivedAt == "" {
		t.Fatalf("Get(archived) = (%+v, %v); want the archived item", got, ok)
	}

	// Restore returns it to List with its prior status preserved.
	if err := s.Restore(context.Background(), gone.ID); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	got, ok = s.Get(context.Background(), gone.ID)
	if !ok || got.ArchivedAt != "" || got.Status != StatusResolved {
		t.Fatalf("Get after Restore = (%+v, %v); want active + resolved", got, ok)
	}
	if len(s.List(context.Background())) != 2 {
		t.Fatalf("List after restore len = %d; want 2", len(s.List(context.Background())))
	}
	if len(s.ListArchived(context.Background())) != 0 {
		t.Fatalf("ListArchived after restore len = %d; want 0", len(s.ListArchived(context.Background())))
	}

	// Unknown ids.
	if err := s.Archive(context.Background(), "01J000000000000000000000ZZ"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Archive(missing) err = %v; want ErrNotFound", err)
	}
	if err := s.Restore(context.Background(), "01J000000000000000000000ZZ"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Restore(missing) err = %v; want ErrNotFound", err)
	}
}

func TestSQLiteDeletePurgesVotes(t *testing.T) {
	sqlDB := dbtest.Open(t)
	s := NewSQLiteStore(sqlDB)
	q := db.New(sqlDB)
	author, _ := ulid.New()
	voter, _ := ulid.New()
	item, err := s.Create(context.Background(), CreateInput{Kind: KindFeature, Title: "feat", AuthorULID: author})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Upvote(context.Background(), item.ID, voter); err != nil {
		t.Fatal(err)
	}
	votes, err := q.ListAllFeedbackVotes(context.Background())
	if err != nil || len(votes) != 1 {
		t.Fatalf("votes before delete = (%d, %v); want 1", len(votes), err)
	}

	if err := s.Delete(context.Background(), item.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	// The row is hard-purged, not soft-archived.
	if _, ok := s.Get(context.Background(), item.ID); ok {
		t.Fatalf("row survived hard delete")
	}
	if len(s.ListArchived(context.Background())) != 0 {
		t.Fatalf("hard-deleted item leaked into ListArchived")
	}
	// Votes cascade with the parent row.
	votes, err = q.ListAllFeedbackVotes(context.Background())
	if err != nil || len(votes) != 0 {
		t.Fatalf("votes after delete = (%d, %v); want 0 (cascade)", len(votes), err)
	}
}

func TestSQLiteCreateValidates(t *testing.T) {
	s := newSQLite(t)
	if _, err := s.Create(context.Background(), CreateInput{Kind: "weird", Title: "x"}); !errors.Is(err, ErrInvalidKind) {
		t.Errorf("invalid kind err = %v", err)
	}
	if _, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "  "}); !errors.Is(err, ErrTitleRequired) {
		t.Errorf("empty title err = %v", err)
	}
}

func TestSQLiteCreateVisibility(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	cases := []struct {
		name string
		kind Kind
		ask  string
		want string
	}{
		{"feature is always public", KindFeature, "", VisibilityPublic},
		{"feature ignores a private ask", KindFeature, VisibilityPrivate, VisibilityPublic},
		{"bug defaults private", KindBug, "", VisibilityPrivate},
		{"bug may be public", KindBug, " Public ", VisibilityPublic},
		{"bug may be private", KindBug, VisibilityPrivate, VisibilityPrivate},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item, err := s.Create(context.Background(), CreateInput{Kind: tc.kind, Title: tc.name, AuthorULID: author, Visibility: tc.ask})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if item.Visibility != tc.want {
				t.Errorf("Create visibility = %q; want %q", item.Visibility, tc.want)
			}
			got, _ := s.Get(context.Background(), item.ID)
			if got.Visibility != tc.want || got.IsPublic() != (tc.want == VisibilityPublic) {
				t.Errorf("stored visibility = %q (public %v); want %q", got.Visibility, got.IsPublic(), tc.want)
			}
		})
	}
	if _, err := s.Create(context.Background(), CreateInput{Kind: KindBug, Title: "x", Visibility: "team"}); !errors.Is(err, ErrInvalidVisibility) {
		t.Errorf("unknown visibility err = %v; want ErrInvalidVisibility", err)
	}
	// List carries visibility, so the board can filter to public items.
	public := 0
	for _, item := range s.List(context.Background()) {
		if item.IsPublic() {
			public++
		}
	}
	if public != 3 {
		t.Errorf("public items in List = %d; want 3", public)
	}
}

func TestSQLiteCreateComposesDetails(t *testing.T) {
	s := newSQLite(t)
	author, _ := ulid.New()
	item, err := s.Create(context.Background(), CreateInput{
		Kind: KindBug, Title: "t", AuthorULID: author,
		Details: "It broke.", DetailsExtra: "It works.",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if got, _ := s.Get(context.Background(), item.ID); got.Details != "It broke.\n\nExpected: It works." {
		t.Errorf("stored details = %q", got.Details)
	}
	// The limit applies to the composed text: two answers that each fit
	// can still overflow together.
	half := strings.Repeat("x", MaxDetailsLen/2)
	if _, err := s.Create(context.Background(), CreateInput{
		Kind: KindBug, Title: "t", AuthorULID: author, Details: half, DetailsExtra: half,
	}); !errors.Is(err, ErrDetailsTooLong) {
		t.Errorf("overlong composed details err = %v; want ErrDetailsTooLong", err)
	}
}
