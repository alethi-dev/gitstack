package server_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// fakeAdminStorage is the provider fixture for the storage pages:
//
//	dev/site    matching, version 4
//	dev/api     mismatched: its connectivity check failed
//	dev/web     behind: two pushes wait for their replay
//	01GONE      deleted, known by id only, purged after Dec 7
//
// with deletes paused by ops and the bucket not linked yet.
func fakeAdminStorage(o *server.Options) {
	now := time.Now()
	purgeAt := time.Date(now.Year(), time.December, 7, 3, 31, 31, 0, time.UTC)
	o.AdminStorageReport = func(context.Context) (*gitserver.StorageReport, error) {
		return &gitserver.StorageReport{
			Mode: "core", Ready: true,
			LinkError:    "repocache: not linked: run gsadmin storage bind",
			DeletesPause: &gitserver.StoragePause{Paused: true, At: now.Add(-3 * time.Minute), By: "ops", Reason: "restoring Postgres"},
			Repos: []gitserver.StorageRepo{
				{Repo: gitserver.RepoIDFor("01S", "dev", "site"), State: gitserver.StorageMatching, Version: 4, LastFullCheck: now.Add(-time.Hour), LastCheck: now.Add(-2 * time.Minute)},
				{Repo: gitserver.RepoIDFor("01A", "dev", "api"), State: gitserver.StorageMismatched, Version: 7, Problem: gitserver.StorageCheckFailed,
					Reason: "connectivity check: missing blob 0123456789ab", CheckKind: "connectivity", CheckError: "connectivity check: missing blob 0123456789ab"},
				{Repo: gitserver.RepoIDFor("01W", "dev", "web"), State: gitserver.StorageBehind, Problem: gitserver.StoragePushesWaiting,
					Reason: "2 pushes wait for their replay", PendingPushes: 2, PendingSince: now.Add(-time.Hour)},
				{Repo: gitserver.RepoID{ID: "01GONE"}, State: gitserver.StorageDeleted, Problem: gitserver.StoragePurgeWaiting,
					Reason: "marked deleted, waiting for the purge", DeletedAt: purgeAt.Add(-7 * 24 * time.Hour), PurgeAt: purgeAt},
			},
			Core: &gitserver.StorageCoreState{Holder: "host-dabc", LeasesHeld: 1,
				Replays: gitserver.StorageReplays{Waiting: 1, Repos: 1, Oldest: now.Add(-time.Minute)},
				Cache:   gitserver.StorageCache{Bytes: 2 << 20, Budget: 1 << 30, Repos: 3}},
		}, nil
	}
	o.AdminStorageExplain = func(_ context.Context, ns, name string, verbose bool) (*gitserver.StorageExplain, error) {
		if ns == "dev" && name == "slow" {
			return nil, fmt.Errorf("%w: explain stopped after 30s", gitserver.ErrStorageTimedOut)
		}
		if ns != "dev" || name != "api" {
			return nil, adminstate.ErrRepoNotFound
		}
		repo := gitserver.RepoIDFor("01A", "dev", "api")
		return &gitserver.StorageExplain{
			Mode: "core", Ready: true, Stored: true, DefaultBranch: "main",
			Status: gitserver.StorageRepo{Repo: repo, State: gitserver.StorageMismatched, Problem: gitserver.StorageCheckFailed, Version: 7, Refs: 12,
				Reason: "connectivity check: missing blob 0123456789ab", CheckKind: "connectivity", CheckError: "connectivity check: missing blob 0123456789ab"},
			Checks: gitserver.StorageCheckRecord{Generation: 1, HasPassed: true, PassedVersion: 7, PassedAt: now.Add(-time.Minute), Failing: true, FailedKind: "connectivity"},
			Packs:  gitserver.StoragePackCounts{Live: 2, LiveBytes: 4096, Files: 5, Unrecorded: []string{"repos/01A/packs/x.pack"}},
			Pause:  &gitserver.StoragePause{Paused: true, At: now.Add(-3 * time.Minute), By: "ops", Reason: "restoring Postgres"},
			Problems: []gitserver.StorageProblem{
				{Severity: "fail", Code: "check_failed", Repo: repo, What: "The connectivity check failed 1m0s ago: missing blob 0123456789ab.",
					Fix: "gsadmin storage check dev/api", Guide: "docs/guides/cloud-storage/README.md#an-integrity-check-failed"},
				{Severity: "warn", Code: "unrecorded_files", Repo: repo, What: "1 bucket files have no pack row.",
					Fix: "mage storage bucket ls --recursive repos/01A/packs/", Guide: "docs/guides/cloud-storage/README.md#unrecorded-bucket-files"},
				{Severity: "warn", Code: "deletes_paused", What: "Deletes are paused.", Fix: "gsadmin storage resume-deletes", Guide: "docs/guides/cloud-storage/README.md#deletes-are-paused"},
			},
			Detail: &gitserver.StorageExplainDetail{
				Refs:  []gitserver.StorageRefRow{{Name: "refs/heads/main", Target: "0123456789abcdef0123", Version: 7, Changed: now}, {Name: "refs/heads/gone", Version: 6, Changed: now}},
				Files: []gitserver.StorageBucketFile{{Key: "repos/01A/packs/x.pack", Size: 10, Account: gitserver.FileUnrecorded}},
			},
		}, nil
	}
}

