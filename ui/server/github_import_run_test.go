package server_test

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// nopImporter never runs: these tests read and change batches without a
// worker draining them.
type nopImporter struct{}

func (nopImporter) ImportRepo(context.Context, string, importbatch.Item) importbatch.Result {
	return importbatch.Result{}
}
func (nopImporter) EnsureOrg(context.Context, string, importbatch.Item) importbatch.Result {
	return importbatch.Result{}
}
func (nopImporter) Backfill(context.Context, string, string) error { return nil }

// blockingProvider answers every branch-rule read with a ruleset that
// requires a pull request.
type blockingProvider struct{ noRulesProvider }

func (blockingProvider) BranchProtection(_ context.Context, _ registry.GitHubLink, branch string) (githubapp.BranchProtection, error) {
	return githubapp.BranchProtection{Branch: branch, Rules: []githubapp.ProtectionRule{
		{Kind: "pull_request", Source: `ruleset "main-protection"`, Blocks: true},
	}}, nil
}

// noRulesProvider answers every branch-rule read with no rules.
type noRulesProvider struct{ githubapp.Provider }

func (noRulesProvider) BranchProtection(_ context.Context, _ registry.GitHubLink, branch string) (githubapp.BranchProtection, error) {
	return githubapp.BranchProtection{Branch: branch}, nil
}

func (noRulesProvider) PeekBranchProtection(registry.GitHubLink, string) (githubapp.BranchProtection, bool) {
	return githubapp.BranchProtection{}, false
}

type importRunFixture struct {
	base    string
	sid     string
	viewer  string
	batches *importbatch.Store
	opts    uiserver.Options
}

func newImportRunFixture(t *testing.T, listing uiserver.GitHubImportListing) importRunFixture {
	t.Helper()
	return newImportRunFixtureWith(t, listing, noRulesProvider{})
}

func newImportRunFixtureWith(t *testing.T, listing uiserver.GitHubImportListing, provider githubapp.Provider) importRunFixture {
	t.Helper()
	var f importRunFixture
	_, hs, opts := testutil.NewTestServerWithDB(t, func(opts *uiserver.Options, sqlDB *sql.DB) {
		opts.GitHubAppEnabled = true
		opts.GitHubAppMode = "local"
		opts.GitHubImportListing = func(context.Context, uiserver.GitHubImportListingRequest) (uiserver.GitHubImportListing, error) {
			return listing, nil
		}
		f.batches = importbatch.NewStore(sqlDB, sqlDB)
		opts.ImportBatches = f.batches
		opts.ImportWorker = importbatch.NewWorker(f.batches, nopImporter{})
		opts.GitHubAppProvider = provider
	})
	f.base, f.opts = hs.URL, opts
	f.viewer, _ = ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{ULID: f.viewer, Handle: "alice", GitHubID: 1, GitHubLogin: "alice", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	f.sid = randID(t)
	opts.Sessions.Put(context.Background(), f.sid, sessions.Session{UserULID: f.viewer, CSRFToken: "csrf-fixture-token", ExpiresAt: time.Now().Add(time.Hour)})
	return f
}

func (f importRunFixture) post(t *testing.T, path string, form url.Values) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.Header.Set("X-CSRF-Token", "csrf-fixture-token")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sid})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

func reviewListing() uiserver.GitHubImportListing {
	l := sampleImportListing()
	// northwind's web, and two more so the Free cap of 3 leaves one out.
	l.Accounts[1].Repos = append(l.Accounts[1].Repos,
		uiserver.GitHubImportRepo{Owner: "northwind", Name: "handbook", SizeBytes: 64 << 20},
		uiserver.GitHubImportRepo{Owner: "northwind", Name: "mobile", SizeBytes: 3 << 20},
		uiserver.GitHubImportRepo{Owner: "northwind", Name: "extra", SizeBytes: 1 << 20},
	)
	return l
}

