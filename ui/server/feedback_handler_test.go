package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/ulid"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func TestFeedbackHiddenWhenSignedOut(t *testing.T) {
	t.Parallel()
	// Feedback is signed-in only, so the dialog shell does not render for an
	// anonymous visitor (the login page has no session).
	hs := newLoginTestServer(t, server.Options{DevAuth: true})
	resp, err := http.Get(hs.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), `gs-feedback-shell`) {
		t.Fatalf("anonymous login page should not render feedback; body=%s", body)
	}
}

func TestFeedbackShownWhenSignedIn(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, cookie := seedFeedbackUser(t, opts)

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/_feedback", nil)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed-in /_feedback status = %d; body=%s", resp.StatusCode, body)
	}
	html := string(body)
	if !strings.Contains(html, `>Send feedback</span>`) || !strings.Contains(html, `id="gs-feedback-shell"`) {
		t.Fatalf("signed-in page missing Send feedback or the dialog shell; body=%s", html)
	}
	if !strings.Contains(html, `hx-get="/_feedback/panel"`) {
		t.Fatalf("Send feedback missing panel htmx target; body=%s", html)
	}
}

func TestFeedbackRequiresSignIn(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}

	// Anonymous GET of the feedback page redirects to sign in.
	pageResp, err := noRedirect.Get(hs.URL + "/_feedback")
	if err != nil {
		t.Fatal(err)
	}
	defer pageResp.Body.Close()
	if pageResp.StatusCode != http.StatusFound {
		t.Fatalf("anonymous GET /_feedback status = %d; want 302", pageResp.StatusCode)
	}
	if loc := pageResp.Header.Get("Location"); !strings.HasPrefix(loc, "/login") {
		t.Fatalf("anonymous GET /_feedback redirected to %q; want /login...", loc)
	}

	// Anonymous POST is rejected and stores nothing.
	form := url.Values{}
	form.Set("kind", "feature")
	form.Set("title", "Sneaky anonymous request")
	postReq, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback", strings.NewReader(form.Encode()))
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postResp, err := noRedirect.Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /_feedback status = %d; want 401", postResp.StatusCode)
	}
	if items := opts.Feedback.List(postReq.Context()); len(items) != 0 {
		t.Fatalf("anonymous POST created %d feedback items; want 0", len(items))
	}
}

func TestFeedbackSubmitFeatureAndUpvote(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, cookie := seedFeedbackUser(t, opts)

	form := url.Values{}
	form.Set("kind", "feature")
	form.Set("title", "Show review queue filters")
	form.Set("details", "I want to filter reviews by repo and reviewer.")
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", "csrf-feedback")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submit status = %d; body=%s", resp.StatusCode, body)
	}
	html := string(body)
	if !strings.Contains(html, "Thanks, your feature request is in") {
		t.Fatalf("submit response missing the confirmation; body=%s", html)
	}
	if !strings.Contains(html, `href="/settings#feedback"`) {
		t.Fatalf("success notice does not link to the settings feedback list; body=%s", html)
	}

	featuresResp, err := http.Get(hs.URL + "/_feedback/board?kind=feature")
	if err != nil {
		t.Fatal(err)
	}
	defer featuresResp.Body.Close()
	featuresBody, _ := io.ReadAll(featuresResp.Body)
	if !strings.Contains(string(featuresBody), "Show review queue filters") {
		t.Fatalf("features page missing submitted item; body=%s", featuresBody)
	}

	items := opts.Feedback.List(req.Context())
	if len(items) != 1 {
		t.Fatalf("feedback items = %d; want 1", len(items))
	}
	if items[0].AuthorULID != uid {
		t.Fatalf("AuthorULID = %q; want %q", items[0].AuthorULID, uid)
	}

	upvoteReq, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback/"+items[0].ID+"/upvote", nil)
	upvoteReq.Header.Set("X-CSRF-Token", "csrf-feedback")
	upvoteReq.Header.Set("HX-Request", "true")
	upvoteReq.AddCookie(cookie)
	upvoteResp, err := http.DefaultClient.Do(upvoteReq)
	if err != nil {
		t.Fatal(err)
	}
	defer upvoteResp.Body.Close()
	upvoteBody, _ := io.ReadAll(upvoteResp.Body)
	upvoteHTML := string(upvoteBody)
	if upvoteResp.StatusCode != http.StatusOK {
		t.Fatalf("upvote status = %d; body=%s", upvoteResp.StatusCode, upvoteBody)
	}
	// The author's own row shows its count, not a vote button.
	if !strings.Contains(upvoteHTML, `aria-label="Your request, 1 vote"`) {
		t.Fatalf("upvote response does not show the author's own count; body=%s", upvoteHTML)
	}
	if got, _ := opts.Feedback.Get(req.Context(), items[0].ID); got.VoteCount() != 1 {
		t.Fatalf("stored vote count = %d; want 1", got.VoteCount())
	}
}