func TestAdminStoragePagesRequireAdmin(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminStorage)
	_, memberCookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	for _, path := range []string{"/admin/storage", "/admin/storage/dev/api"} {
		anon, err := http.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		anon.Body.Close()
		if anon.StatusCode != http.StatusNotFound {
			t.Fatalf("anonymous %s = %d; want 404", path, anon.StatusCode)
		}
		member := getWithCookie(t, hs.URL+path, memberCookie)
		member.Body.Close()
		if member.StatusCode != http.StatusNotFound {
			t.Fatalf("non-admin %s = %d; want 404", path, member.StatusCode)
		}
		admin := getWithCookie(t, hs.URL+path, adminCookie)
		body, _ := io.ReadAll(admin.Body)
		admin.Body.Close()
		if admin.StatusCode != http.StatusOK || !strings.Contains(string(body), `aria-label="Admin sections"`) {
			t.Fatalf("admin %s = %d; body=%s", path, admin.StatusCode, body)
		}
	}
}

// The list: the pause banner, the state filter (a dot on the states that
// need a look), a row per repo with its state chip, an explain link for
// named repos, and the first problem; no control posts anything.
func TestAdminStorageListRenders(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminStorage)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	html := adminGetHTML(t, hs.URL+"/admin/storage", adminCookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`[data-admin-storage-pause]`,
		`[data-admin-storage-notlinked] svg`,
		`[data-admin-storage-deletesoff] svg`,
		`#storage [data-admin-filter] [data-admin-segment="all"][aria-current="page"]`,
		`[data-admin-segment="mismatched"] .bg-console-del`,
		`[data-admin-segment="behind"] .bg-console-amber`,
		`#core [data-admin-storage-core="replays"] [data-tone="amber"]`,
		`tr[data-admin-storage-repo="dev/site"][data-state="matching"] [data-admin-storage-state="matching"] svg`,
		`tr[data-admin-storage-repo="dev/api"][data-state="mismatched"] a[href="/admin/storage/dev/api"]`,
		`tr[data-admin-storage-repo="01GONE"][data-state="deleted"]`,
		`a[href="/admin/storage"][aria-current="page"]`,
	)
	if n := doc.Count(`tr[data-admin-storage-repo="01GONE"] a`); n != 0 {
		t.Fatalf("an id-only repo has %d links", n)
	}
	doc.AssertNone(`[data-admin-segment="matching"] .rounded-full`)
	doc.AssertText(`#storage [data-admin-aside]`, "1 of 4 matching")
	for seg, n := range map[string]string{"all": "4", "matching": "1", "behind": "1", "mismatched": "1", "deleted": "1"} {
		if got := doc.One(`[data-admin-segment="` + seg + `"]`).Text(); !strings.HasSuffix(got, " "+n) {
			t.Errorf("%s segment = %q; want a count of %s", seg, got, n)
		}
	}
	for _, want := range []string{
		"Deletes paused", "restoring Postgres", "by ops, 3m ago",
		"Not linked", "repocache: not linked: run gsadmin storage bind", "Deletes off (this deployment)",
		"Full check", "Repositories in the storage core", "/static/admin-lists.js",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("storage list missing %q; body=%s", want, html)
		}
	}
	for _, banned := range []string{"<form", "<button", "hx-post", "<script>"} {
		if strings.Contains(html[strings.Index(html, `id="storage-title"`):], banned) {
			t.Fatalf("the read-only storage page has %q", banned)
		}
	}
	// Problems are short labels: a chip where it is a problem, a plain
	// fact for a deleted repo's purge date, the full text in the tooltip.
	for repo, want := range map[string]struct{ kind, text, title string }{
		"dev/site": {"", "-", ""},
		"dev/api":  {"check_failed", "Check failed", "connectivity check: missing blob 0123456789ab"},
		"dev/web":  {"pushes_waiting", "2 pushes waiting", "2 pushes wait for the replay, the oldest since "},
		"01GONE":   {"purge_waiting", "Purge Dec 7", "Purge after " + time.Now().Format("2006") + "-12-07T03:31:31Z"},
	} {
		cell := doc.One(`tr[data-admin-storage-repo="` + repo + `"] [data-admin-storage-problem]`)
		if got := cell.Attr("data-admin-storage-problem"); got != want.kind {
			t.Errorf("%s problem kind = %q; want %q", repo, got, want.kind)
		}
		if got := cell.Text(); got != want.text {
			t.Errorf("%s problem = %q; want %q", repo, got, want.text)
		}
		if got := cell.Attr("title"); !strings.HasPrefix(got, want.title) {
			t.Errorf("%s problem title = %q; want it to start %q", repo, got, want.title)
		}
	}
	doc.Assert(
		`tr[data-admin-storage-repo="dev/api"] [data-admin-storage-problem] .bg-console-del-bg`,
		`tr[data-admin-storage-repo="dev/web"] [data-admin-storage-problem] .bg-console-amber\/10 .font-semibold`,
		`tr[data-admin-storage-repo="01GONE"] [data-admin-storage-problem] .font-console-mono`,
	)
	doc.AssertNone(`tr[data-admin-storage-repo="01GONE"] [data-admin-storage-problem] .rounded-\[3px\]`)
}