func TestImportReviewPage(t *testing.T) {
	t.Parallel()
	f := newImportRunFixture(t, reviewListing())
	q := "?repo=alice/dotfiles&repo=alice/gitstack&repo=northwind/web&repo=northwind/handbook&repo=northwind/mobile&repo=northwind/extra"
	code, body := getImportPage(t, f.base, f.sid, "/-/import/github/review"+q)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{
		`data-import-review="alice"`, `data-import-review="northwind"`,
		`data-testid="import-new-org"`, "be its owner on GitStack.",
		"It starts on the Free plan, with up to 3 members on private repos.",
		"2 of 3 repositories · 222 MB of 1 GB after import",
		"3 of 3 repositories", `data-import-landing-pending`, "Checking", `id="import-landing-alice-dotfiles"`, `id="import-detail-alice-dotfiles"`,
		`hx-get="/-/import/github/review/landing?repo=alice%2Fdotfiles&amp;repo=alice%2Fgitstack`, `hx-trigger="load"`, `id="import-check-failed"`,
		`id="import-warnings"`, "Checking GitHub rules", `data-import-busy`, `data-import-summary`, `data-tip="3 repositories to import, 196 MB as GitHub reports them"`,
		`data-tip="Creates the northwind organization, with you as its owner"`,
		`href="/marketing#pricing" target="_blank" rel="noopener" hx-boost="false"`,
		`data-testid="import-left-out"`, "already imported", "over the plan&#39;s repository limit",
		`name="repo" value="alice/dotfiles"`, "Import 3 repositories",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("review page missing %q", want)
		}
	}
	if strings.Contains(body, `name="repo" value="northwind/mobile"`) || strings.Contains(body, `name="repo" value="northwind/extra"`) || strings.Contains(body, `name="repo" value="alice/gitstack"`) {
		t.Error("a left-out repository is in the import form")
	}
	if strings.Contains(body, "No rules") {
		t.Error("Review waited on GitHub's rules before rendering")
	}
	assertNoEmDash(t, body)

	// The deferred fragment fills each importing row's cell and detail row,
	// the warning count and the rail, all out of band.
	code, frag := getImportPage(t, f.base, f.sid, "/-/import/github/review/landing"+q)
	if code != http.StatusOK {
		t.Fatalf("landing fragment status %d", code)
	}
	for _, want := range []string{
		`id="import-landing-alice-dotfiles" class="border-t border-console-line px-3.5 py-2.5 align-top" hx-swap-oob="true"`,
		`id="import-detail-northwind-web" hx-swap-oob="true"`, "No rules",
		`id="import-warnings" class="inline-flex" hx-swap-oob="true"`, `id="import-rail"`, "No warnings",
	} {
		if !strings.Contains(frag, want) {
			t.Errorf("landing fragment missing %q", want)
		}
	}
	if strings.Contains(frag, "import-landing-alice-gitstack") || strings.Contains(frag, "Checking") {
		t.Error("the fragment touches a left-out row or leaves a cell pending")
	}
}

// countingProvider counts branch-rule reads.
type countingProvider struct {
	noRulesProvider
	calls *atomic.Int32
}

func (p countingProvider) BranchProtection(ctx context.Context, link registry.GitHubLink, branch string) (githubapp.BranchProtection, error) {
	p.calls.Add(1)
	return p.noRulesProvider.BranchProtection(ctx, link, branch)
}

// Review renders without asking GitHub; only the deferred fragment does.
func TestImportReviewPage_DoesNotWaitOnGitHub(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	f := newImportRunFixtureWith(t, reviewListing(), countingProvider{calls: &calls})
	if code, _ := getImportPage(t, f.base, f.sid, "/-/import/github/review?repo=alice/dotfiles&repo=northwind/web"); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("Review read GitHub's rules %d times before rendering; want 0", n)
	}
	getImportPage(t, f.base, f.sid, "/-/import/github/review/landing?repo=alice/dotfiles&repo=northwind/web")
	if n := calls.Load(); n != 2 {
		t.Fatalf("the fragment read GitHub's rules %d times; want one per importing repo", n)
	}
	// Starting the import doesn't read them either.
	f.post(t, "/-/import/github/batches", url.Values{"repo": {"alice/dotfiles"}})
	if n := calls.Load(); n != 2 {
		t.Fatalf("starting the import read GitHub's rules (%d reads)", n)
	}
}