func TestFeedbackResponseVisibleInSettings(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, cookie := seedFeedbackUser(t, opts)
	adminUID, _ := seedFeedbackAdmin(t, opts)

	form := url.Values{}
	form.Set("kind", "bug")
	form.Set("title", "Review action failed")
	form.Set("details", "Landing returned an error.")
	req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", "csrf-feedback")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("submit status = %d; body=%s", resp.StatusCode, body)
	}

	items := opts.Feedback.List(req.Context())
	if len(items) != 1 || items[0].AuthorULID != uid {
		t.Fatalf("stored items = %+v; want one authored bug", items)
	}
	if _, err := opts.Feedback.Respond(context.Background(), items[0].ID, feedback.RespondInput{
		Response:      "This is fixed in the current build.",
		ResponderULID: adminUID,
	}); err != nil {
		t.Fatalf("Respond: %v", err)
	}

	mineResp := getWithCookie(t, hs.URL+"/settings", cookie)
	defer mineResp.Body.Close()
	body, _ := io.ReadAll(mineResp.Body)
	html := string(body)
	if mineResp.StatusCode != http.StatusOK {
		t.Fatalf("settings status = %d; body=%s", mineResp.StatusCode, html)
	}
	if !strings.Contains(html, "Review action failed") || !strings.Contains(html, "This is fixed in the current build.") {
		t.Fatalf("settings feedback section missing bug or response; body=%s", html)
	}
	// Still open, but answered: the tracker derives the Answered stage.
	if !strings.Contains(html, `data-feedback-stage="answered"`) || !strings.Contains(html, "1 answered") {
		t.Fatalf("answered item not shown as answered; body=%s", html)
	}

	featuresResp, err := http.Get(hs.URL + "/_feedback/board?kind=feature")
	if err != nil {
		t.Fatal(err)
	}
	defer featuresResp.Body.Close()
	featuresBody, _ := io.ReadAll(featuresResp.Body)
	if strings.Contains(string(featuresBody), "Review action failed") {
		t.Fatalf("private bug leaked onto the board; body=%s", featuresBody)
	}
}

// TestFeedbackBoardPrivateItemsNeverShow proves a private bug report stays
// off the board under every filter, for every viewer (admins included: they
// read private reports in /admin/feedback), and that the bug filter shows
// its empty state.
func TestFeedbackBoardPrivateItemsNeverShow(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, cookie := seedFeedbackUser(t, opts)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	status, body := postFeedback(t, hs.URL, cookie, url.Values{
		"kind": {"bug"}, "title": {"Diff viewer spinner hangs"}, "visibility": {"private"},
	})
	if status != http.StatusOK {
		t.Fatalf("submit status = %d; body=%s", status, body)
	}

	for _, path := range []string{"/_feedback/board", "/_feedback/board?kind=bug", "/_feedback/board?kind=feature"} {
		for name, c := range map[string]*http.Cookie{"anonymous": nil, "author": cookie, "admin": adminCookie} {
			html := pageHTML(t, hs.URL+path, c)
			if strings.Contains(html, "Diff viewer spinner hangs") {
				t.Errorf("%s %s: private bug on the board", name, path)
			}
		}
	}
	if html := pageHTML(t, hs.URL+"/_feedback/board?kind=bug", nil); !strings.Contains(html, "No public bug reports yet.") {
		t.Errorf("bug filter empty state missing; body=%s", html)
	}
}

