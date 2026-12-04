package server

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestDashboardReviewQueryRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		raw  string
		want dashboardReviewQuery
		url  string
	}{
		{"", dashboardReviewQuery{Filter: "needs", Sort: "priority", Page: 1}, "/alice?view=reviews"},
		{"view=reviews&filter=mine&q=+login+&sort=updated&page=3",
			dashboardReviewQuery{Filter: "mine", Query: "login", Sort: "updated", Page: 3},
			"/alice?filter=mine&page=3&q=login&sort=updated&view=reviews"},
		{"filter=bogus&sort=bogus&page=x", dashboardReviewQuery{Filter: "needs", Sort: "priority", Page: 1}, "/alice?view=reviews"},
		{"filter=waiting", dashboardReviewQuery{Filter: "waiting", Sort: "priority", Page: 1}, "/alice?filter=waiting&view=reviews"},
		{"filter=open&page=2", dashboardReviewQuery{Filter: "open", Sort: "priority", Page: 2}, "/alice?filter=open&page=2&view=reviews"},
		{"filter=landed", dashboardReviewQuery{Filter: "landed", Sort: "priority", Page: 1}, "/alice?filter=landed&view=reviews"},
	} {
		v, _ := url.ParseQuery(tt.raw)
		got := parseDashboardReviewQuery(v)
		if got != tt.want {
			t.Errorf("parse(%q) = %+v; want %+v", tt.raw, got, tt.want)
		}
		link := dashboardReviewsURL("/alice", got)
		if link != tt.url {
			t.Errorf("url(%q) = %q; want %q", tt.raw, link, tt.url)
		}
		// The link parses back to the same state.
		u, _ := url.Parse(link)
		if back := parseDashboardReviewQuery(u.Query()); back != got {
			t.Errorf("round trip of %q = %+v; want %+v", link, back, got)
		}
	}
}

