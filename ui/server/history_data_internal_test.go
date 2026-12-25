package server

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

func landed(id, branch string, pos int, at, landID string) landedEntry {
	t, _ := time.Parse(time.RFC3339, at)
	return landedEntry{At: t, Rev: &store.Review{
		ReviewID: id, BranchName: branch, BaseBranch: "main", PositionInStack: pos,
		Status: store.StatusLanded, LandedAt: at, LandID: landID,
		LandedCommitSHA: "0123456789abcdef0123456789abcdef0123456" + strconv.Itoa(pos%10),
	}}
}

func groupIDs(es []landedEntry) [][]string {
	var out [][]string
	for _, g := range collectGroups(es) {
		var ids []string
		for _, e := range g.Entries {
			ids = append(ids, e.Rev.ReviewID)
		}
		out = append(out, ids)
	}
	return out
}

func TestHistoryGroupsByLandID(t *testing.T) {
	t.Parallel()
	es := []landedEntry{
		landed("R1", "a", 1, "2026-09-26T10:00:00Z", "L1"),
		landed("R2", "a", 2, "2026-09-26T10:00:00Z", "L1"),
		// Same stack, landed separately a minute later.
		landed("R3", "a", 3, "2026-09-26T10:01:00Z", "L2"),
		// Another stack landed in the same second as L1.
		landed("R9", "b", 1, "2026-09-26T10:00:00Z", "L0"),
	}
	sortLanded(es)
	groupLanded(es)
	got := groupIDs(es)
	want := [][]string{{"R3"}, {"R2", "R1"}, {"R9"}}
	if len(got) != len(want) {
		t.Fatalf("groups = %v, want %v", got, want)
	}
	for i := range want {
		if len(got[i]) != len(want[i]) {
			t.Fatalf("groups = %v, want %v", got, want)
		}
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				t.Fatalf("groups = %v, want %v", got, want)
			}
		}
	}
}

// TestHistoryGroupsLegacyByBranchAndTime pins the fallback for reviews landed
// before land ids: same stack branch within a few seconds is one land.
func TestHistoryGroupsLegacyByBranchAndTime(t *testing.T) {
	t.Parallel()
	es := []landedEntry{
		landed("R1", "a", 1, "2026-09-26T10:00:00Z", ""),
		landed("R2", "a", 2, "2026-09-26T10:00:02Z", ""),
		landed("R3", "a", 3, "2026-09-26T10:05:00Z", ""), // later land, same stack
		landed("R4", "b", 1, "2026-09-26T10:00:01Z", ""), // other stack, same moment
	}
	sortLanded(es)
	groupLanded(es)
	got := groupIDs(es)
	if len(got) != 3 || len(got[0]) != 1 || got[0][0] != "R3" {
		t.Fatalf("groups = %v, want [R3] then R2+R1 and R4 apart", got)
	}
	var together []string
	for _, g := range got[1:] {
		if len(g) == 2 {
			together = g
		}
	}
	if len(together) != 2 || together[0] != "R2" || together[1] != "R1" {
		t.Fatalf("groups = %v, want R2,R1 joined", got)
	}
}

func TestHistoryDayLabels(t *testing.T) {
	t.Parallel()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	c := historyClock{Now: time.Date(2026, 9, 26, 12, 0, 0, 0, loc), Loc: loc}
	cases := []struct {
		at          time.Time
		label, date string
	}{
		{time.Date(2026, 9, 26, 1, 0, 0, 0, loc), "Today", "Saturday, Sep 26"},
		// 02:00 UTC on the 26th is still the 25th in New York.
		{time.Date(2026, 9, 26, 2, 0, 0, 0, time.UTC), "Yesterday", "Friday, Sep 25"},
		{time.Date(2026, 9, 20, 9, 0, 0, 0, loc), "Sep 20", "Sunday"},
		{time.Date(2025, 12, 31, 9, 0, 0, 0, loc), "Dec 31, 2025", "Wednesday"},
	}
	for _, tc := range cases {
		label, date := historyDayLabels(tc.at, c)
		if label != tc.label || date != tc.date {
			t.Errorf("historyDayLabels(%v) = %q, %q; want %q, %q", tc.at, label, date, tc.label, tc.date)
		}
	}
}