// TestFeedbackBoardRedirects pins the pre-board URLs to the board filters.
func TestFeedbackBoardRedirects(t *testing.T) {
	t.Parallel()
	_, hs, _ := testutil.NewTestServer(t)
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]string{
		"/_feedback/features": "/_feedback/board?kind=feature",
		"/_feedback/bugs":     "/_feedback/board?kind=bug",
	} {
		resp, err := noRedirect.Get(hs.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMovedPermanently || resp.Header.Get("Location") != want {
			t.Errorf("%s = %d -> %q; want 301 -> %q", path, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}
}

// TestFeedbackBoardFiltersAndSort covers the board's kind filter (with
// per-kind counts of public items), both sort orders, and the row details:
// stage tags, the viewer's own item, and the signed-out vote link.
func TestFeedbackBoardFiltersAndSort(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	authorID, authorCookie := seedFeedbackUser(t, opts)
	voterID, voterCookie := seedFeedbackUserWithHandle(t, opts, "feedback-voter", false)
	adminID, _ := seedFeedbackAdmin(t, opts)
	fs := opts.Feedback.(*feedback.PostgresStore)
	ctx := context.Background()

	day := 0
	create := func(kind feedback.Kind, title, visibility string) feedback.Item {
		t.Helper()
		day++
		fs.SetNow(func() time.Time { return time.Date(2026, 9, day, 0, 0, 0, 0, time.UTC) })
		item, err := fs.Create(ctx, feedback.CreateInput{Kind: kind, Title: title, AuthorULID: authorID, Visibility: visibility})
		if err != nil {
			t.Fatalf("Create %s: %v", title, err)
		}
		return item
	}
	oldFeature := create(feedback.KindFeature, "Old popular feature", "")
	answered := create(feedback.KindFeature, "Answered feature", "")
	publicBug := create(feedback.KindBug, "Public bug", feedback.VisibilityPublic)
	create(feedback.KindBug, "Private bug", feedback.VisibilityPrivate)
	if _, err := fs.Upvote(ctx, oldFeature.ID, voterID); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Upvote(ctx, oldFeature.ID, adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.Respond(ctx, answered.ID, feedback.RespondInput{Response: "On our list.", ResponderULID: adminID}); err != nil {
		t.Fatal(err)
	}
	if err := fs.SetStatus(ctx, oldFeature.ID, feedback.StatusResolved); err != nil {
		t.Fatal(err)
	}

	order := func(html string, titles ...string) bool {
		last := -1
		for _, title := range titles {
			i := strings.Index(html, title)
			if i < 0 || i < last {
				return false
			}
			last = i
		}
		return true
	}

	all := pageHTML(t, hs.URL+"/_feedback/board", voterCookie)
	allDoc := htmltest.Parse(t, all)
	for key, want := range map[string]string{"all": "All 3", "feature": "Features 2", "bug": "Bugs 1"} {
		allDoc.AssertText(`a[data-feedback-filter="`+key+`"]`, want)
	}
	for _, want := range []string{
		`data-feedback-status="resolved"`,
		`data-feedback-status="answered"`,
		"On our list.",
		`href="/settings#feedback" hx-boost="false"`,
	} {
		if !strings.Contains(all, want) {
			t.Errorf("board missing %q", want)
		}
	}
	if strings.Contains(all, "Private bug") {
		t.Error("private bug on the board")
	}
	// Rows carry the reply clamped behind a "more" toggle, and the kind on
	// the meta line.
	board := allDoc.One(`#gs-feedback-board`)
	board.Assert(
		`[data-feedback-row] [data-feedback-clamp]`,
		`[data-feedback-row] [data-feedback-more]`,
		`[data-feedback-row] [data-feedback-kind="bug"]`,
		`[data-feedback-row] [data-feedback-kind="feature"]`,
	)
	if !order(all, "Old popular feature", "Public bug", "Answered feature") {
		t.Errorf("most-votes order wrong (votes, then newest); body=%s", all)
	}
	newest := pageHTML(t, hs.URL+"/_feedback/board?sort=new", voterCookie)
	if !order(newest, "Public bug", "Answered feature", "Old popular feature") {
		t.Errorf("newest order wrong; body=%s", newest)
	}
	bugs := pageHTML(t, hs.URL+"/_feedback/board?kind=bug&sort=new", voterCookie)
	if !strings.Contains(bugs, "Public bug") || strings.Contains(bugs, "Answered feature") {
		t.Errorf("bug filter wrong; body=%s", bugs)
	}
	htmltest.Parse(t, bugs).Assert(`a[data-feedback-filter="all"][href="/_feedback/board?sort=new"]`) // filter links carry the sort

	// The voter can vote on the public bug; the author sees their own rows
	// as theirs, with no vote button.
	if !strings.Contains(all, `hx-post="/_feedback/`+publicBug.ID+`/upvote"`) {
		t.Error("public bug has no vote button for another user")
	}
	mine := pageHTML(t, hs.URL+"/_feedback/board", authorCookie)
	if strings.Contains(mine, `/upvote"`) || !strings.Contains(mine, " · yours · ") {
		t.Errorf("author's own rows should be marked and not votable; body=%s", mine)
	}

	// Signed out: counts show, voting goes through sign-in, and there is no
	// "Your feedback" link.
	anon := pageHTML(t, hs.URL+"/_feedback/board?kind=bug", nil)
	if !strings.Contains(anon, `href="/login?next=%2F_feedback%2Fboard%3Fkind%3Dbug"`) || strings.Contains(anon, "Your feedback") {
		t.Errorf("signed-out board wrong; body=%s", anon)
	}
	// The bar's Sign in returns to the board too.
	htmltest.Parse(t, anon).Assert(`[data-nav-sign-in][href="/login?next=%2F_feedback%2Fboard%3Fkind%3Dbug"]`)
}

// TestFeedbackUpvoteVisibility proves a public bug takes votes from the
// board and a private item refuses them with a readable message.
func TestFeedbackUpvoteVisibility(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	authorID, _ := seedFeedbackUser(t, opts)
	_, voterCookie := seedFeedbackUserWithHandle(t, opts, "feedback-voter", false)
	ctx := context.Background()
	publicBug, _ := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindBug, Title: "Public bug", AuthorULID: authorID, Visibility: feedback.VisibilityPublic})
	privateBug, _ := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindBug, Title: "Private bug", AuthorULID: authorID})

	vote := func(id string) string {
		t.Helper()
		form := url.Values{"kind": {"bug"}, "sort": {"new"}}
		req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback/"+id+"/upvote", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-CSRF-Token", "csrf-feedback")
		req.Header.Set("HX-Request", "true")
		req.AddCookie(voterCookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	html := vote(publicBug.ID)
	if got, _ := opts.Feedback.Get(ctx, publicBug.ID); got.VoteCount() != 1 {
		t.Fatalf("public bug votes = %d; want 1", got.VoteCount())
	}
	if !strings.Contains(html, `aria-label="Remove your upvote, 1 vote"`) || !strings.Contains(html, `name="sort" value="new"`) {
		t.Errorf("upvote response should show the cast vote under the same filter; body=%s", html)
	}
	html = vote(privateBug.ID)
	if !strings.Contains(html, "Only public feedback can be upvoted.") {
		t.Errorf("private upvote missing refusal; body=%s", html)
	}
	if got, _ := opts.Feedback.Get(ctx, privateBug.ID); got.VoteCount() != 0 {
		t.Errorf("private bug took a vote")
	}
}