// reviewsFixture evaluates alice's view of three repos:
//   - alice/site: her own stack, approved, which she can land;
//   - alice/api: bob's stack asking alice to review two reviews, plus
//     commits on alice's branch with no review;
//   - acme/web (bob's; alice writes there): her stack waiting on bob, her
//     stack nobody was asked to review, and bob's stack that needs
//     nothing from her.
func reviewsFixture(t *testing.T) ([]dashboardReviewEntry, map[string]dashboardNamespace) {
	t.Helper()
	alice := &users.User{ULID: qAlice, Handle: "alice"}
	site := qrepo()
	api := &registry.Repo{Namespace: "alice", Name: "api", OwnerULID: qAlice, WriteCollabs: []string{qBob}}
	web := &registry.Repo{Namespace: "acme", Name: "web", OwnerULID: qBob, WriteCollabs: []string{qAlice}}

	ready := qreview("R1", "ready", 1, qAlice)
	siteSt := qstate(site, stackFacts{Branch: "ready", Reviews: []*store.Review{ready}})
	siteSt.LGTM["R1"] = map[string]projection.LGTM{qBob: qactive(1)}

	ask1 := qreview("R4", "ask", 1, qBob, qps("R4", 1, store.PatchsetKindInitial, 5*time.Hour))
	ask1.ReviewerULIDs = []string{qAlice}
	ask2 := qreview("R5", "ask", 2, qBob, qps("R5", 1, store.PatchsetKindInitial, 4*time.Hour))
	ask2.ReviewerULIDs = []string{qAlice}
	apiSt := qstate(api, stackFacts{Branch: "ask", Reviews: []*store.Review{ask1, ask2}})
	apiSt.Facts.Uncovered = map[string]uncoveredFacts{
		"wip": {Segment: views.UncoveredCommitSegment{BranchName: "wip", CommitCount: 2}, TipAt: queueNow.Add(-30 * time.Minute), AuthorULID: qAlice},
	}

	waiting := qreview("R2", "waiting", 1, qAlice, qps("R2", 1, store.PatchsetKindInitial, 2*time.Hour))
	waiting.ReviewerULIDs = []string{"bob"}
	lonely := qreview("R3", "lonely", 1, qAlice, qps("R3", 1, store.PatchsetKindInitial, 3*time.Hour))
	theirs := qreview("R6", "theirs", 1, qBob, qps("R6", 1, store.PatchsetKindInitial, 6*time.Hour))
	webSt := qstate(web,
		stackFacts{Branch: "waiting", Reviews: []*store.Review{waiting}},
		stackFacts{Branch: "lonely", Reviews: []*store.Review{lonely}},
		stackFacts{Branch: "theirs", Reviews: []*store.Review{theirs}},
	)

	var queue []queueItem
	stacks := map[string][]stackView{}
	var recs []registry.Repo
	for _, st := range []dashboardRepoState{siteSt, apiSt, webSt} {
		items, sv := evaluateDashboardRepo(alice, st, qhandle, queueNow)
		queue = append(queue, items...)
		stacks[st.Rec.QualifiedName()] = sv
		recs = append(recs, *st.Rec)
	}
	sortQueue(queue)
	// Recent landings: alice's stack on alice/site, bob's on acme/web, and
	// a landed review on acme/web's still-open "theirs" stack, which keeps
	// it open rather than landed.
	landed := map[string][]landedStack{
		"alice/site": {{Branch: "shipped", Author: qAlice, At: queueNow.Add(-26 * time.Hour), Reviews: []navReviewEntry{
			{ReviewID: "R7", Title: "ship: one", Status: store.StatusLanded, Branch: "shipped", Author: qAlice},
			{ReviewID: "R8", Title: "ship: two", Status: store.StatusLanded, Branch: "shipped", Author: qAlice},
		}}},
		"acme/web": {
			{Branch: "bobs-done", Author: qBob, At: queueNow.Add(-3 * 24 * time.Hour), Reviews: []navReviewEntry{
				{ReviewID: "R9", Title: "bob: done", Status: store.StatusLanded, Branch: "bobs-done", Author: qBob},
			}},
			{Branch: "theirs", Author: qBob, At: queueNow.Add(-time.Hour), Reviews: []navReviewEntry{
				{ReviewID: "R10", Title: "theirs: base", Status: store.StatusLanded, Branch: "theirs", Author: qBob},
			}},
		},
	}
	return dashboardReviewEntries(qAlice, queue, stacks, landed, recs), map[string]dashboardNamespace{"alice": {Tint: 0}, "acme": {Tint: 1}}
}

func reviewRowKeys(rows []views.DashboardReviewRow) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Namespace+"/"+r.Name+":"+r.Branch)
	}
	return out
}