// A blocking rule reads as a structured row: the branch chip, the ruleset
// in mono, the rule, the reassurance, and the steps behind a closed
// disclosure with a link to the repo's rule settings.
func TestImportReviewPage_BlockingRule(t *testing.T) {
	t.Parallel()
	f := newImportRunFixtureWith(t, reviewListing(), blockingProvider{})
	code, body := getImportPage(t, f.base, f.sid, "/-/import/github/review/landing?repo=alice/dotfiles")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	for _, want := range []string{
		`data-import-blocking`, `>main</span>`, `>main-protection</span>`, "requires a pull request before merging",
		"Importing still works.", `aria-expanded="false"`, `data-import-disclosure`, `data-open="false"`, " inert",
		`href="https://github.com/alice/dotfiles/settings/rules" target="_blank" rel="noopener" hx-boost="false"`,
		"1 warning",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("review page missing %q", want)
		}
	}
	assertOffsiteLinksSkipBoost(t, body, 1)
	assertNoEmDash(t, body)
}

// Starting the import stores a batch, the new org first, and sends the
// page to it; the batch page reads it back for its owner only.
func TestImportStartAndProgress(t *testing.T) {
	t.Parallel()
	f := newImportRunFixture(t, reviewListing())
	res, _ := f.post(t, "/-/import/github/batches", url.Values{"repo": {"alice/dotfiles", "northwind/web", "alice/photos"}})
	target := res.Header.Get("HX-Redirect")
	if !strings.HasPrefix(target, "/-/import/github/batches/") {
		t.Fatalf("HX-Redirect = %q (status %d)", target, res.StatusCode)
	}
	id := strings.TrimPrefix(target, "/-/import/github/batches/")
	b, err := f.batches.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, it := range b.Items {
		kinds = append(kinds, it.Kind+":"+it.Namespace+"/"+it.GitHubRepo)
	}
	if strings.Join(kinds, ",") != "org:northwind/,repo:alice/dotfiles,repo:northwind/web" {
		t.Fatalf("batch items %v; want the new org, then the two importable repos (photos is too large)", kinds)
	}
	if b.OwnerULID != f.viewer {
		t.Fatal("batch not owned by the viewer")
	}
	if b.Items[1].OwnerAvatarURL != "https://avatars.githubusercontent.com/u/1?v=4" {
		t.Fatalf("alice/dotfiles avatar = %q; want the account's", b.Items[1].OwnerAvatarURL)
	}

	code, body := getImportPage(t, f.base, f.sid, target)
	if code != http.StatusOK {
		t.Fatalf("batch page status %d", code)
	}
	for _, want := range []string{"Importing 2 repositories", `hx-trigger="every 2s"`, `src="https://avatars.githubusercontent.com/u/1?v=4"`, "Creates the", "alice/dotfiles", "Queued", "Cancel remaining", `hx-disinherit="*"`, `data-import-done="false"`} {
		if !strings.Contains(body, want) {
			t.Errorf("batch page missing %q", want)
		}
	}
	assertNoEmDash(t, body)

	// Someone else's batch is a 404.
	other := randID(t)
	otherULID, _ := ulid.New()
	if err := f.opts.Users.Add(context.Background(), users.User{ULID: otherULID, Handle: "bob", CreatedAt: "2026-05-22T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	f.opts.Sessions.Put(context.Background(), other, sessions.Session{UserULID: otherULID, CSRFToken: "x", ExpiresAt: time.Now().Add(time.Hour)})
	if code, _ := getImportPage(t, f.base, other, target); code != http.StatusNotFound {
		t.Fatalf("another user's batch: status %d; want 404", code)
	}
}

// The batch page's buttons: remove a queued item, cancel the rest, retry;
// each answers with the refreshed region, and a batch with nothing left to
// run stops polling.
func TestImportBatchActions(t *testing.T) {
	t.Parallel()
	f := newImportRunFixture(t, reviewListing())
	ctx := context.Background()
	b, err := f.batches.Create(ctx, f.viewer, []importbatch.NewItem{
		{Kind: importbatch.KindRepo, Namespace: "alice", GitHubOwner: "alice", GitHubRepo: "a", InstallationID: 1},
		{Kind: importbatch.KindRepo, Namespace: "alice", GitHubOwner: "alice", GitHubRepo: "b", InstallationID: 1},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base := "/-/import/github/batches/" + b.ID
	_, body := f.post(t, base+"/items/"+b.Items[0].ID+"/cancel", nil)
	if !strings.Contains(body, `id="import-progress"`) || !strings.Contains(body, `hx-swap-oob="true"`) {
		t.Fatalf("action did not answer with the region and footer: %s", body)
	}
	_, body = f.post(t, base+"/cancel", nil)
	if strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Error("a batch with nothing left to run still polls")
	}
	if !strings.Contains(body, `id="import-title" class="m-0 text-[22px] font-semibold leading-tight tracking-[-0.01em] text-console-ink-95" hx-swap-oob="true">Imported 0 of 2 repositories</h1>`) {
		t.Error("the refresh does not retitle the finished batch")
	}
	// A finished batch shows its completion card, a fixed duration, and
	// hides the footer.
	for _, want := range []string{`data-import-complete`, "0 of 2 repositories imported", "Finished in ", `data-import-done="true"`} {
		if !strings.Contains(body, want) {
			t.Errorf("finished batch missing %q", want)
		}
	}
	if strings.Contains(body, "Started ") {
		t.Error("a finished batch still counts up from its start")
	}
	got, _ := f.batches.Get(ctx, b.ID)
	for _, it := range got.Items {
		if it.Status != importbatch.StatusCanceled {
			t.Fatalf("%s is %q after cancel; want canceled", it.GitHubRepo, it.Status)
		}
	}
	_, body = f.post(t, base+"/items/"+b.Items[1].ID+"/retry", nil)
	if !strings.Contains(body, `hx-trigger="every 2s"`) {
		t.Error("a retried item does not resume polling")
	}
	got, _ = f.batches.Get(ctx, b.ID)
	if got.Items[1].Status != importbatch.StatusQueued {
		t.Fatalf("retried item is %q; want queued", got.Items[1].Status)
	}
	// The Connect step links to the running import.
	_, connect := getImportPage(t, f.base, f.sid, "/-/import/github")
	if !strings.Contains(connect, "View import") || !strings.Contains(connect, base) {
		t.Error("connect page does not link the running import")
	}
}

// planHiddenProvider answers like GitHub does for a private repo on a free
// plan: the rules are hidden.
type planHiddenProvider struct{ noRulesProvider }

func (planHiddenProvider) BranchProtection(_ context.Context, _ registry.GitHubLink, branch string) (githubapp.BranchProtection, error) {
	return githubapp.BranchProtection{Branch: branch, PlanUnavailable: true}, nil
}

// GitHub hiding a private repo's rules reads as a neutral GitHub blocked
// with an info tooltip, never as No rules and never as a warning.
func TestImportReviewPage_PlanHidesRules(t *testing.T) {
	t.Parallel()
	f := newImportRunFixtureWith(t, reviewListing(), planHiddenProvider{})
	_, body := getImportPage(t, f.base, f.sid, "/-/import/github/review/landing?repo=alice/dotfiles")
	for _, want := range []string{"GitHub blocked", `data-tip="GitHub only shares branch rules for private repos on paid GitHub plans (Pro, Team, Enterprise), so GitStack can&#39;t read them here."`, `tabindex="0"`} {
		if !strings.Contains(body, want) {
			t.Errorf("review page missing %q", want)
		}
	}
	if strings.Contains(body, "No rules") || strings.Contains(body, "1 warning") {
		t.Error("plan-hidden rules read as none or as a warning")
	}
}
