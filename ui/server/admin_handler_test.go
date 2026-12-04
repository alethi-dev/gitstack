package server_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminhealth"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/usageping"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func TestAdminPagesRequireAdmin(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, memberCookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for _, path := range []string{"/admin", "/admin/feedback"} {
		anon, err := http.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		anon.Body.Close()
		if anon.StatusCode != http.StatusNotFound {
			t.Fatalf("anonymous %s status = %d; want 404", path, anon.StatusCode)
		}

		member := getWithCookie(t, hs.URL+path, memberCookie)
		member.Body.Close()
		if member.StatusCode != http.StatusNotFound {
			t.Fatalf("non-admin %s status = %d; want 404", path, member.StatusCode)
		}

		admin := getWithCookie(t, hs.URL+path, adminCookie)
		body, _ := io.ReadAll(admin.Body)
		admin.Body.Close()
		if admin.StatusCode != http.StatusOK {
			t.Fatalf("admin %s status = %d; body=%s", path, admin.StatusCode, body)
		}
		if !strings.Contains(string(body), `aria-label="Admin sections"`) {
			t.Fatalf("admin %s missing the admin rail; body=%s", path, body)
		}
	}
}

// TestAdminRailMarksEachPage pins the frame: every admin page carries the
// admin rail in rail order with its page marked current, the revision and
// Refresh in its foot, and no header band or tab bar.
func TestAdminRailMarksEachPage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	for path, key := range map[string]string{
		"/admin":          "overview",
		"/admin/users":    "users",
		"/admin/repos":    "repos",
		"/admin/feedback": "feedback",
		"/admin/storage":  "storage",
	} {
		resp := getWithCookie(t, hs.URL+path, adminCookie)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d", path, resp.StatusCode)
		}
		doc := htmltest.Parse(t, string(body))
		rail := doc.One(`nav[aria-label="Admin sections"][data-settings-rail]`)
		var keys []string
		for _, it := range rail.All(`[data-settings-rail-item]`) {
			keys = append(keys, it.Attr("data-settings-rail-item"))
		}
		if got := strings.Join(keys, " "); got != "overview users repos feedback storage server" {
			t.Errorf("%s rail = %q", path, got)
		}
		if got := rail.Count(`[aria-current]`); got != 1 {
			t.Errorf("%s rail marks %d items current; want 1", path, got)
		}
		rail.Assert(`[data-settings-rail-item="` + key + `"][aria-current="page"]`)
		rail.Assert(`[data-admin-rail-foot] [data-admin-revision]`, `[data-admin-rail-foot] a[href="/admin?refresh=1"][data-admin-refresh]`)
		doc.AssertNone(`[data-admin-tabs]`, `[data-admin-env]`)
		// A page built from sections leads with the section named after
		// its rail item; the rest carry the page head.
		if path != "/admin" && !doc.Has(`#`+key+`-title`) {
			doc.One(`#gs-admin-title`)
		}
		if strings.Contains(string(body), "data-settings-page") {
			t.Errorf("%s turns on the settings scroll-spy", path)
		}
	}
}

// healthyAdminStatus is a status report every check reads as OK.
func healthyAdminStatus() *adminhealth.Status {
	return &adminhealth.Status{
		Users:            12,
		Repos:            3,
		DiskTotalBytes:   120 << 30,
		DiskFreeBytes:    46 << 30,
		DiskUsedPct:      62,
		CacheBytes:       3 << 29,
		CacheBudgetBytes: 3 << 30,
		DBSizeBytes:      48 << 20,
		GitActive:        1,
		GitHubRemaining:  4212,
		GitHubLimit:      5000,
		ReconcileEnabled: false,
	}
}

func adminOverviewHTML(t *testing.T, hsURL string, cookie *http.Cookie) string {
	t.Helper()
	resp := getWithCookie(t, hsURL+"/admin", cookie)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/admin status = %d; body=%s", resp.StatusCode, body)
	}
	return string(body)
}

// adminOverviewDoc is /admin parsed.
func adminOverviewDoc(t *testing.T, hsURL string, cookie *http.Cookie) htmltest.Node {
	t.Helper()
	return htmltest.Parse(t, adminOverviewHTML(t, hsURL, cookie))
}

// assertTextHas fails unless n's text contains want.
func assertTextHas(t *testing.T, n htmltest.Node, want string) {
	t.Helper()
	if got := n.Text(); !strings.Contains(got, want) {
		t.Errorf("text %q does not contain %q", got, want)
	}
}

// adminRailStatus is one rail item's status line.
func adminRailStatus(doc htmltest.Node, key string) string {
	return strings.TrimSpace(doc.One(`[data-settings-rail-item="` + key + `"] [data-settings-rail-text]`).Text())
}

// adminRailCount is one rail item's count chip, "" when it has none.
func adminRailCount(doc htmltest.Node, key string) string {
	chips := doc.All(`[data-settings-rail-item="` + key + `"] [data-settings-rail-count]`)
	if len(chips) == 0 {
		return ""
	}
	return strings.TrimSpace(chips[0].Text())
}