func TestDashboardReviewFiltersAndCounts(t *testing.T) {
	t.Parallel()
	entries, tints := reviewsFixture(t)
	build := func(filter string) views.DashboardReviewList {
		return buildDashboardReviewList("/alice", entries, dashboardReviewQuery{Filter: filter, Sort: views.DashboardReviewsSortPriority, Page: 1}, tints, qhandle, queueNow)
	}
	l := build(views.DashboardReviewsNeedsYou)
	counts := map[string]int{}
	for _, f := range l.Filters {
		counts[f.Key] = f.Count
	}
	// Needs you: the land, the two-review request (one row), the uncovered
	// branch. Mine: alice's three stacks plus her uncovered branch.
	want := map[string]int{"needs": 3, "mine": 4, "waiting": 2, "open": 6, "landed": 2}
	for k, n := range want {
		if counts[k] != n {
			t.Errorf("count %s = %d; want %d (all %v)", k, counts[k], n, counts)
		}
	}
	if !l.Filters[0].Active || l.Filters[0].URL != "/alice?view=reviews" || l.Filters[1].URL != "/alice?filter=mine&view=reviews" {
		t.Errorf("filter tabs = %+v", l.Filters)
	}

	for filter, rows := range map[string][]string{
		// Queue order: land, uncovered, then the review request.
		views.DashboardReviewsNeedsYou: {"alice/site:ready", "alice/api:wip", "alice/api:ask"},
		views.DashboardReviewsMine:     {"alice/site:ready", "alice/api:wip", "acme/web:waiting", "acme/web:lonely"},
		views.DashboardReviewsWaiting:  {"acme/web:waiting", "acme/web:lonely"},
		views.DashboardReviewsOpen:     {"alice/site:ready", "alice/api:wip", "alice/api:ask", "acme/web:waiting", "acme/web:lonely", "acme/web:theirs"},
		views.DashboardReviewsLanded:   {"alice/site:shipped", "acme/web:bobs-done"},
	} {
		if got := reviewRowKeys(build(filter).Rows); strings.Join(got, " ") != strings.Join(rows, " ") {
			t.Errorf("%s rows = %v; want %v", filter, got, rows)
		}
	}

	byKey := map[string]views.DashboardReviewRow{}
	for _, r := range build(views.DashboardReviewsOpen).Rows {
		byKey[r.Namespace+"/"+r.Name+":"+r.Branch] = r
	}
	// No row carries a reason chip any more: line two says where a stack
	// stands when nothing in it waits on her, unless the approval note
	// already names it, and the button names the next step.
	check := func(key, action, tone, detail string) {
		t.Helper()
		r := byKey[key]
		if r.Action != action || r.ActionTone != tone || r.Detail != detail {
			t.Errorf("%s = action %q %q, detail %q; want %q %q, %q", key, r.Action, r.ActionTone, r.Detail, action, tone, detail)
		}
	}
	check("alice/site:ready", "Land stack", "primary", "yours · 1 of 1 approved")
	// The newest request leads the row; the ids read bottom-up.
	check("alice/api:ask", "Review R5", "secondary", "from bob · R4, R5 need you · 0 of 2 approved")
	check("acme/web:waiting", "Open stack", "quiet", "yours · waiting on bob · R2: needs an LGTM")
	check("acme/web:lonely", "Open stack", "quiet", "yours · no reviewer yet · R3: needs an LGTM")
	check("acme/web:theirs", "Open stack", "quiet", "bob · in review · R6: needs an LGTM")

	// A branch with commits and no review: no chip or card, the branch as
	// the title, the commit count and "not in a review" on line two.
	wip := byKey["alice/api:wip"]
	if len(wip.Group.Reviews) != 0 || wip.Card || wip.Title != "wip" || wip.TitleURL != "/alice/api/branches/wip/uncovered" ||
		wip.Detail != "yours · 2 commits · not in a review" || wip.Age != "30m" || wip.Action != "Create review" {
		t.Errorf("uncovered row = %+v", wip)
	}
	// The request row's chip carries both reviews and opens the first one
	// waiting on her.
	ask := byKey["alice/api:ask"]
	if len(ask.Group.Reviews) != 2 || ask.Title != "title R5" || ask.TitleURL != "/alice/api/reviews/R4" || !ask.Card || ask.Tint != 0 {
		t.Errorf("request row = %+v", ask)
	}
	if byKey["acme/web:theirs"].Tint != 1 {
		t.Errorf("acme tint = %d; want 1", byKey["acme/web:theirs"].Tint)
	}

	// Landed rows: the landed chip over the stack's last review, who and
	// how many on line two, the age since the newest landing, a quiet
	// Open stack, and a closed stack card.
	landed := build(views.DashboardReviewsLanded)
	shipped, bobs := landed.Rows[0], landed.Rows[1]
	if g := shipped.Group; g.Closed != views.StacksStateLanded || g.Base != "main" || g.LastActivity != "1d" {
		t.Errorf("landed card group = closed %q base %q age %q; want landed into main 1d ago", g.Closed, g.Base, g.LastActivity)
	}
	if !landed.Rows[0].Card || !strings.Contains(landed.CardsURL, "alice%2Fsite%3Ashipped") {
		t.Errorf("landed rows load no card: %q", landed.CardsURL)
	}
	if !shipped.Landed || !shipped.Card ||
		len(shipped.Group.Reviews) != 2 || shipped.Title != "ship: two" || shipped.TitleURL != "/alice/site/reviews/R8" ||
		shipped.Detail != "yours · 2 reviews landed" || shipped.Age != "1d" || shipped.Action != "Open stack" || shipped.ActionTone != "quiet" {
		t.Errorf("landed row = %+v", shipped)
	}
	if bobs.Detail != "bob · 1 review landed" || bobs.Age != "3d" || bobs.ActionURL != "/acme/web/reviews/R9" {
		t.Errorf("bob's landed row = %+v", bobs)
	}
	if none := buildDashboardReviewList("/alice", nil, dashboardReviewQuery{Filter: views.DashboardReviewsLanded, Sort: views.DashboardReviewsSortPriority, Page: 1}, tints, qhandle, queueNow); none.EmptyMessage != "Nothing landed in the last 14 days." {
		t.Errorf("empty landed = %q", none.EmptyMessage)
	}
}