func TestFeedbackScreenshotServing(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, cookie := seedFeedbackUser(t, opts)

	// 1x1 transparent PNG.
	pngDataURL := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

	submit := func(kind, title string) {
		t.Helper()
		form := url.Values{}
		form.Set("kind", kind)
		form.Set("title", title)
		form.Set("screenshot_data", pngDataURL)
		req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-CSRF-Token", "csrf-feedback")
		req.AddCookie(cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("submit %s status = %d; body=%s", kind, resp.StatusCode, body)
		}
	}
	submit("feature", "Feature with screenshot")
	submit("bug", "Bug with screenshot")

	var featureID, bugID string
	for _, item := range opts.Feedback.List(context.Background()) {
		if item.Kind == "feature" {
			featureID = item.ID
		} else {
			bugID = item.ID
		}
		if item.Screenshot == "" {
			t.Fatalf("item %s missing stored screenshot", item.ID)
		}
	}

	// Screenshots are author-and-admin only, on public items as much as on
	// private ones.
	featAnon, err := http.Get(hs.URL + "/_feedback/" + featureID + "/screenshot")
	if err != nil {
		t.Fatal(err)
	}
	defer featAnon.Body.Close()
	if featAnon.StatusCode != http.StatusNotFound {
		t.Fatalf("anonymous public screenshot status = %d; want 404", featAnon.StatusCode)
	}
	_, otherCookie := seedFeedbackUserWithHandle(t, opts, "feedback-other", false)
	featOther := getWithCookie(t, hs.URL+"/_feedback/"+featureID+"/screenshot", otherCookie)
	defer featOther.Body.Close()
	if featOther.StatusCode != http.StatusNotFound {
		t.Fatalf("other user's view of a public screenshot status = %d; want 404", featOther.StatusCode)
	}
	featAuthor := getWithCookie(t, hs.URL+"/_feedback/"+featureID+"/screenshot", cookie)
	defer featAuthor.Body.Close()
	if featAuthor.StatusCode != http.StatusOK {
		t.Fatalf("author public screenshot status = %d; want 200", featAuthor.StatusCode)
	}
	if ct := featAuthor.Header.Get("Content-Type"); ct != "image/png" {
		t.Fatalf("screenshot content-type = %q; want image/png", ct)
	}
	if featAuthor.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("screenshot missing nosniff header")
	}
	// An htmx request (a boosted link) gets no image bytes to swap into a
	// page: it is sent to load the same URL in full.
	shotPath := "/_feedback/" + featureID + "/screenshot"
	hxReq, _ := http.NewRequest(http.MethodGet, hs.URL+shotPath, nil)
	hxReq.Header.Set("HX-Request", "true")
	hxReq.AddCookie(cookie)
	hxResp, err := http.DefaultClient.Do(hxReq)
	if err != nil {
		t.Fatal(err)
	}
	hxBody, _ := io.ReadAll(hxResp.Body)
	hxResp.Body.Close()
	if hxResp.StatusCode != http.StatusNoContent || hxResp.Header.Get("HX-Redirect") != shotPath || len(hxBody) != 0 {
		t.Fatalf("htmx screenshot request = %d, HX-Redirect %q, %d body bytes; want 204 to %s and no body",
			hxResp.StatusCode, hxResp.Header.Get("HX-Redirect"), len(hxBody), shotPath)
	}

	bugAnon, err := http.Get(hs.URL + "/_feedback/" + bugID + "/screenshot")
	if err != nil {
		t.Fatal(err)
	}
	defer bugAnon.Body.Close()
	if bugAnon.StatusCode != http.StatusNotFound {
		t.Fatalf("anonymous bug screenshot status = %d; want 404", bugAnon.StatusCode)
	}

	bugAuthor := getWithCookie(t, hs.URL+"/_feedback/"+bugID+"/screenshot", cookie)
	defer bugAuthor.Body.Close()
	if bugAuthor.StatusCode != http.StatusOK {
		t.Fatalf("author bug screenshot status = %d; want 200", bugAuthor.StatusCode)
	}

	_, adminCookie := seedFeedbackAdmin(t, opts)
	for _, id := range []string{featureID, bugID} {
		resp := getWithCookie(t, hs.URL+"/_feedback/"+id+"/screenshot", adminCookie)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("admin screenshot %s status = %d; want 200", id, resp.StatusCode)
		}
	}

	listResp, err := http.Get(hs.URL + "/_feedback/board?kind=feature")
	if err != nil {
		t.Fatal(err)
	}
	defer listResp.Body.Close()
	listBody, _ := io.ReadAll(listResp.Body)
	if strings.Contains(string(listBody), "/screenshot") {
		t.Fatalf("public board must not link screenshots; body=%s", listBody)
	}
}