// Each kind of mismatch gets its own short red label.
func TestAdminStorageMismatchLabels(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStorageReport = func(context.Context) (*gitserver.StorageReport, error) {
			return &gitserver.StorageReport{Mode: "core", Ready: true, Linked: true, DeletesOn: true, Core: &gitserver.StorageCoreState{},
				Repos: []gitserver.StorageRepo{
					{Repo: gitserver.RepoIDFor("01N", "dev", "lost"), State: gitserver.StorageMismatched, Problem: gitserver.StorageNotStored},
					{Repo: gitserver.RepoIDFor("01D", "dev", "gone"), State: gitserver.StorageMismatched, Problem: gitserver.StorageDeletedListed, DeletedAt: time.Now()},
					{Repo: gitserver.RepoID{ID: "01ORPHAN"}, State: gitserver.StorageMismatched, Problem: gitserver.StorageNotListed},
					{Repo: gitserver.RepoIDFor("01P", "dev", "stuck"), State: gitserver.StorageMismatched, Problem: gitserver.StoragePendingUnread,
						Reason: "cannot read the pending pushes: connection refused"},
				}}, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/storage", adminCookie))
	for repo, want := range map[string]string{
		"dev/lost":  "Not in storage",
		"dev/gone":  "Deleted, still listed",
		"01ORPHAN":  "Not listed",
		"dev/stuck": "Pushes unreadable",
	} {
		sel := `tr[data-admin-storage-repo="` + repo + `"] [data-admin-storage-problem]`
		doc.AssertText(sel, want)
		doc.Assert(sel + ` .bg-console-del-bg`)
	}
	if got := doc.One(`tr[data-admin-storage-repo="dev/stuck"] [data-admin-storage-problem]`).Attr("title"); got != "cannot read the pending pushes: connection refused" {
		t.Errorf("unreadable pushes title = %q", got)
	}
	if strings.Contains(doc.HTML(), "truth") {
		t.Error("the storage list still says the truth")
	}
}

// The repo page is the explain view: the problems with their fixes and
// guide sections (the pause stays in its banner), the blocks, and the -v
// tables, collapsed.
func TestAdminStorageRepoRenders(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminStorage)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	html := adminGetHTML(t, hs.URL+"/admin/storage/dev/api", adminCookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(
		`[data-admin-storage-state="mismatched"]`,
		`[data-admin-storage-pause]`,
		`[data-admin-storage-problem-code="check_failed"][data-severity="fail"] svg`,
		`[data-admin-storage-problem-code="unrecorded_files"][data-severity="warn"]`,
		`details[data-admin-storage-table="refs"]`,
		`details[data-admin-storage-table="files"]`,
	)
	if n := doc.Count(`[data-admin-storage-problem-code="deletes_paused"]`); n != 0 {
		t.Fatal("the pause is listed as a problem as well as in its banner")
	}
	if n := doc.Count(`details[open]`); n != 0 {
		t.Fatalf("%d detail tables start open", n)
	}
	// No push waits for its replay, so the section is left out.
	doc.AssertNone(`#replays`)
	doc.AssertText(`[data-admin-detail-head] h2`, "dev/api")
	doc.AssertNone(`[data-admin-detail-sub]`)
	doc.AssertNone(`#state [data-admin-storage-staterow="state"]`)
	doc.AssertText(`[data-admin-storage-problem-code="check_failed"] [data-admin-storage-problem-title]`, "Connectivity check failed")
	doc.AssertText(`[data-admin-storage-problem-code="check_failed"] [data-admin-storage-action]`, "Fix the cause, then run the check again.")
	doc.Assert(`[data-admin-storage-problem-code="check_failed"] details[data-admin-storage-problem-details]:not([open]) code[data-admin-storage-fix]`)
	doc.AssertText(`#state [data-admin-storage-staterow="check"] .bg-console-del-bg`, "connectivity failing")
	doc.AssertText(`#state [data-admin-storage-staterow="error"] [data-admin-row-sub]`, "missing blob 0123456789ab")
	doc.Assert(`[data-admin-detail-head] a[href="/admin/storage"]`, `[data-admin-detail-head] [data-admin-storage-state="mismatched"] svg`)
	for _, want := range []string{
		"Storage: dev/api", "gsadmin storage check dev/api", "docs/guides/cloud-storage/README.md#an-integrity-check-failed",
		"Refs in storage",
		"passed 1m ago, version 7, swaps 0", "2 (4.0 KiB)", ">unrecorded<", ">tombstone<", "2 rows",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("repo page missing %q; body=%s", want, html)
		}
	}
	if slow := adminGetHTML(t, hs.URL+"/admin/storage/dev/slow", adminCookie); !strings.Contains(slow, "data-admin-storage-notready") || !strings.Contains(slow, "explain stopped after 30s") {
		t.Fatalf("a timed-out explain does not say so; body=%s", slow)
	}
	resp := getWithCookie(t, hs.URL+"/admin/storage/dev/nope", adminCookie)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown repo = %d; want 404", resp.StatusCode)
	}
}