func TestRecentLandedStacks(t *testing.T) {
	t.Parallel()
	at := func(ago time.Duration) time.Time { return queueNow.Add(-ago) }
	idx := []navReviewEntry{
		{ReviewID: "R3", num: 3, Status: store.StatusLanded, Branch: "a", Author: qAlice, LandedAt: at(2 * time.Hour)},
		{ReviewID: "R2", num: 2, Status: store.StatusLanded, Branch: "a", Author: qAlice, LandedAt: at(5 * time.Hour)},
		{ReviewID: "R4", num: 4, Status: store.StatusOpen, Branch: "a", Author: qAlice},
		{ReviewID: "R5", num: 5, Status: store.StatusLanded, Branch: "old", Author: qBob, LandedAt: at(15 * 24 * time.Hour)},
		{ReviewID: "R6", num: 6, Status: store.StatusAbandoned, Branch: "gone", Author: qBob},
		{ReviewID: "R7", num: 7, Status: store.StatusLanded, Branch: "b", Author: qBob, LandedAt: at(13 * 24 * time.Hour)},
	}
	got := recentLandedStacks(idx, queueNow)
	if len(got) != 2 {
		t.Fatalf("stacks = %+v; want a and b (old is past the window, gone was abandoned)", got)
	}
	a := got[0]
	if a.Branch != "a" || a.Author != qAlice || !a.At.Equal(at(2*time.Hour)) || len(a.Reviews) != 2 || a.Reviews[0].ReviewID != "R2" || a.Reviews[1].ReviewID != "R3" {
		t.Errorf("a = %+v; want R2 then R3, newest landing as At", a)
	}
	if got[1].Branch != "b" || len(got[1].Reviews) != 1 {
		t.Errorf("b = %+v", got[1])
	}
}