// TestAdminOverviewHidesBillingWhenDisabled pins the default (no AdminBilling
// provider wired, matching a server with no Stripe secret key configured):
// no billing check, no Paying number, not empty ones.
func TestAdminOverviewHidesBillingWhenDisabled(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	doc.AssertNone(`[data-admin-check="billing"]`, `[data-admin-stat="Paying"]`)
}

// TestAdminOverviewBillingPastDueNeedsALook proves the billing wiring end to
// end: a past-due namespace gets a Needs a look row with its grace date and
// a button to the namespace, the billing check warns, Paying counts it, and
// the rail's Overview line says something needs a look.
func TestAdminOverviewBillingPastDueNeedsALook(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminBilling = func(ctx context.Context) (*adminhealth.Billing, error) {
			return &adminhealth.Billing{Paying: 2, PastDue: []adminhealth.PastDue{
				{Namespace: "acme", GraceEnds: time.Date(2031, 7, 31, 0, 0, 0, 0, time.UTC)},
			}}, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	needs := doc.One(`#attention`)
	needs.AssertText(`#attention-title`, "Needs a look")
	if got := needs.Count(`[data-admin-needs]`); got != 1 {
		t.Fatalf("Needs a look rows = %d; want 1 (the past-due namespace)", got)
	}
	row := needs.One(`[data-admin-needs="past-due"]`)
	assertTextHas(t, row, "acme is past due")
	assertTextHas(t, row, "Grace ends Jul 31, 2031, then the namespace goes read-only.")
	row.Assert(`[data-tone="red"]`)
	row.AssertNone(`[data-admin-needs-action]`)
	assertTextHas(t, needs.One(`[data-admin-aside]`), "refreshed")

	doc.Assert(`[data-admin-check="billing"][data-state="warn"] [data-admin-chip="warn"]`)
	doc.AssertText(`#health [data-admin-aside]`, "1 of 2 checks pass")
	paying := doc.One(`[data-admin-stat="Paying"]`)
	assertTextHas(t, paying, "2")
	assertTextHas(t, paying, "1 past due")

	if got := adminRailStatus(doc, "overview"); got != "1 needs a look" {
		t.Errorf("rail Overview = %q; want 1 needs a look", got)
	}
	doc.Assert(`[data-settings-rail-item="overview"][aria-current="page"] [data-tone="amber"]`)
}

// TestAdminOverviewPastDueGoesToBilling pins the past-due row's button:
// with the Billing page wired, Billing, which lists each namespace with
// its own Open in Stripe.
func TestAdminOverviewPastDueGoesToBilling(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminBilling = func(ctx context.Context) (*adminhealth.Billing, error) {
			return &adminhealth.Billing{PastDue: []adminhealth.PastDue{{Namespace: "acme", GraceEnds: time.Now()}}}, nil
		}
		o.AdminBillingList = func(ctx context.Context) (*adminstate.BillingList, error) {
			return &adminstate.BillingList{}, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	doc.AssertText(`[data-admin-needs="past-due"] a[data-admin-needs-action="past-due"][href="/admin/billing"]:not([target])`, "Billing")
}

// TestAdminOverviewFeedbackNeedsALook pins the feedback row: unanswered
// reports get one row naming the oldest one's author, with a button to the
// board, and the rail's Feedback line counts them in blue.
func TestAdminOverviewFeedbackNeedsALook(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	for _, title := range []string{"Stack graph view", "Tree pane crash"} {
		if _, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{Kind: feedback.KindBug, Title: title, AuthorULID: uid}); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	row := doc.One(`#attention [data-admin-needs="feedback"]`)
	assertTextHas(t, row, "2 feedback reports awaiting a reply")
	assertTextHas(t, row, "Oldest from @feedback-user, just now")
	row.Assert(`[data-tone="blue"]`)
	row.AssertText(`a[href="/admin/feedback"]`, "Feedback")

	if got := adminRailStatus(doc, "feedback"); got != "awaiting a reply" {
		t.Errorf("rail Feedback = %q; want awaiting a reply", got)
	}
	if got := adminRailCount(doc, "feedback"); got != "2" {
		t.Errorf("rail Feedback count = %q; want 2", got)
	}
	doc.Assert(`[data-settings-rail-item="feedback"] [data-tone="blue"]`, `[data-settings-rail-item="feedback"] [data-settings-rail-count].bg-console-blue`)
	if got := adminRailStatus(doc, "overview"); got != "1 needs a look" {
		t.Errorf("rail Overview = %q; want 1 needs a look", got)
	}
}

// TestAdminOverviewDegradesWhenProvidersUnwired pins the default (no admin
// fact providers): the overview still renders, all clear, with only the
// Server check, no Needs a look section, and the numbers it can count.
func TestAdminOverviewDegradesWhenProvidersUnwired(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	doc.AssertNone(`#attention`, `[data-admin-check="storage"]`, `[data-admin-stat="Active this week"]`)
	if got := doc.Count(`#health [data-admin-check]`); got != 1 {
		t.Fatalf("health rows = %d; want only the Server check", got)
	}
	doc.Assert(`[data-admin-check="server"][data-state="ok"] [data-admin-chip="ok"]`)
	assertTextHas(t, doc.One(`#health [data-admin-aside]`), "1 of 1 checks pass")
	doc.Assert(`[data-admin-stat="Users"]`, `[data-admin-stat="Repos"]`)
	if got := adminRailStatus(doc, "overview"); got != "All clear" {
		t.Errorf("rail Overview = %q; want All clear", got)
	}
	if got := adminRailStatus(doc, "storage"); got != "Status unavailable" {
		t.Errorf("rail Storage = %q; want Status unavailable", got)
	}
	if got := adminRailStatus(doc, "feedback"); got != "Nothing waiting" {
		t.Errorf("rail Feedback = %q; want Nothing waiting", got)
	}
	// Feedback has a chip only while something waits; Overview, Storage
	// and Server never do.
	for _, key := range []string{"overview", "feedback", "storage", "server"} {
		if got := adminRailCount(doc, key); got != "" {
			t.Errorf("rail %s count = %q; want none", key, got)
		}
	}
	if got := adminRailCount(doc, "users"); got != "1" {
		t.Errorf("rail Users count = %q; want 1", got)
	}
}

// TestAdminOverviewRendersStatusBoard proves the provider wiring: with the
// status/activity/signup providers the overview renders every check as a
// row with its line and chip, the usage numbers, and the rail's lines; and
// the removed blocks (Load, Capacity, Links, Server internals) are gone.
func TestAdminOverviewRendersStatusBoard(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStatus = func(ctx context.Context) (*adminhealth.Status, error) { return healthyAdminStatus(), nil }
		o.AdminActivity = func(ctx context.Context) (adminstate.ActivityReport, error) {
			return adminstate.ActivityReport{
				ActiveUsers1d: 2, ActiveUsers7d: 5, ActiveUsers30d: 9, NewUsers7d: 3,
				Month: "2026-09", MonthOps: 1234,
				TopNamespaces: []adminstate.NamespaceOps{{Namespace: "acme", Ops: 800}},
			}, nil
		}
		o.AdminSignup = func(ctx context.Context) adminhealth.Signup {
			return adminhealth.Signup{Mode: "allowlist", Users: 12, Cap: 50}
		}
		o.AdminPostHogProjectURL = "https://us.posthog.com/project/123"
		o.AdminEnvironment = "production"
		o.PublicURL = "https://git.example"
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	doc.AssertNone(`#attention`, `[data-admin-internals]`, `[data-admin-banner]`)
	doc.AssertText(`#health [data-admin-aside]`, "All 6 pass \u00b7 refreshed just now")
	for key, want := range map[string]string{
		"storage": "46.0 GiB free, writable, cache 50% of 3.0 GiB",
		"git":     "1 active, 0 queued, 0 rejected",
		"queues":  "webhook 0, mirror 0",
		"github":  "4,212 left of 5,000",
		"signups": "allowlist, 12 of 50 cap",
	} {
		row := doc.One(`#health [data-admin-check="` + key + `"][data-state="ok"]`)
		row.Assert(`[data-admin-chip="ok"]`)
		if got := strings.TrimSpace(row.One(`[data-admin-row-sub]`).Text()); got != want {
			t.Errorf("%s line = %q; want %q", key, got, want)
		}
	}
	assertTextHas(t, doc.One(`[data-admin-check="server"] [data-admin-row-sub]`), "goroutines")

	for label, want := range map[string]string{
		"Users":            "+3 this week",
		"Active this week": "2 today",
	} {
		assertTextHas(t, doc.One(`[data-admin-stat="`+label+`"]`), want)
	}
	assertTextHas(t, doc.One(`[data-admin-stat="Active this week"]`), "5")
	for _, gone := range []string{"Git ops", "db pool queued", "Railway", "PostHog project", "Reviews this week"} {
		if strings.Contains(doc.HTML(), gone) {
			t.Errorf("overview still shows %q", gone)
		}
	}

	if got := adminRailStatus(doc, "users"); got != "5 active this week" {
		t.Errorf("rail Users = %q", got)
	}
	if got := adminRailCount(doc, "users"); got != "1" {
		t.Errorf("rail Users count = %q; want 1", got)
	}
	doc.AssertText(`[data-settings-rail-item="users"] [data-settings-rail-text] .font-console-mono`, "5")
	doc.AssertText(`[data-settings-rail-item="storage"] [data-settings-rail-text] .font-console-mono`, "50%")
	if got := doc.One(`[data-settings-rail-item="users"]`).Attr("title"); got != "Users 1: 5 active this week" {
		t.Errorf("rail Users title = %q", got)
	}
	if got := adminRailStatus(doc, "storage"); got != "cache 50% of budget" {
		t.Errorf("rail Storage = %q", got)
	}
	if got := adminRailStatus(doc, "server"); !strings.HasPrefix(got, "Allowlist signups, up ") {
		t.Errorf("rail Server = %q; want the signup mode and uptime", got)
	}
	doc.AssertText(`[data-settings-rail] h1`, "Admin")
	assertTextHas(t, doc.One(`[data-settings-rail]`), "git.example \u00b7 production")
}

// TestAdminOverviewLast24hAndAdminActions pins the usage ping's sections:
// Reviews this week between Repos and Paying, the last 24 hours' error
// counts (a non-zero count tinted, the noisiest job named, the PostHog
// button), and the newest three admin actions as sentences, sign-ins and
// CI connector rows left out, with the way to the full log.
func TestAdminOverviewLast24hAndAdminActions(t *testing.T) {
	t.Parallel()
	var auditLimit atomic.Int32
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminUsage = func(ctx context.Context) (*usageping.Recent, error) {
			return &usageping.Recent{
				Errors:   &usageping.Errors{HTTP5xx: 0, JobErrors: map[string]int64{"storage.audit": 2}},
				Activity: &usageping.Activity{ReviewsCreated: 12, ReviewsLanded: 9},
			}, nil
		}
		o.AdminAudit = func(ctx context.Context, limit int) ([]adminstate.AuditEntry, error) {
			auditLimit.Store(int32(limit))
			at := time.Now().Add(-49 * time.Hour).UTC().Format(time.RFC3339)
			return []adminstate.AuditEntry{
				{ID: "1", Actor: "grindlemire", Action: "auth.reauth", TargetType: "user", TargetID: "01J", CreatedAt: at},
				{ID: "2", Actor: "grindlemire", Action: "user.patch", TargetType: "user", TargetID: "ops", Args: `{"is_admin":true}`, CreatedAt: at},
				{ID: "3", Actor: "grindlemire", Action: "cli_login.approve", TargetType: "device", TargetID: "01D", CreatedAt: at},
				{ID: "3b", Actor: "buildkite", Action: "integration.push", TargetType: "repo", TargetID: "01R", Args: `{"repo":"acme/api"}`, CreatedAt: at},
				{ID: "4", Actor: "grindlemire", Action: "user.logout", TargetType: "user", TargetID: "robin-acme", CreatedAt: at},
				{ID: "5", Actor: "grindlemire", Action: "feedback.resolve", TargetType: "feedback", TargetID: "F14", CreatedAt: at},
				{ID: "6", Actor: "grindlemire", Action: "user.delete", TargetType: "user", TargetID: "spam", CreatedAt: at},
			}, nil
		}
		o.AdminPostHogProjectURL = "https://us.posthog.com/project/123/"
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	var labels []string
	for _, c := range doc.All(`#usage [data-admin-stat]`) {
		labels = append(labels, c.Attr("data-admin-stat"))
	}
	if got := strings.Join(labels, ","); got != "Users,Repos,Reviews this week" {
		t.Errorf("usage cells = %q", got)
	}
	assertTextHas(t, doc.One(`[data-admin-stat="Reviews this week"]`), "12")
	assertTextHas(t, doc.One(`[data-admin-stat="Reviews this week"]`), "9 landed")

	last := doc.One(`#last-24h`)
	last.AssertText(`h2`, "Last 24 hours")
	last.Assert(`a[data-admin-posthog][href="https://us.posthog.com/project/123"][target="_blank"]`)
	for label, note := range map[string]string{
		"Server errors": "HTTP 5xx", "Panics": "recovered", "Job errors": "storage.audit",
		"Mirror pushes failed": "GitHub", "Emails failed": "Resend",
	} {
		assertTextHas(t, last.One(`[data-admin-stat="`+label+`"]`), note)
	}
	last.Assert(`[data-admin-stat="Job errors"] .text-console-amber`)
	last.AssertNone(`[data-admin-stat="Server errors"] .text-console-amber`)

	if n := auditLimit.Load(); n != 20 {
		t.Errorf("audit read %d rows; want 20", n)
	}
	actions := doc.One(`#admin-actions`)
	actions.Assert(`a[href="/admin/server#audit"]`)
	var got []string
	for _, row := range actions.All(`[data-admin-action]`) {
		got = append(got, strings.Join(strings.Fields(row.One(`[data-admin-action-text]`).Text()), " "))
	}
	want := []string{
		"@grindlemire made @ops an admin",
		"@grindlemire signed @robin-acme out everywhere",
		"@grindlemire resolved feedback F14",
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("admin actions = %q; want %q", got, want)
	}
	assertTextHas(t, actions.One(`[data-admin-action="user.patch"]`), "2d ago")
}

// Without the providers, or with nothing to show, the two sections stay
// off the page.
func TestAdminOverviewHidesLast24hAndActions(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminUsage = func(ctx context.Context) (*usageping.Recent, error) {
			return &usageping.Recent{}, errors.New("errors table unreadable")
		}
		o.AdminAudit = func(ctx context.Context, limit int) ([]adminstate.AuditEntry, error) {
			return []adminstate.AuditEntry{{ID: "1", Actor: "dev", Action: "auth.reauth"}}, nil
		}
		o.AdminPostHogProjectURL = "https://us.posthog.com/project/123"
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	doc.AssertNone(`#last-24h`, `#admin-actions`, `[data-admin-posthog]`, `[data-admin-stat="Reviews this week"]`)

	_, hs, opts = testutil.NewTestServer(t)
	_, adminCookie = seedFeedbackAdmin(t, opts)
	adminOverviewDoc(t, hs.URL, adminCookie).AssertNone(`#last-24h`, `#admin-actions`)
}

// TestAdminOverviewStorageNeedsALook pins a warning check's row: its title,
// the check's sentence, a button to the page that handles it, and the
// check's own row and chip, with the rail's Storage line tinted.
func TestAdminOverviewStorageNeedsALook(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStatus = func(ctx context.Context) (*adminhealth.Status, error) {
			st := healthyAdminStatus()
			st.DiskFreeBytes = 2 << 30 // less than the 1.5 GiB of cache room plus the 1 GiB floor
			return st, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	doc := adminOverviewDoc(t, hs.URL, adminCookie)
	row := doc.One(`#attention [data-admin-needs="storage"]`)
	assertTextHas(t, row, "Cache disk is short")
	assertTextHas(t, row, "The cache disk has 2.0 GiB free")
	row.Assert(`[data-tone="amber"]`)
	row.AssertText(`a[href="/admin/storage"]`, "Storage")
	doc.Assert(`[data-admin-check="storage"][data-state="warn"] [data-admin-chip="warn"]`)
	doc.Assert(`[data-settings-rail-item="storage"] [data-tone="amber"]`)
	if got := adminRailStatus(doc, "storage"); got != "2.0 GiB free" {
		t.Errorf("rail Storage = %q; want the check's value", got)
	}
	doc.AssertText(`[data-settings-rail-item="storage"] [data-settings-rail-text] .font-console-mono`, "2.0 GiB")
}

// TestAdminOverviewCachesAndRefreshes pins the health cache: pages render
// the snapshot the refresh job loaded (with no job runner, the one pass at
// start) and never load it themselves, and ?refresh=1 re-reads it.
func TestAdminOverviewCachesAndRefreshes(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStatus = func(ctx context.Context) (*adminhealth.Status, error) {
			reads.Add(1)
			return healthyAdminStatus(), nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)

	adminOverviewHTML(t, hs.URL, adminCookie)
	adminOverviewHTML(t, hs.URL, adminCookie)
	if n := reads.Load(); n != 1 {
		t.Fatalf("status reads after two visits = %d; want 1 (the job's pass)", n)
	}
	resp := getWithCookie(t, hs.URL+"/admin?refresh=1", adminCookie)
	resp.Body.Close()
	if n := reads.Load(); n != 2 {
		t.Fatalf("status reads after refresh = %d; want 2", n)
	}
}

func TestAdminFeedbackShowsSubmissionDetails(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, cookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	form := url.Values{}
	form.Set("kind", "feature")
	form.Set("title", "Stack graph view")
	form.Set("details", "Visualize the review stack as a graph.")
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", "csrf-feedback")
	req.Header.Set("Referer", hs.URL+"/acme/api/reviews/R1/2")
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:131.0) Gecko/20100101 Firefox/131.0")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submit status = %d", resp.StatusCode)
	}

	items := opts.Feedback.List(req.Context())
	if len(items) != 1 {
		t.Fatalf("feedback items = %d; want 1", len(items))
	}
	if items[0].Page != "/acme/api/reviews/R1/2" {
		t.Fatalf("stored page = %q; want referer path", items[0].Page)
	}
	id := items[0].ID
	if _, err := opts.Feedback.Upvote(context.Background(), id, uid); err != nil {
		t.Fatalf("Upvote: %v", err)
	}
	if _, err := opts.Feedback.Respond(context.Background(), id, feedback.RespondInput{
		Response:      "Queued for the alpha dashboard pass.",
		ResponderULID: uid,
	}); err != nil {
		t.Fatalf("Respond: %v", err)
	}

	// The reply moved the feature request to Answered.
	admin := getWithCookie(t, hs.URL+"/admin/feedback?status=answered", adminCookie)
	defer admin.Body.Close()
	body, _ := io.ReadAll(admin.Body)
	doc := htmltest.Parse(t, string(body))
	item := doc.One(`[data-feedback-row="` + id + `"]`)
	item.AssertText("h3", "Stack graph view")
	item.AssertText(`[data-feedback-kind-chip="feature"]`, "Feature")
	item.AssertText(`[data-feedback-visibility]`, "Public")
	item.AssertText(`[data-feedback-votes="1"]`, "1 vote")
	if got := item.One(`[data-feedback-votes]`).Attr("title"); !strings.Contains(got, "feedback-user") {
		t.Fatalf("votes chip title = %q; want the voter", got)
	}
	item.AssertText(`[data-feedback-id]`, id[len(id)-6:])
	// The context line: the author links to their admin page, then the
	// age, page, browser, build and gs version.
	author := item.One(`[data-feedback-context] a[data-feedback-author="feedback-user"][href="/admin/users/feedback-user"]`)
	if author.Text() != "@feedback-user" {
		t.Fatalf("author link text = %q; want @feedback-user", author.Text())
	}
	if got := author.Attr("title"); !strings.Contains(got, "feedback-user@example.com") {
		t.Fatalf("author title = %q; want the full label with email", got)
	}
	item.AssertText(`[data-feedback-context] [data-feedback-page]`, "/acme/api/reviews/R1/2")
	item.AssertText(`[data-feedback-context] [data-feedback-browser]`, "Firefox 131 on Linux")
	if got := item.One(`[data-feedback-browser]`).Attr("title"); !strings.Contains(got, "Firefox/131.0") {
		t.Fatalf("browser title = %q; want the raw user agent", got)
	}
	item.AssertText(`[data-feedback-context] [data-feedback-build]`, "build dev")
	item.Assert(`[data-feedback-context] [data-feedback-age]`)
	item.AssertText(`[data-feedback-details]`, "Visualize the review stack as a graph.")
	// The reply shows under the details, and Respond becomes Edit reply.
	item.AssertText(`[data-feedback-reply-text]`, "Queued for the alpha dashboard pass.")
	if got := item.One(`[data-feedback-reply]`).Text(); !strings.Contains(got, "@feedback-user replied") {
		t.Fatalf("reply line = %q; want the responder", got)
	}
	item.AssertText(`[data-feedback-reply-open]`, "Edit reply")

	// Awaiting a reply, the default, does not list it.
	def := getWithCookie(t, hs.URL+"/admin/feedback", adminCookie)
	defer def.Body.Close()
	defBody, _ := io.ReadAll(def.Body)
	htmltest.Parse(t, string(defBody)).AssertNone(`[data-feedback-row="` + id + `"]`)
}

