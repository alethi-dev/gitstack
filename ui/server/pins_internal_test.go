package server

import (
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestPinnedRecsKeepsPinOrderAndDropsUnknown(t *testing.T) {
	t.Parallel()
	recs := []registry.Repo{
		{ID: "A", Namespace: "alice", Name: "api"},
		{ID: "B", Namespace: "alice", Name: "blog"},
		{ID: "C", Namespace: "acme", Name: "cli"},
	}
	got := pinnedRecs([]string{"C", "GONE", "A"}, recs)
	var names []string
	for _, r := range got {
		names = append(names, r.QualifiedName())
	}
	if want := []string{"acme/cli", "alice/api"}; !slices.Equal(names, want) {
		t.Fatalf("pinnedRecs = %v; want %v", names, want)
	}
}

func TestPinAttentionTakesTheMostUrgentStackThatNeedsTheOwner(t *testing.T) {
	t.Parallel()
	entry := []views.RepoHomeReview{{ReviewID: "R1"}}
	at := func(h int) time.Time { return time.Date(2026, 10, 1, h, 0, 0, 0, time.UTC) }
	stack := func(branch, status string, h int) stackView {
		return stackView{Branch: branch, Status: status, At: at(h), Entries: entry}
	}
	for _, tt := range []struct {
		name   string
		stacks []stackView // in chip order, as evaluateDashboardRepo sorts them
		want   string      // branch, "" for none
	}{
		{"needs review beats failing and ready", []stackView{
			stack("you", stackStatusNeedsYou, 1), stack("fail", stackStatusFailing, 5), stack("ready", stackStatusReady, 9),
		}, "you"},
		{"failing beats ready, skipping running and in review", []stackView{
			stack("fail", stackStatusFailing, 1), stack("run", stackStatusPending, 5), stack("rev", stackStatusReview, 6), stack("ready", stackStatusReady, 9),
		}, "fail"},
		{"ties go to the most recently updated", []stackView{
			stack("newer", stackStatusReady, 9), stack("older", stackStatusReady, 1),
		}, "newer"},
		{"stacks that wait on others take nothing", []stackView{
			stack("run", stackStatusPending, 5), stack("rev", stackStatusReview, 6),
		}, ""},
		{"no stacks", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := pinAttention(tt.stacks)
			if tt.want == "" {
				if ok {
					t.Fatalf("pinAttention = %q; want none", got.Branch)
				}
				return
			}
			if !ok || got.Branch != tt.want {
				t.Fatalf("pinAttention = %q, %v; want %q", got.Branch, ok, tt.want)
			}
		})
	}
}

func TestLastLandedPicksTheNewestLanding(t *testing.T) {
	t.Parallel()
	at := func(h int) time.Time { return time.Date(2026, 10, 1, h, 0, 0, 0, time.UTC) }
	idx := []navReviewEntry{
		{ReviewID: "R1", num: 1, Status: store.StatusLanded, LandedAt: at(1)},
		{ReviewID: "R4", num: 4, Status: store.StatusOpen},
		{ReviewID: "R2", num: 2, Status: store.StatusLanded, LandedAt: at(5)},
		{ReviewID: "R3", num: 3, Status: store.StatusLanded, LandedAt: at(5)},
		{ReviewID: "R5", num: 5, Status: store.StatusAbandoned},
	}
	got, ok := lastLanded(idx)
	if !ok || got.ReviewID != "R3" {
		t.Fatalf("lastLanded = %q, %v; want R3 (the top of the newest batch)", got.ReviewID, ok)
	}
	if _, ok := lastLanded(idx[1:2]); ok {
		t.Fatalf("lastLanded with nothing landed reported a landing")
	}
}

func TestPinnedTile(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	rec := &registry.Repo{
		ID: "A", Namespace: "acme", Name: "web", Visibility: registry.VisibilityPrivate,
		GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "web", InstallationID: 1, Public: true, Stars: 128},
	}
	facts := &repoFacts{
		LastPush: now.Add(-2 * time.Hour),
		Stacks:   []stackFacts{{Reviews: make([]*store.Review, 2)}, {Reviews: make([]*store.Review, 1)}},
	}
	landed := &navReviewEntry{ReviewID: "R7", Title: "ship it", Status: store.StatusLanded, LandedAt: now.Add(-26 * time.Hour), PRNumber: "12"}
	attention := &stackView{
		Branch: "feat", Status: stackStatusFailing, URL: "/acme/web/reviews/R8",
		Entries: []views.RepoHomeReview{{ReviewID: "R8", Title: "top", CheckState: "failure"}},
	}

	tile := pinnedTile(rec, "alice", facts, landed, attention, now)
	if tile.Name != "acme/web" || tile.URL != "/acme/web" || !tile.Private || tile.Stars != 128 {
		t.Errorf("tile head = %q %q private=%v stars=%d", tile.Name, tile.URL, tile.Private, tile.Stars)
	}
	if tile.OpenReviews != 3 || tile.LastPush != "2h ago" {
		t.Errorf("tile foot = %d reviews, %q", tile.OpenReviews, tile.LastPush)
	}
	if l := tile.Landed; l == nil || l.Review.ReviewID != "R7" || l.Review.URL != "/acme/web/reviews/R7" || l.Age != "1d" || l.Review.PRNumber != "12" {
		t.Errorf("tile landed = %+v", tile.Landed)
	}
	if a := tile.Attention; a == nil || a.Status != stackStatusFailing || a.URL != "/acme/web/reviews/R8" || len(a.Stack.Reviews) != 1 {
		t.Errorf("tile attention = %+v", tile.Attention)
	}

	// In its own namespace a repo goes by its bare name; no facts, landing
	// or stack leave the tile's parts empty.
	bare := pinnedTile(rec, "acme", nil, nil, nil, now)
	if bare.Name != "web" || bare.LastPush != "" || bare.OpenReviews != 0 || bare.Landed != nil || bare.Attention != nil {
		t.Errorf("bare tile = %+v", bare)
	}
}

func TestPinChoicesListPinsFirstThenByLastPush(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	entry := func(id, ns, name string, pushedHoursAgo int) dashboardRepoEntry {
		return dashboardRepoEntry{
			Rec:      registry.Repo{ID: id, Namespace: ns, Name: name, Visibility: registry.VisibilityPublic},
			LastPush: now.Add(-time.Duration(pushedHoursAgo) * time.Hour),
		}
	}
	entries := []dashboardRepoEntry{
		entry("A", "alice", "api", 5), entry("B", "alice", "blog", 1),
		entry("C", "acme", "cli", 3), entry("D", "alice", "docs", 9),
	}
	pinned := []registry.Repo{entries[3].Rec, entries[0].Rec}
	got := pinChoices(entries, pinned, "alice")
	var names []string
	for _, c := range got {
		mark := ""
		if c.Pinned {
			mark = "*"
		}
		names = append(names, mark+c.Name)
	}
	if want := []string{"*docs", "*api", "blog", "acme/cli"}; !slices.Equal(names, want) {
		t.Fatalf("pinChoices = %v; want %v", names, want)
	}
}