func TestHistoryBuckets(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 9, 26, 3, 50, 0, 0, time.UTC)
	got := historyBuckets([]time.Time{base, base.Add(5 * time.Minute), base.Add(20 * time.Minute), {}})
	b0 := base.Unix() / 900
	want := strconv.FormatInt(b0, 36) + ":2," + strconv.FormatInt(b0+1, 36) + ":1"
	if got != want {
		t.Fatalf("historyBuckets = %q, want %q", got, want)
	}
}

func TestBuildHistoryReviewsRailsCollapseAndPages(t *testing.T) {
	t.Parallel()
	var es []landedEntry
	// One land of 7 reviews, then 60 single lands on earlier days.
	for i := 1; i <= 7; i++ {
		es = append(es, landed("R"+strconv.Itoa(100+i), "big", i, "2026-09-26T11:00:00Z", "BIG"))
	}
	for i := 1; i <= 60; i++ {
		at := time.Date(2026, 9, 25, 23, 0, 0, 0, time.UTC).Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		es = append(es, landed("R"+strconv.Itoa(i), "s"+strconv.Itoa(i), 1, at, "S"+strconv.Itoa(i)))
	}
	sortLanded(es)
	groupLanded(es)
	c := historyClock{Now: time.Date(2026, 9, 26, 12, 0, 0, 0, time.UTC), Loc: time.UTC}
	people := newHistoryPeople(nil)
	days, total, more, buckets := buildHistoryReviews(context.Background(), "dev", "sandbox", es, historyReviewsQuery{Collapse: true}, people, c)
	if total != 67 || buckets == "" {
		t.Fatalf("total = %d buckets %q, want 67 and buckets", total, buckets)
	}
	if len(days) != 2 || days[0].Label != "Today" || days[0].Summary != "7 landed" || days[1].Summary != "60 landed" {
		t.Fatalf("days = %+v", days)
	}
	big := days[0].Groups[0]
	if !big.Together() || big.MoreCount != 3 || big.Rows[0].Rail != views.HistoryRailMiddle ||
		big.Rows[3].Rail != views.HistoryRailMiddle || big.Rows[6].Rail != views.HistoryRailBottom {
		t.Fatalf("big group = %+v", big)
	}
	if big.Rows[0].ReviewID != "R107" || big.Rows[0].Time != "" || !big.Rows[4].Extra || big.Rows[3].Extra {
		t.Fatalf("big group rows = %+v", big.Rows)
	}
	// The caption opens the stack at its top review.
	if big.StackURL != "/dev/sandbox/reviews/R107" {
		t.Errorf("big group StackURL = %q, want the top review R107", big.StackURL)
	}
	solo := days[1].Groups[0]
	if solo.Together() || solo.Rows[0].Rail != views.HistoryRailSolo || solo.Rows[0].Time != "22:59" || solo.Rows[0].At != "2026-09-25T22:59:00Z" {
		t.Fatalf("solo group = %+v", solo)
	}
	// Page one stops before the group that would pass the page size.
	shown := 0
	for _, d := range days {
		for _, g := range d.Groups {
			shown += len(g.Rows)
		}
	}
	if shown != 60 || more == "" {
		t.Fatalf("page one shows %d reviews, more=%q; want 60 and a next page", shown, more)
	}
	// Page two continues Yesterday without repeating its header.
	next, _, more2, _ := buildHistoryReviews(context.Background(), "dev", "sandbox", es, historyReviewsQuery{Offset: 54, Collapse: true}, people, c)
	if len(next) != 1 || !next[0].Continued || more2 != "" {
		t.Fatalf("page two = %+v more=%q", next, more2)
	}
}

func TestHistoryPeopleLabels(t *testing.T) {
	t.Parallel()
	p := newHistoryPeople(nil)
	if got := p.Person(context.Background(), ""); got.Handle != "" {
		t.Fatalf("empty ulid = %+v, want the - cell", got)
	}
	if got := p.Person(context.Background(), refs.AutomergeULID); !got.Automerge || got.Handle != "automerge" {
		t.Fatalf("automerge = %+v", got)
	}
}