// TestAdminFeedbackStatusFilter covers the status filter: each report is
// listed under exactly one status, the segments count them (following the
// kind select), and ?kind= narrows the list.
func TestAdminFeedbackStatusFilter(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	ctx := context.Background()

	create := func(kind feedback.Kind, title string) string {
		t.Helper()
		item, err := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: kind, Title: title, AuthorULID: uid})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		return item.ID
	}
	awaitingBug := create(feedback.KindBug, "Awaiting bug")
	awaitingFeature := create(feedback.KindFeature, "Awaiting feature")
	answered := create(feedback.KindBug, "Answered bug")
	resolved := create(feedback.KindFeature, "Resolved feature")
	archived := create(feedback.KindBug, "Archived bug")
	if _, err := opts.Feedback.Respond(ctx, answered, feedback.RespondInput{Response: "On it.", ResponderULID: uid}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	// A resolved report with a reply is Resolved, not Answered.
	if _, err := opts.Feedback.Respond(ctx, resolved, feedback.RespondInput{Response: "Shipped.", ResponderULID: uid}); err != nil {
		t.Fatalf("Respond: %v", err)
	}
	if err := opts.Feedback.SetStatus(ctx, resolved, feedback.StatusResolved); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}
	if err := opts.Feedback.Archive(ctx, archived); err != nil {
		t.Fatalf("Archive: %v", err)
	}

	page := func(query string) htmltest.Node {
		t.Helper()
		resp := getWithCookie(t, hs.URL+"/admin/feedback"+query, adminCookie)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d", query, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return htmltest.Parse(t, string(body))
	}
	rows := func(doc htmltest.Node) []string {
		var ids []string
		for _, n := range doc.All(`#admin-feedback-sections [data-feedback-row]`) {
			ids = append(ids, n.Attr("data-feedback-row"))
		}
		return ids
	}

	for _, tc := range []struct {
		query   string
		current string
		want    []string
	}{
		{"", "awaiting", []string{awaitingFeature, awaitingBug}}, // newest first
		{"?status=answered", "answered", []string{answered}},
		{"?status=resolved", "resolved", []string{resolved}},
		{"?status=archived", "archived", []string{archived}},
		{"?status=bogus", "awaiting", []string{awaitingFeature, awaitingBug}},
		{"?kind=bug", "awaiting", []string{awaitingBug}},
		{"?status=resolved&kind=bug", "resolved", nil},
	} {
		doc := page(tc.query)
		if got := rows(doc); strings.Join(got, ",") != strings.Join(tc.want, ",") {
			t.Errorf("%q rows = %v; want %v", tc.query, got, tc.want)
		}
		doc.Assert(`[data-admin-filter] a[data-admin-segment="` + tc.current + `"][aria-current="page"]`)
		if tc.want == nil {
			doc.Assert(`[data-admin-feedback-empty]`)
		}
	}

	// Every status counts its reports; the kind select narrows the counts.
	all := page("")
	for key, want := range map[string]string{"awaiting": "Awaiting reply 2", "answered": "Answered 1", "resolved": "Resolved 1", "archived": "Archived 1"} {
		all.AssertText(`a[data-admin-segment="`+key+`"]`, want)
	}
	all.Assert(`a[data-admin-segment="answered"][href="/admin/feedback?status=answered"]`)
	all.Assert(`a[data-admin-segment="awaiting"][href="/admin/feedback"]`)
	bugs := page("?kind=bug")
	bugs.AssertText(`a[data-admin-segment="awaiting"]`, "Awaiting reply 1")
	bugs.AssertText(`a[data-admin-segment="resolved"]`, "Resolved 0")
	bugs.Assert(`a[data-admin-segment="archived"][href="/admin/feedback?kind=bug&status=archived"]`)
	bugs.Assert(`select[name="kind"] option[value="bug"][selected]`)

	// The awaiting report offers Respond, Resolve and Archive; its reply
	// box carries Send reply and Send and resolve. Archived reports offer
	// Restore only.
	item := all.One(`[data-feedback-row="` + awaitingBug + `"]`)
	item.AssertText(`[data-feedback-reply-open]`, "Respond")
	item.Assert(
		`form[hx-post="/admin/feedback/`+awaitingBug+`/resolve"][hx-target="#admin-feedback-sections"][hx-swap="outerHTML"]`,
		`form[hx-post="/admin/feedback/`+awaitingBug+`/archive"]`,
		`form#feedback-reply-`+awaitingBug+`[hx-post="/admin/feedback/`+awaitingBug+`/respond"] textarea[name="response"]`,
		`button[form="feedback-reply-`+awaitingBug+`"][data-feedback-respond]`,
		`button[form="feedback-reply-`+awaitingBug+`"][name="resolve"][value="1"]`,
		`form input[type="hidden"][name="status"][value="awaiting"]`,
	)
	item.AssertText(`[data-feedback-kind-chip="bug"]`, "Bug")
	item.AssertNone(`[data-feedback-votes]`) // votes are for features
	arch := page("?status=archived").One(`[data-feedback-row="` + archived + `"]`)
	arch.Assert(`form[hx-post="/admin/feedback/` + archived + `/restore"]`)
	arch.AssertNone(`[data-feedback-reply-open]`, `form[hx-post$="/archive"]`, `form[hx-post$="/resolve"]`)
	arch.Assert(`[data-feedback-archived-age]`)
}