func getWithCookie(t *testing.T, url string, cookie *http.Cookie) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func seedFeedbackUser(t *testing.T, opts server.Options) (string, *http.Cookie) {
	return seedFeedbackUserWithHandle(t, opts, "feedback-user", false)
}

func seedFeedbackAdmin(t *testing.T, opts server.Options) (string, *http.Cookie) {
	return seedFeedbackUserWithHandle(t, opts, "feedback-admin", true)
}

func seedFeedbackUserWithHandle(t *testing.T, opts server.Options, handle string, admin bool) (string, *http.Cookie) {
	t.Helper()
	uid, _ := ulid.New()
	if err := opts.Users.Add(context.Background(), users.User{
		ULID:        uid,
		Handle:      handle,
		DisplayName: "Feedback User",
		Email:       handle + "@example.com",
		CreatedAt:   "2026-06-08T00:00:00Z",
		IsAdmin:     admin,
	}); err != nil {
		t.Fatalf("Users.Add: %v", err)
	}
	sid := "feedback-session-" + uid
	opts.Sessions.Put(context.Background(), sid, sessions.Session{
		UserULID:  uid,
		CSRFToken: "csrf-feedback",
		ExpiresAt: time.Now().Add(time.Hour),
		// Just signed in, as a browser that went through /login is.
		AuthedAt: time.Now(),
	})
	return uid, &http.Cookie{Name: sessions.CookieName, Value: sid}
}