// A review mirrored from a GitHub PR credits the PR's author, not the
// server's bot: the account linked to that GitHub login when there is one,
// else the login with the avatar GitHub sent, looked up once per login.
func TestHistoryPeopleAuthorOfPRSyncedReview(t *testing.T) {
	t.Parallel()
	us := users.NewPostgresStore(dbtest.Open(t))
	const joel = "01HX0000000000000000000000"
	if err := us.Add(context.Background(), users.User{ULID: joel, Handle: "joel", GitHubLogin: "Grindlemire", GitHubAvatarURL: "https://avatars.example/joel"}); err != nil {
		t.Fatal(err)
	}
	p := newHistoryPeople(us)
	var lookups []string
	p.prAvatar = func(repo, reviewID string) string {
		lookups = append(lookups, repo+" "+reviewID)
		return "https://avatars.example/actions"
	}
	pr := func(id, login string) *store.Review {
		return &store.Review{ReviewID: id, Repo: "joel/dotfiles", AuthorULID: refs.SystemULID, Origin: "github-pr", OriginAuthor: login}
	}

	want := views.HistoryPerson{Handle: "joel", AvatarURL: "https://avatars.example/joel"}
	if got := p.Author(context.Background(), &store.Review{AuthorULID: joel}); got != want {
		t.Errorf("native review = %+v, want %+v", got, want)
	}
	if got := p.Author(context.Background(), pr("R1", "grindlemire")); got != want {
		t.Errorf("PR by a linked login = %+v, want %+v", got, want)
	}
	bot := views.HistoryPerson{Handle: "github-actions[bot]", AvatarURL: "https://avatars.example/actions"}
	for _, id := range []string{"R5", "R6"} {
		if got := p.Author(context.Background(), pr(id, "github-actions[bot]")); got != bot {
			t.Errorf("PR %s by an unlinked login = %+v, want %+v", id, got, bot)
		}
	}
	if len(lookups) != 1 || lookups[0] != "joel/dotfiles R5" {
		t.Errorf("PR avatar lookups = %v, want one for R5", lookups)
	}
	if got := p.Author(context.Background(), pr("R2", "gitstack")); got.Handle != "gitstack" || got.AvatarURL == "" {
		t.Errorf("PR by a login named like the bot = %+v", got)
	}
	if got := p.Author(context.Background(), nil); got != (views.HistoryPerson{}) {
		t.Errorf("nil review = %+v, want the - cell", got)
	}
}

// A PR recorded with its author's GitHub id credits the account linked to
// that id, never another account that holds the login now: GitHub hands a
// login to someone else after a rename or a deletion. The login decides
// only for a PR recorded without an id.
func TestHistoryPeopleAuthorMatchesPRAuthorByGitHubID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	us := users.NewPostgresStore(dbtest.Open(t))
	const joel, mallory = "01HX0000000000000000000000", "01HX0000000000000000000001"
	for _, u := range []users.User{
		{ULID: joel, Handle: "joel", GitHubID: 100, GitHubLogin: "grindlemire", GitHubAvatarURL: "https://avatars.example/joel"},
		// Took the login joel's account had when it wrote the PR.
		{ULID: mallory, Handle: "mallory", GitHubID: 200, GitHubLogin: "oldname", GitHubAvatarURL: "https://avatars.example/mallory"},
	} {
		if err := us.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	p := newHistoryPeople(us)
	pr := func(id string, authorID int64, login string) *store.Review {
		return &store.Review{ReviewID: id, Repo: "joel/dotfiles", AuthorULID: refs.SystemULID, Origin: "github-pr", OriginAuthor: login, OriginAuthorID: authorID}
	}

	joelCell := views.HistoryPerson{Handle: "joel", AvatarURL: "https://avatars.example/joel"}
	if got := p.Author(ctx, pr("R1", 100, "oldname")); got != joelCell {
		t.Errorf("PR by id 100 under its old login = %+v, want %+v", got, joelCell)
	}
	// An id no account holds is not credited to the login's account.
	if got := p.Author(ctx, pr("R2", 300, "oldname")); got.Handle != "oldname" || got.AvatarURL == "https://avatars.example/mallory" {
		t.Errorf("PR by an unlinked id = %+v, want the bare login", got)
	}
	// A PR recorded without an id still matches by login.
	if got := p.Author(ctx, pr("R3", 0, "oldname")); got.Handle != "mallory" {
		t.Errorf("PR without an id = %+v, want the login's account", got)
	}
}