// postAdminFeedback issues an htmx POST to an admin feedback mutation route as
// the given (admin) session. A nil form sends an empty body (toggle actions);
// a non-nil form is url-encoded (the respond action).
func postAdminFeedback(t *testing.T, url string, cookie *http.Cookie, form url.Values) *http.Response {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(http.MethodPost, url, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	req.Header.Set("X-CSRF-Token", "csrf-feedback")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

// TestAdminFeedbackResolveArchiveRestore drives the resolve -> archive ->
// restore lifecycle through the POST handlers, asserting each mutates the
// store and returns the re-rendered board fragment.
func TestAdminFeedbackResolveArchiveRestore(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	item, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{
		Kind:       feedback.KindFeature,
		Title:      "Stack graph view",
		Details:    "Visualize the review stack as a graph.",
		AuthorULID: uid,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Resolve from the awaiting list: the store flips to resolved and the
	// fragment is the awaiting list again, which no longer holds it, with
	// the counts moved.
	resp := postAdminFeedback(t, hs.URL+"/admin/feedback/"+item.ID+"/resolve", adminCookie, url.Values{"status": {"awaiting"}})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resolve status = %d; body=%s", resp.StatusCode, body)
	}
	if got, _ := opts.Feedback.Get(context.Background(), item.ID); got.Status != feedback.StatusResolved {
		t.Fatalf("status after resolve = %q; want resolved", got.Status)
	}
	doc := htmltest.Parse(t, string(body))
	doc.Assert(`#admin-feedback-sections[data-admin-feedback-status="awaiting"]`)
	doc.AssertNone(`[data-feedback-row="` + item.ID + `"]`)
	doc.AssertText(`a[data-admin-segment="resolved"]`, "Resolved 1")

	// The resolved list offers Reopen in place of Resolve.
	resolved := getWithCookie(t, hs.URL+"/admin/feedback?status=resolved", adminCookie)
	resBody, _ := io.ReadAll(resolved.Body)
	resolved.Body.Close()
	row := htmltest.Parse(t, string(resBody)).One(`[data-feedback-row="` + item.ID + `"]`)
	row.Assert(`form[hx-post="/admin/feedback/` + item.ID + `/reopen"]`)
	row.AssertNone(`form[hx-post$="/resolve"]`, `button[name="resolve"]`)

	// Archive from the resolved list: the item leaves the active set and
	// lands in the archived one.
	resp = postAdminFeedback(t, hs.URL+"/admin/feedback/"+item.ID+"/archive", adminCookie, url.Values{"status": {"resolved"}})
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("archive status = %d; body=%s", resp.StatusCode, body)
	}
	if list := opts.Feedback.List(context.Background()); len(list) != 0 {
		t.Fatalf("List after archive = %d; want 0", len(list))
	}
	if arch := opts.Feedback.ListArchived(context.Background()); len(arch) != 1 {
		t.Fatalf("ListArchived after archive = %d; want 1", len(arch))
	}
	doc = htmltest.Parse(t, string(body))
	doc.Assert(`#admin-feedback-sections[data-admin-feedback-status="resolved"]`)
	doc.AssertNone(`[data-feedback-row="` + item.ID + `"]`)
	doc.AssertText(`a[data-admin-segment="archived"]`, "Archived 1")

	// Restore from the archived list: the item returns to the active set
	// with its resolved status preserved.
	resp = postAdminFeedback(t, hs.URL+"/admin/feedback/"+item.ID+"/restore", adminCookie, url.Values{"status": {"archived"}})
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore status = %d; body=%s", resp.StatusCode, body)
	}
	htmltest.Parse(t, string(body)).Assert(`#admin-feedback-sections[data-admin-feedback-status="archived"] [data-admin-feedback-empty]`)
	if list := opts.Feedback.List(context.Background()); len(list) != 1 {
		t.Fatalf("List after restore = %d; want 1", len(list))
	}
	if got, _ := opts.Feedback.Get(context.Background(), item.ID); got.Status != feedback.StatusResolved {
		t.Fatalf("status after restore = %q; want resolved preserved", got.Status)
	}

	// Reopen: back to awaiting a reply.
	resp = postAdminFeedback(t, hs.URL+"/admin/feedback/"+item.ID+"/reopen", adminCookie, url.Values{"status": {"resolved"}})
	resp.Body.Close()
	if got, _ := opts.Feedback.Get(context.Background(), item.ID); got.Status != feedback.StatusOpen {
		t.Fatalf("status after reopen = %q; want open", got.Status)
	}
}