// TestFeedbackResolvedBadgeOnPublicBoard proves a resolved item shows the
// "Resolved" badge on the public feature board, and an open one does not.
func TestFeedbackResolvedBadgeOnPublicBoard(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, _ := seedFeedbackUser(t, opts)

	item, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{
		Kind:       feedback.KindFeature,
		Title:      "Dark mode",
		AuthorULID: uid,
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	before, err := http.Get(hs.URL + "/_feedback/board?kind=feature")
	if err != nil {
		t.Fatal(err)
	}
	beforeBody, _ := io.ReadAll(before.Body)
	before.Body.Close()
	if strings.Contains(string(beforeBody), `data-feedback-status="resolved"`) {
		t.Fatalf("open item should not show a resolved badge; body=%s", beforeBody)
	}

	if err := opts.Feedback.SetStatus(context.Background(), item.ID, feedback.StatusResolved); err != nil {
		t.Fatalf("SetStatus: %v", err)
	}

	after, err := http.Get(hs.URL + "/_feedback/board?kind=feature")
	if err != nil {
		t.Fatal(err)
	}
	afterBody, _ := io.ReadAll(after.Body)
	after.Body.Close()
	if !strings.Contains(string(afterBody), `data-feedback-status="resolved"`) {
		t.Fatalf("resolved item missing the Resolved badge; body=%s", afterBody)
	}
}

// TestFeedbackAuthorDelete covers POST /_feedback/{id}/delete: the author and
// admins may delete (permanently, votes and all), anyone else is refused.
func TestFeedbackAuthorDelete(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	authorID, authorCookie := seedFeedbackUser(t, opts)
	otherID, otherCookie := seedFeedbackUserWithHandle(t, opts, "feedback-other", false)
	_, adminCookie := seedFeedbackAdmin(t, opts)

	create := func(title string) feedback.Item {
		t.Helper()
		item, err := opts.Feedback.Create(context.Background(), feedback.CreateInput{
			Kind: feedback.KindFeature, Title: title, AuthorULID: authorID,
			Screenshot: &feedback.ScreenshotInput{MIME: "image/png", Bytes: []byte("png")},
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		return item
	}
	post := func(id string, cookie *http.Cookie) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, hs.URL+"/_feedback/"+id+"/delete", nil)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("X-CSRF-Token", "csrf-feedback")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	mine := create("Mine to delete")
	if _, err := opts.Feedback.Upvote(context.Background(), mine.ID, otherID); err != nil {
		t.Fatalf("Upvote: %v", err)
	}

	anon := post(mine.ID, nil)
	anon.Body.Close()
	if anon.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous delete status = %d; want 401", anon.StatusCode)
	}
	other := post(mine.ID, otherCookie)
	other.Body.Close()
	if other.StatusCode != http.StatusForbidden {
		t.Fatalf("other user's delete status = %d; want 403", other.StatusCode)
	}
	if _, ok := opts.Feedback.Get(context.Background(), mine.ID); !ok {
		t.Fatal("a refused delete removed the item")
	}

	resp := post(mine.ID, authorCookie)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("author delete status = %d; body=%s", resp.StatusCode, body)
	}
	if _, ok := opts.Feedback.Get(context.Background(), mine.ID); ok {
		t.Fatal("author delete left the item in place")
	}
	html := string(body)
	for _, want := range []string{`id="feedback"`, `hx-swap-oob`} {
		if !strings.Contains(html, want) {
			t.Errorf("delete response missing %q; body=%s", want, html)
		}
	}
	if strings.Contains(html, "Mine to delete") {
		t.Errorf("re-rendered section still lists the deleted item")
	}

	// Deleting again (a second tab) just re-renders.
	again := post(mine.ID, authorCookie)
	again.Body.Close()
	if again.StatusCode != http.StatusOK {
		t.Fatalf("repeat delete status = %d; want 200", again.StatusCode)
	}

	theirs := create("Admin removes this")
	adminResp := post(theirs.ID, adminCookie)
	adminResp.Body.Close()
	if adminResp.StatusCode != http.StatusOK {
		t.Fatalf("admin delete status = %d; want 200", adminResp.StatusCode)
	}
	if _, ok := opts.Feedback.Get(context.Background(), theirs.ID); ok {
		t.Fatal("admin delete left the item in place")
	}
}

