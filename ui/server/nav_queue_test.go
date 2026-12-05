package server_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// seedRequestedReview gives alice one queue item: charlie's review R9 names
// her as reviewer, in a repo she reads through a read grant.
func seedRequestedReview(t *testing.T, opts uiserver.Options) {
	t.Helper()
	alice, _ := opts.Users.ByHandle(context.Background(), "alice")
	charlieID, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: charlieID, Handle: "charlie", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	bare := testutil.MustRegisterRepo(t, opts, "charlie", "queue", charlieID)
	seedMain(t, bare, nil)
	if err := opts.Repos.SetGrant(context.Background(), "charlie", "queue", alice.ULID, registry.RoleRead, charlieID); err != nil {
		t.Fatalf("SetGrant: %v", err)
	}
	pushed := time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339)
	rv := &store.Review{
		ReviewID: "R9", Repo: "charlie/queue", BranchName: "feature-login", BaseBranch: "main",
		PositionInStack: 1, AuthorULID: charlieID, Title: "login edge case R9",
		Status: store.StatusOpen, CreatedAt: pushed, ReviewerULIDs: []string{alice.ULID},
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial,
			TipSHA: strings.Repeat("2", 40), TipTreeSHA: strings.Repeat("3", 40),
			BaseSHA: strings.Repeat("4", 40), BaseTreeSHA: strings.Repeat("5", 40),
			CommitSHAs: []string{strings.Repeat("2", 40)}, BranchPushID: "p1",
			CreatedAt: pushed, PushedByULID: charlieID,
		}},
	}
	if _, err := storetest.SaveReview(context.Background(), bare, rv, ""); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}
	storetest.MarkReady(t, bare, "feature-login", "R9") // out for review
}

func TestNavQueue_PopoverGroupsItemsAndRefreshesBadge(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	seedRequestedReview(t, opts)
	status, body := navGet(t, base+"/-/nav/queue", sid)
	if status != http.StatusOK {
		t.Fatalf("status %d:\n%s", status, body)
	}
	assertContainsEach(t, body,
		`Your queue`,
		`1 waiting on you`,
		`href="/alice?view=reviews" data-nav-item>Open dashboard</a>`,
		`data-nav-queue-group="requested"`,
		`Needs your review`,
		`href="/charlie/queue/reviews/R9"`,
		`>R9</span>`,
		`>login edge case R9</span>`,
		`charlie/queue · from charlie · 0 of 1 approved`,
		// The badge rides along out of band.
		`id="nav-queue-count"`,
		`data-nav-queue-count="1"`,
		`hx-swap-oob="true"`,
	)
	for _, gone := range []string{`<script`, `<html`, `data-nav-queue-more`, `data-nav-queue-empty`} {
		if strings.Contains(body, gone) {
			t.Errorf("queue popover carries %q:\n%s", gone, body)
		}
	}
}

func TestNavQueue_EmptyQueueHidesBadge(t *testing.T) {
	t.Parallel()
	base, sid, _ := dashboardFixture(t, 1, 0)
	_, body := navGet(t, base+"/-/nav/queue", sid)
	assertContainsEach(t, body, `data-nav-queue-empty`, `You are all caught up.`, `data-nav-queue-count="0"`, ` hidden`)
	_, badge := navGet(t, base+"/-/nav/queue/count", sid)
	if !strings.Contains(badge, `data-nav-queue-count="0"`) || !strings.Contains(badge, " hidden") {
		t.Errorf("zero badge should render hidden:\n%s", badge)
	}
}