// TestAdminFeedbackRespond asserts the respond POST records the response with
// the acting admin as responder and echoes it in the re-rendered fragment.
func TestAdminFeedbackRespond(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := seedFeedbackUser(t, opts)
	adminULID, adminCookie := seedFeedbackAdmin(t, opts)

	item, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{
		Kind:       feedback.KindBug,
		Title:      "Tree pane crash",
		AuthorULID: uid,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	form := url.Values{"response": {"Fixed in the next patch."}, "status": {"answered"}, "kind": {"bug"}}
	resp := postAdminFeedback(t, hs.URL+"/admin/feedback/"+item.ID+"/respond", adminCookie, form)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("respond status = %d; body=%s", resp.StatusCode, body)
	}
	got, _ := opts.Feedback.Get(context.Background(), item.ID)
	if got.Response != "Fixed in the next patch." {
		t.Fatalf("stored response = %q; want the submitted text", got.Response)
	}
	if got.ResponderULID != adminULID {
		t.Fatalf("responder = %q; want acting admin %q", got.ResponderULID, adminULID)
	}
	// The reply moved it to Answered; the fragment is the list the form
	// came from (answered, bugs only), which now shows it with its reply.
	doc := htmltest.Parse(t, string(body))
	doc.Assert(`#admin-feedback-sections[data-admin-feedback-status="answered"]`)
	doc.Assert(`select[name="kind"] option[value="bug"][selected]`)
	doc.One(`[data-feedback-row="`+item.ID+`"]`).AssertText(`[data-feedback-reply-text]`, "Fixed in the next patch.")

	// Send and resolve: the reply is saved and the item resolved at once.
	other, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{
		Kind:       feedback.KindFeature,
		Title:      "Dark mode",
		AuthorULID: uid,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	form = url.Values{"response": {"Shipped today."}, "resolve": {"1"}, "status": {"awaiting"}}
	resp = postAdminFeedback(t, hs.URL+"/admin/feedback/"+other.ID+"/respond", adminCookie, form)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("send and resolve status = %d; body=%s", resp.StatusCode, body)
	}
	got, _ = opts.Feedback.Get(context.Background(), other.ID)
	if got.Response != "Shipped today." || got.Status != feedback.StatusResolved {
		t.Fatalf("after send and resolve: response %q, status %q; want the reply and resolved", got.Response, got.Status)
	}
	htmltest.Parse(t, string(body)).AssertNone(`[data-feedback-row="` + other.ID + `"]`)
}