// postFeedback submits the dialog form as htmx does and returns the body.
func postFeedback(t *testing.T, hs string, cookie *http.Cookie, form url.Values) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, hs+"/_feedback", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", "csrf-feedback")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// TestFeedbackSubmitVisibilityAndSecondAnswer covers the dialog's bug fields:
// the "Who can see it" choice is stored, and the optional second answer is
// folded into details as a labeled paragraph.
func TestFeedbackSubmitVisibilityAndSecondAnswer(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, cookie := seedFeedbackUser(t, opts)

	status, body := postFeedback(t, hs.URL, cookie, url.Values{
		"kind": {"bug"}, "title": {"Land stays disabled"}, "visibility": {"public"},
		"details": {"CI is green but Land is greyed out."}, "details_extra": {"Land works once checks pass."},
	})
	if status != http.StatusOK {
		t.Fatalf("submit status = %d; body=%s", status, body)
	}
	status, body = postFeedback(t, hs.URL, cookie, url.Values{
		"kind": {"feature"}, "title": {"Blocker names"}, "visibility": {"private"},
	})
	if status != http.StatusOK {
		t.Fatalf("feature submit status = %d; body=%s", status, body)
	}
	byTitle := map[string]feedback.Item{}
	for _, item := range opts.Feedback.List(context.Background()) {
		byTitle[item.Title] = item
	}
	bug := byTitle["Land stays disabled"]
	if bug.Visibility != feedback.VisibilityPublic {
		t.Errorf("bug visibility = %q; want public", bug.Visibility)
	}
	if want := "CI is green but Land is greyed out.\n\nExpected: Land works once checks pass."; bug.Details != want {
		t.Errorf("bug details = %q; want %q", bug.Details, want)
	}
	if got := byTitle["Blocker names"].Visibility; got != feedback.VisibilityPublic {
		t.Errorf("feature visibility = %q; want public regardless of the form", got)
	}
}