// The popover lists at most eight rows and links the rest to the dashboard.
func TestNavQueue_CapsRows(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 0, 10)
	// Ten stale stacks by someone else in acme, which alice owns repos in:
	// two "Unreviewed" items each, one row per stack. Each repo pins
	// lgtms(1) in policy.star, since the default policy needs no LGTM and so never
	// nudges an owner.
	for i := range 10 {
		bare := repotest.Path(opts.RepoRoot, "acme", fmt.Sprintf("org%02d", i))
		fixtures.SeedBranchStackWithUncoveredTip(t, bare)
		storetest.MarkReady(t, bare, "stack", "R2") // out for review
		commitOnMain(t, bare, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n"})
	}
	_, body := navGet(t, base+"/-/nav/queue", sid)
	if n := strings.Count(body, `href="/acme/`); n != 8 {
		t.Errorf("popover rows = %d; want 8:\n%s", n, body)
	}
	assertContainsEach(t, body, `10 waiting on you`, `2 more on the dashboard`, `data-nav-queue-more`, `Unreviewed`)
}

// A page render never evaluates the queue: without a fresh evaluation the
// badge loads after the page; once one is cached (here by the count
// fragment), pages render the badge directly.
func TestNavQueue_BadgeLoadsLazilyThenFromCache(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	seedRequestedReview(t, opts)
	const loader = `hx-get="/-/nav/queue/count" hx-trigger="load"`

	_, page := dashboardGet(t, base+"/_feedback/board?kind=feature", sid, nil)
	if !strings.Contains(page, loader) || strings.Contains(page, `data-nav-queue-count=`) {
		t.Fatalf("first page should defer the badge to its fragment:\n%s", page)
	}
	_, badge := navGet(t, base+"/-/nav/queue/count", sid)
	if !strings.Contains(badge, `data-nav-queue-count="1"`) || strings.Contains(badge, " hidden") {
		t.Fatalf("count fragment = %s", badge)
	}
	_, page = dashboardGet(t, base+"/_feedback/board?kind=feature", sid, nil)
	if strings.Contains(page, loader) || !strings.Contains(page, `data-nav-queue-count="1"`) {
		t.Errorf("a cached count should render in the bar directly:\n%s", page)
	}
}

// The dashboard evaluates the queue for its own card, so its bar shows the
// count without a second fetch.
func TestNavQueue_DashboardRendersBadgeDirectly(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 1, 0)
	seedRequestedReview(t, opts)
	_, html := dashboardGet(t, base+"/alice", sid, nil)
	header := html[strings.Index(html, "<header"):strings.Index(html, "</header>")]
	if !strings.Contains(header, `data-nav-queue-count="1"`) || strings.Contains(header, `/-/nav/queue/count`) {
		t.Errorf("dashboard bar should carry the evaluated count:\n%s", header)
	}
}

// A stack that puts two items in the viewer's queue (two reviews by
// someone else, both unreviewed) counts once, in a fresh count and on the
// dashboard's own bar alike.
func TestNavQueue_BadgeCountsStacks(t *testing.T) {
	t.Parallel()
	base, sid, opts := dashboardFixture(t, 0, 1)
	bare := repotest.Path(opts.RepoRoot, "acme", "org00")
	fixtures.SeedBranchStackWithUncoveredTip(t, bare)
	storetest.MarkReady(t, bare, "stack", "R2") // out for review
	commitOnMain(t, bare, map[string]string{".gitstack/policy.star": "def review(r):\n    return [lgtms(1)]\n"})

	_, badge := navGet(t, base+"/-/nav/queue/count", sid)
	if !strings.Contains(badge, `data-nav-queue-count="1"`) {
		t.Errorf("count fragment = %s; want 1", badge)
	}
	_, html := dashboardGet(t, base+"/alice", sid, nil)
	header := html[strings.Index(html, "<header"):strings.Index(html, "</header>")]
	if !strings.Contains(header, `data-nav-queue-count="1"`) {
		t.Errorf("dashboard bar should count the stack once:\n%s", header)
	}
}

func TestNavQueue_RefusesSignedOut(t *testing.T) {
	t.Parallel()
	base, _, _ := dashboardFixture(t, 1, 0)
	for _, path := range []string{"/-/nav/queue", "/-/nav/queue/count"} {
		if status, _ := navGet(t, base+path, ""); status != http.StatusUnauthorized {
			t.Errorf("GET %s signed out = %d; want 401", path, status)
		}
	}
}

func assertContainsEach(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
}