// TestAdminFeedbackRespondWhitespaceRejected asserts a whitespace-only respond
// (which passes the textarea's client-side required but is rejected server-side
// by normalizeRespondInput) returns 422 and leaves the stored row untouched, so
// htmx declines the swap and preserves the admin's typed text instead of the
// handler falsely rendering success.
func TestAdminFeedbackRespondWhitespaceRejected(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := seedFeedbackUser(t, opts)
	adminULID, adminCookie := seedFeedbackAdmin(t, opts)

	item, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{
		Kind:       feedback.KindBug,
		Title:      "Tree pane crash",
		AuthorULID: uid,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Seed an existing response so "unchanged" is a real before/after check.
	if _, err := opts.Feedback.Respond(context.Background(), item.ID, feedback.RespondInput{
		Response:      "Original response.",
		ResponderULID: adminULID,
	}); err != nil {
		t.Fatalf("seed Respond: %v", err)
	}

	form := url.Values{}
	form.Set("response", "   \t \n  ")
	resp := postAdminFeedback(t, hs.URL+"/admin/feedback/"+item.ID+"/respond", adminCookie, form)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("whitespace respond status = %d; want 422; body=%s", resp.StatusCode, body)
	}

	got, _ := opts.Feedback.Get(context.Background(), item.ID)
	if got.Response != "Original response." {
		t.Fatalf("stored response = %q; want the seeded text left unchanged", got.Response)
	}
	if got.ResponderULID != adminULID {
		t.Fatalf("responder = %q; want the seeded admin left unchanged %q", got.ResponderULID, adminULID)
	}
}