func TestDashboardReviewQuerySortAndPages(t *testing.T) {
	t.Parallel()
	entries, tints := reviewsFixture(t)
	build := func(q dashboardReviewQuery) views.DashboardReviewList {
		return buildDashboardReviewList("/alice", entries, q, tints, qhandle, queueNow)
	}
	for q, want := range map[string][]string{
		"r5":      {"alice/api:ask"},
		"LONELY":  {"acme/web:lonely"},
		"acme/we": {"acme/web:waiting", "acme/web:lonely", "acme/web:theirs"},
		"title r": {"alice/site:ready", "alice/api:ask", "acme/web:waiting", "acme/web:lonely", "acme/web:theirs"},
	} {
		l := build(dashboardReviewQuery{Filter: views.DashboardReviewsOpen, Query: q, Sort: views.DashboardReviewsSortPriority, Page: 1})
		if got := reviewRowKeys(l.Rows); strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("q=%q rows = %v; want %v", q, got, want)
		}
	}
	none := build(dashboardReviewQuery{Filter: views.DashboardReviewsOpen, Query: "zzz", Sort: views.DashboardReviewsSortPriority, Page: 1})
	if len(none.Rows) != 0 || none.EmptyMessage != `No stacks match "zzz".` {
		t.Errorf("no match = %+v", none)
	}
	if e := build(dashboardReviewQuery{Filter: views.DashboardReviewsWaiting, Query: "ready", Sort: views.DashboardReviewsSortPriority, Page: 1}); e.Filters[2].Count != 2 {
		t.Errorf("counts ignore the text filter: waiting = %d; want 2", e.Filters[2].Count)
	}

	// Last updated: newest first, and no row gets the primary button.
	upd := build(dashboardReviewQuery{Filter: views.DashboardReviewsOpen, Sort: views.DashboardReviewsSortUpdated, Page: 1})
	if got := reviewRowKeys(upd.Rows); got[0] != "alice/api:wip" || got[len(got)-1] != "acme/web:theirs" {
		t.Errorf("updated order = %v", got)
	}
	for _, r := range upd.Rows {
		if r.ActionTone == views.DashboardActionPrimary {
			t.Errorf("updated sort marked %s primary", r.Branch)
		}
	}

	// Paging: 6 rows, 10 per page, so page 9 clamps to 1.
	if p := build(dashboardReviewQuery{Filter: views.DashboardReviewsOpen, Sort: views.DashboardReviewsSortPriority, Page: 9}); p.Page != 1 || p.TotalPages != 1 || p.From != 1 || p.To != 6 || p.PrevURL != "" || p.NextURL != "" {
		t.Errorf("clamped page = %+v", p)
	}
	var many []dashboardReviewEntry
	for range 3 {
		many = append(many, entries...)
	}
	p2 := buildDashboardReviewList("/alice", many, dashboardReviewQuery{Filter: views.DashboardReviewsOpen, Sort: views.DashboardReviewsSortPriority, Page: 2}, tints, qhandle, queueNow)
	if p2.TotalPages != 2 || p2.From != 11 || p2.To != 18 || p2.PrevURL != "/alice?filter=open&view=reviews" || p2.NextURL != "" {
		t.Errorf("page 2 = from %d to %d of %d pages, prev %q next %q", p2.From, p2.To, p2.TotalPages, p2.PrevURL, p2.NextURL)
	}
	if p2.Rows[0].ActionTone == views.DashboardActionPrimary {
		t.Error("a row past page 1 got the primary button")
	}
}

func TestDashboardLandActionNamesThePrefix(t *testing.T) {
	t.Parallel()
	rvs := []*store.Review{{ReviewID: "R22"}, {ReviewID: "R23"}, {ReviewID: "R24"}}
	for landable, want := range map[int]string{1: "Land R22", 2: "Land R22-R23", 3: "Land stack"} {
		if got := dashboardLandAction(rvs, landable); got != want {
			t.Errorf("landable %d = %q; want %q", landable, got, want)
		}
	}
}

// TestDashboardIdleDetail pins line two of a stack that needs nothing from
// the viewer: where it stands leads, unless the approval note already says
// it, and an approved stack says so alone.
func TestDashboardIdleDetail(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		v    stackView
		want string
	}{
		{"approved", stackView{Mine: true, Reviews: 1, Approved: 1}, "approved, not landed"},
		{"waiting on one", stackView{Mine: true, Reviews: 1, Requested: true, WaitingOn: []string{"bob"}, Approval: "R2: needs an LGTM"}, "waiting on bob · R2: needs an LGTM"},
		{"waiting on two", stackView{Mine: true, Reviews: 1, Requested: true, WaitingOn: []string{"bob", "cy"}, Approval: "R2: needs an LGTM"}, "waiting on bob +1 · R2: needs an LGTM"},
		{"note names them", stackView{Mine: true, Reviews: 1, Requested: true, ApprovalShort: "Waiting on bob", WaitingOn: []string{"bob"}, Approval: "R2: waiting on bob"}, "R2: waiting on bob"},
		{"no reviewer", stackView{Mine: true, Reviews: 2, Approved: 1, Approval: "R3: needs an LGTM"}, "no reviewer yet · R3: needs an LGTM"},
		{"someone else's", stackView{Reviews: 1, Requested: true, Approval: "R6: needs an LGTM"}, "in review · R6: needs an LGTM"},
	} {
		if got := dashboardIdleDetail(tt.v); got != tt.want {
			t.Errorf("%s: detail = %q; want %q", tt.name, got, tt.want)
		}
	}
}