// No providers renders the unavailable state; a server with no storage
// view says so.
func TestAdminStoragePagesWithoutTheStorage(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	for _, path := range []string{"/admin/storage", "/admin/storage/dev/api"} {
		if html := adminGetHTML(t, hs.URL+path, adminCookie); !strings.Contains(html, "Admin data is unavailable on this server.") {
			t.Fatalf("%s missing the unavailable state; body=%s", path, html)
		}
	}
	_, hs, opts = testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStorageReport = func(context.Context) (*gitserver.StorageReport, error) {
			return &gitserver.StorageReport{Mode: "off"}, nil
		}
		o.AdminStorageExplain = func(context.Context, string, string, bool) (*gitserver.StorageExplain, error) { return nil, nil }
	})
	_, adminCookie = seedFeedbackAdmin(t, opts)
	for _, path := range []string{"/admin/storage", "/admin/storage/dev/api"} {
		if html := adminGetHTML(t, hs.URL+path, adminCookie); !strings.Contains(html, "data-admin-storage-off") || !strings.Contains(html, "This server has no storage view.") {
			t.Fatalf("%s missing the off state; body=%s", path, html)
		}
	}
}

// A linked bucket with deletes on shows neither the Not linked nor the
// Deletes off banner.
func TestAdminStorageNotLinkedBannerOnlyWhenUnlinked(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStorageReport = func(context.Context) (*gitserver.StorageReport, error) {
			return &gitserver.StorageReport{Mode: "core", Ready: true, Linked: true, DeletesOn: true, Core: &gitserver.StorageCoreState{}}, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	html := adminGetHTML(t, hs.URL+"/admin/storage", adminCookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(`[data-admin-segment="matching"]`)
	if n := doc.Count(`[data-admin-storage-notlinked]`) + doc.Count(`[data-admin-storage-deletesoff]`); n != 0 {
		t.Fatalf("%d Not linked or Deletes off banners", n)
	}
}

// The list shows the core's rows (the writer, caches, replays, leases,
// the scheduled jobs' runs), a replay waiting past the alarm in red, and a
// repo's page lists its pushes waiting for their replay.
func TestAdminStorageCoreSummaryAndReplays(t *testing.T) {
	t.Parallel()
	now := time.Now()
	repo := gitserver.RepoIDFor("01S", "dev", "site")
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStorageReport = func(context.Context) (*gitserver.StorageReport, error) {
			return &gitserver.StorageReport{Mode: "core", Ready: true, Linked: true, DeletesOn: true,
				Repos: []gitserver.StorageRepo{{Repo: repo, State: gitserver.StorageBehind, Version: 4, PendingPushes: 1,
					Reason: "1 pushes wait for their replay", LastFullCheck: now.Add(-time.Hour)}},
				Core: &gitserver.StorageCoreState{Holder: "host-dabc", LeasesHeld: 1,
					Replays:   gitserver.StorageReplays{Waiting: 1, Repos: 1, Oldest: now.Add(-20 * time.Minute)},
					Cache:     gitserver.StorageCache{Bytes: 2 << 20, Budget: 1 << 30, Repos: 3},
					Schedules: []gitserver.StorageSchedule{{Job: "full_check", LastRun: now.Add(-time.Hour)}, {Job: "audit"}}},
			}, nil
		}
		o.AdminStorageExplain = func(context.Context, string, string, bool) (*gitserver.StorageExplain, error) {
			return &gitserver.StorageExplain{Mode: "core", Ready: true, Stored: true,
				Status:  gitserver.StorageRepo{Repo: repo, State: gitserver.StorageBehind, Reason: "1 pushes wait for their replay", Refs: 3, PendingPushes: 1},
				Replays: []gitserver.StoragePendingPush{{ID: "01PUSH", Refs: []string{"refs/heads/main absent -> 0123456789ab"}, Created: now.Add(-20 * time.Minute)}},
			}, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/storage", adminCookie))
	doc.Assert(`[data-admin-storage-core="replays"] [data-tone="red"]`)
	for key, want := range map[string]string{
		"writer":    "host-dabc",
		"caches":    "3 caches, 2.0 MiB of a 1.0 GiB budget",
		"evictions": "0 since this server started",
		"replays":   "1, the oldest 20m ago",
		"leases":    "1 held, 0 expired",
		"runs":      "full check 1h ago, audit never",
	} {
		doc.AssertText(`[data-admin-storage-core="`+key+`"] [data-admin-row-sub]`, want)
	}
	html := adminGetHTML(t, hs.URL+"/admin/storage/dev/site", adminCookie)
	for _, want := range []string{`id="replays"`, "1 push waits for its replay", "01PUSH", "refs/heads/main absent -&gt; 0123456789ab", "Refs in storage"} {
		if !strings.Contains(html, want) {
			t.Errorf("the core's repo page lacks %q; body=%s", want, html)
		}
	}
}

// ?state= narrows the rows to one state; the counts keep spanning every
// repo, and an unknown state shows them all.
func TestAdminStorageStateFilter(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServerWithOptions(t, fakeAdminStorage)
	_, adminCookie := seedFeedbackAdmin(t, opts)
	for _, tc := range []struct{ query, rows string }{
		{"", "dev/site,dev/api,dev/web,01GONE"},
		{"?state=behind", "dev/web"},
		{"?state=mismatched", "dev/api"},
		{"?state=deleted", "01GONE"},
		{"?state=bogus", "dev/site,dev/api,dev/web,01GONE"},
	} {
		html := adminGetHTML(t, hs.URL+"/admin/storage"+tc.query, adminCookie)
		if got := strings.Join(adminRowOrder(html, "data-admin-storage-repo"), ","); got != tc.rows {
			t.Errorf("%q rows = %s; want %s", tc.query, got, tc.rows)
		}
		doc := htmltest.Parse(t, html)
		if got := doc.One(`[data-admin-segment="all"]`).Text(); got != "All 4" {
			t.Errorf("%q all segment = %q", tc.query, got)
		}
	}
	doc := htmltest.Parse(t, adminGetHTML(t, hs.URL+"/admin/storage?state=behind", adminCookie))
	doc.Assert(`[data-admin-segment="behind"][aria-current="page"][href="/admin/storage?state=behind"]`, `[data-admin-segment="all"][href="/admin/storage"]`)
}

// A deleted repo's page says when it was deleted and when the purge may
// remove it, in plain rows rather than the storage's sentence.
func TestAdminStorageRepoDeletedRows(t *testing.T) {
	t.Parallel()
	deleted := time.Date(2026, time.November, 30, 3, 31, 31, 0, time.UTC)
	repo := gitserver.RepoIDFor("01OLD", "dev", "old")
	_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) {
		o.AdminStorageExplain = func(context.Context, string, string, bool) (*gitserver.StorageExplain, error) {
			return &gitserver.StorageExplain{Mode: "core", Ready: true, Stored: true,
				Status: gitserver.StorageRepo{Repo: repo, State: gitserver.StorageDeleted, Problem: gitserver.StoragePurgeWaiting,
					Reason:    "marked deleted in the truth; the purge removes it after 2026-12-07T03:31:31Z",
					DeletedAt: deleted, PurgeAt: deleted.Add(7 * 24 * time.Hour)},
				Problems: []gitserver.StorageProblem{{Severity: "fail", Code: "deleted_in_truth", Repo: repo,
					What: "The app lists this repo but storage marks it deleted since 2026-11-30T03:31:31Z, so it reads as not found.",
					Fix:  `mage storage psql "SELECT * FROM repo_state"`, Guide: "docs/guides/cloud-storage/README.md#the-app-and-the-truth-disagree-on-a-repo"}},
			}, nil
		}
	})
	_, adminCookie := seedFeedbackAdmin(t, opts)
	html := adminGetHTML(t, hs.URL+"/admin/storage/dev/old", adminCookie)
	doc := htmltest.Parse(t, html)
	doc.Assert(`[data-admin-detail-head] [data-admin-storage-state="deleted"]`)
	var keys []string
	for _, row := range doc.All(`#state [data-admin-storage-staterow]`) {
		keys = append(keys, row.Attr("data-admin-storage-staterow"))
	}
	if got := strings.Join(keys, " "); got != "deleted purge" {
		t.Errorf("state rows = %q; want deleted purge", got)
	}
	prob := doc.One(`[data-admin-storage-problem-code="deleted_in_truth"]`)
	prob.AssertText(`[data-admin-storage-problem-title]`, "Deleted in storage, still listed by the app")
	prob.AssertText(`[data-admin-storage-action]`, "Delete the repo in the app, or clear the delete mark.")
	prob.Assert(`details:not([open]) code[data-admin-storage-fix]`)
	assertTextHas(t, prob.One(`details`), "deleted since Nov 30, 2026 03:31 UTC, so")
	for key, want := range map[string]string{
		"deleted": "Deleted Nov 30, 2026 03:31 UTC",
		"purge":   "Purge after Dec 7, 2026 03:31 UTC",
	} {
		doc.AssertText(`#state [data-admin-storage-staterow="`+key+`"]`, want)
	}
	if strings.Contains(html, "in the truth") || strings.Contains(html, "purge removes it") || strings.Contains(html, "T03:31:31Z") {
		t.Errorf("the deleted repo's page shows the raw reason; body=%s", html)
	}
}