// TestFeedbackSubmitErrorKeepsForm proves a refused submission re-renders the
// dialog with everything the user typed, second answer and visibility too.
func TestFeedbackSubmitErrorKeepsForm(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, cookie := seedFeedbackUser(t, opts)

	half := strings.Repeat("x", feedback.MaxDetailsLen/2)
	status, body := postFeedback(t, hs.URL, cookie, url.Values{
		"kind": {"bug"}, "title": {"Too much"}, "visibility": {"private"},
		"details": {half}, "details_extra": {half + "tail"},
	})
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	for _, want := range []string{
		"Keep your answers under 4000 characters in total.",
		`value="Too much"`,
		half + "tail</textarea>",
		`name="visibility" value="private" checked`,
		`name="kind" value="bug" checked`,
		// The board opens in a new tab, never swapped into the dialog.
		`href="/_feedback/board" target="_blank" rel="noopener" hx-boost="false"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("error re-render missing %q", want)
		}
	}
	if len(opts.Feedback.List(context.Background())) != 0 {
		t.Error("a refused submission was stored")
	}
}

// TestFeedbackSubmittedConfirmation covers the dialog's after-submit state: a
// public item points at the board, a private one does not and says who can
// see it. Both lead to the tracker in settings.
func TestFeedbackSubmittedConfirmation(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, cookie := seedFeedbackUser(t, opts)

	_, public := postFeedback(t, hs.URL, cookie, url.Values{"kind": {"bug"}, "title": {"Public bug"}, "visibility": {"public"}})
	for _, want := range []string{"Thanks, your bug report is in", "It is public", `href="/_feedback/board?kind=bug" hx-boost="false"`, "See it on the board", `href="/settings#feedback" hx-boost="false"`} {
		if !strings.Contains(public, want) {
			t.Errorf("public confirmation missing %q; body=%s", want, public)
		}
	}
	_, private := postFeedback(t, hs.URL, cookie, url.Values{"kind": {"bug"}, "title": {"Private bug"}, "visibility": {"private"}})
	for _, want := range []string{"It is private, so only you and the GitStack team can see it.", "Open in settings"} {
		if !strings.Contains(private, want) {
			t.Errorf("private confirmation missing %q; body=%s", want, private)
		}
	}
	if strings.Contains(private, "See it on the board") {
		t.Error("private confirmation offers the board")
	}
}

// TestFeedbackVoteToggle covers undoing a vote from the board: a cast vote
// renders pressed and posts to /unvote, which takes the vote back (and is
// idempotent); signed-out requests change nothing.
func TestFeedbackVoteToggle(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	authorID, _ := seedFeedbackUser(t, opts)
	voterID, voterCookie := seedFeedbackUserWithHandle(t, opts, "feedback-voter", false)
	ctx := context.Background()
	item, err := opts.Feedback.Create(ctx, feedback.CreateInput{Kind: feedback.KindFeature, Title: "Toggle me", AuthorULID: authorID})
	if err != nil {
		t.Fatal(err)
	}

	post := func(path string, cookie *http.Cookie) string {
		t.Helper()
		form := url.Values{"kind": {"feature"}, "sort": {"votes"}}
		req, _ := http.NewRequest(http.MethodPost, hs.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("X-CSRF-Token", "csrf-feedback")
		req.Header.Set("HX-Request", "true")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d", path, resp.StatusCode)
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	votes := func() int {
		t.Helper()
		got, _ := opts.Feedback.Get(ctx, item.ID)
		return got.VoteCount()
	}
	upvote, unvote := "/_feedback/"+item.ID+"/upvote", "/_feedback/"+item.ID+"/unvote"

	html := post(upvote, voterCookie)
	if votes() != 1 {
		t.Fatalf("votes after upvote = %d; want 1", votes())
	}
	for _, want := range []string{`hx-post="` + unvote + `"`, `aria-pressed="true"`, `aria-label="Remove your upvote, 1 vote"`} {
		if !strings.Contains(html, want) {
			t.Errorf("voted row missing %q; body=%s", want, html)
		}
	}
	if strings.Contains(html, "disabled") {
		t.Errorf("a cast vote must stay clickable; body=%s", html)
	}

	html = post(unvote, voterCookie)
	if votes() != 0 {
		t.Fatalf("votes after unvote = %d; want 0", votes())
	}
	for _, want := range []string{`hx-post="` + upvote + `"`, `aria-pressed="false"`, `aria-label="Upvote, 0 votes"`} {
		if !strings.Contains(html, want) {
			t.Errorf("unvoted row missing %q; body=%s", want, html)
		}
	}
	// Taking back a vote that is already gone is a no-op, not an error.
	if html = post(unvote, voterCookie); votes() != 0 || strings.Contains(html, `role="alert"`) {
		t.Errorf("repeat unvote: votes = %d, body=%s", votes(), html)
	}

	// Signed out: neither route changes anything, and both say to sign in.
	if _, err := opts.Feedback.Upvote(ctx, item.ID, voterID); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{upvote, unvote} {
		if html := post(path, nil); !strings.Contains(html, "Sign in to upvote feedback.") {
			t.Errorf("signed-out %s missing sign-in message; body=%s", path, html)
		}
	}
	if votes() != 1 {
		t.Errorf("signed-out requests changed the votes: %d; want 1", votes())
	}
}

// TestFeedbackCarriesDebugContext covers the report's debug context: the
// dialog lists what will be sent (build, the page it was opened from, the
// browser, the gs version the user's devices reported) and carries the page
// in page_url; the stored report gets all four, the build, browser and gs
// version filled by the server.
func TestFeedbackCarriesDebugContext(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	uid, cookie := seedFeedbackUser(t, opts)
	devID, _ := ulid.New()
	if err := opts.Devices.Create(context.Background(), devices.Device{ULID: devID, UserULID: uid, Name: "laptop", TokenHash: "sha256:fb", CreatedAt: "2026-10-01T00:00:00Z"}); err != nil {
		t.Fatalf("Devices.Create: %v", err)
	}
	if err := opts.Devices.SetClientVersion(context.Background(), devID, "0.7.1"); err != nil {
		t.Fatalf("SetClientVersion: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, hs.URL+"/_feedback/panel", nil)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Current-URL", hs.URL+"/acme/api/stacks?sort=new")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/129.0.0.0 Safari/537.36")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	panel, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{
		"Sent with your report",
		`<input type="hidden" name="page_url" value="/acme/api/stacks">`,
		`data-feedback-context-build>dev<`,
		`data-feedback-context-page>/acme/api/stacks<`,
		`data-feedback-context-browser>Chrome 129 on macOS<`,
		`data-feedback-context-gs>0.7.1<`,
	} {
		if !strings.Contains(string(panel), want) {
			t.Errorf("panel missing %q; body=%s", want, panel)
		}
	}

	status, body := postFeedback(t, hs.URL, cookie, url.Values{
		"kind": {"bug"}, "title": {"Stacks page blank"}, "page_url": {"/acme/api/stacks"},
	})
	if status != http.StatusOK {
		t.Fatalf("submit status = %d; body=%s", status, body)
	}
	items := opts.Feedback.List(req.Context())
	if len(items) != 1 {
		t.Fatalf("stored %d items; want 1", len(items))
	}
	got := items[0]
	if got.Page != "/acme/api/stacks" || got.Build != "dev" || got.GSVersion != "0.7.1" || got.UserAgent != "Go-http-client/1.1" {
		t.Errorf("stored context = page %q build %q gs %q ua %q", got.Page, got.Build, got.GSVersion, got.UserAgent)
	}
}
