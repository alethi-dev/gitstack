package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// fakeRewrites holds one rewrite and records what is asked of it.
type fakeRewrites struct {
	gitserver.Rewrites
	rw      gitserver.Rewrite
	applied []gitserver.ApplyRewriteRequest
	allowed []string
	calls   []string
	err     error
}

func (f *fakeRewrites) ListRewrites(context.Context, gitserver.RepoID) ([]gitserver.Rewrite, error) {
	return []gitserver.Rewrite{f.rw}, nil
}

func (f *fakeRewrites) GitHubOpen(context.Context, gitserver.RepoID) (bool, error) { return false, nil }

func (f *fakeRewrites) ApplyRewrite(_ context.Context, req gitserver.ApplyRewriteRequest) (gitserver.Rewrite, error) {
	f.applied = append(f.applied, req)
	return f.rw, f.err
}

func (f *fakeRewrites) CancelRewrite(_ context.Context, _ gitserver.RepoID, id string) error {
	f.calls = append(f.calls, "cancel "+id)
	return f.err
}

func (f *fakeRewrites) ResumeRewrite(_ context.Context, req gitserver.ResumeRewriteRequest) (gitserver.Rewrite, error) {
	f.calls = append(f.calls, "retry "+req.ID)
	return f.rw, f.err
}

func (f *fakeRewrites) AllowRemovedFile(_ context.Context, _ gitserver.RepoID, blob, _ string) error {
	f.allowed = append(f.allowed, blob)
	return f.err
}

const rewritePath = "/rowan/widgets/settings/rewrites/rw1"

func rewriteFixture(t *testing.T, deletes bool) (*repoSettingsFixture, *fakeRewrites) {
	t.Helper()
	fake := &fakeRewrites{}
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) { o.Rewrites, o.StorageDeletes = fake, deletes })
	fake.rw = gitserver.Rewrite{ID: "rw1", State: gitserver.RewriteVerified, CreatedAt: time.Now(), CreatedBy: f.uids["casey"],
		Report: gitserver.RewriteReport{Commits: 1204, Rewritten: 340, FirstRewritten: "4c1d09a11111", FileCount: 1,
			Files:    []gitserver.RewrittenFile{{Path: "docs/partners.md", Commits: 38}},
			Refs:     []gitserver.RewrittenRef{{Name: "refs/heads/main", Old: "9f2ab1022222", New: "77de0c433333", SameFiles: true}, {Name: "refs/tags/v1", Old: "a", New: "b"}},
			Diffs:    []gitserver.RewrittenPatchset{{ReviewID: "R4", Patchset: 2}},
			Lost:     []gitserver.RewrittenPatchset{{ReviewID: "R5", Patchset: 1}},
			Comments: []gitserver.RewrittenFileComment{{ReviewID: "R4", CommentID: "c1", File: "docs/partners.md"}}, CommentCount: 1,
			GitHub: &gitserver.RewriteGitHub{Repo: "acme/site", Branches: []string{"main"}, Ahead: []string{"hotfix"}, Rules: map[string]string{"main": "a ruleset blocks it"},
				Pulls: []int{7, 12}, PullsUnknown: 1}}}
	for _, handle := range []string{"rowan", "root", "remy"} {
		f.signIn(handle, time.Now())
	}
	return f, fake
}

// signIn dates handle's sign-in.
func (f *repoSettingsFixture) signIn(handle string, at time.Time) {
	f.opts.Sessions.Put(context.Background(), f.sids[handle], sessions.Session{UserULID: f.uids[handle], CSRFToken: "csrf-" + handle,
		ExpiresAt: time.Now().Add(time.Hour), AuthedAt: at})
}

// send posts form as handle; a refusal is in the body, and a success in
// the redirect.
func (f *repoSettingsFixture) send(t *testing.T, handle, path string, form url.Values) (status int, to, body string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.base+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("HX-Request", "true")
	req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: f.sids[handle]})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header.Get("HX-Redirect"), string(b)
}

func TestRepoRewriteReport(t *testing.T) {
	t.Parallel()
	f, _ := rewriteFixture(t, true)
	doc := htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`[data-rewrite-report]`).Text(); !strings.Contains(got, "340 of 1204 rewritten") || !strings.Contains(got, "4c1d09a11") ||
		!strings.Contains(got, "same files at the tip") || !strings.Contains(got, "tag v1") || !strings.Contains(got, "deleted 7 days later") {
		t.Errorf("report = %q", got)
	}
	if got := doc.One(`[data-rewrite-file]`).Text(); !strings.Contains(got, "docs/partners.md") || !strings.Contains(got, "in 38 commits") {
		t.Errorf("file = %q", got)
	}
	if got := doc.One(`[data-rewrite-github-pulls]`).Text(); !strings.Contains(got, "Pull requests that keep the old commits") || !strings.Contains(got, "#7, #12") {
		t.Errorf("pull requests = %q", got)
	}
	doc.One(`[data-rewrite-github-pulls] a[href="https://github.com/acme/site/pull/12"]`)
	if got := doc.One(`[data-rewrite-github-pulls-unknown]`).Text(); !strings.HasPrefix(got, "1 pull request is at commits") {
		t.Errorf("unknown pull requests = %q", got)
	}
	doc.One(`[data-rewrite-diffs] a[href="/rowan/widgets/reviews/R4/2"]`)
	doc.One(`[data-rewrite-lost] a[href="/rowan/widgets/reviews/R5/1"]`)
	doc.One(`[data-rewrite-comments] a[href="/rowan/widgets/reviews/R4#comment-c1"]`)
	if got := doc.One(`[data-rewrite-github-rule]`).Text(); !strings.Contains(got, "a ruleset blocks it") {
		t.Errorf("rule = %q", got)
	}
	if got := doc.One(`[data-rewrite-github-ahead]`).Text(); !strings.Contains(got, "hotfix") {
		t.Errorf("ahead = %q", got)
	}
	doc.One(`form[data-rewrite-confirm] [data-rewrite-delete-now]`)
	doc.AssertNone(`[data-rewrite-steps]`, `input[name="reason"][required]`)
	// A site admin who does not own the repo has to say why.
	htmltest.Parse(t, f.page(t, "root", rewritePath)).One(`input[name="reason"][required]`)

	// A server that deletes nothing says so, and offers no sooner delete.
	off, _ := rewriteFixture(t, false)
	doc = htmltest.Parse(t, off.page(t, "rowan", rewritePath))
	if got := doc.One(`[data-rewrite-old-files]`).Text(); !strings.Contains(got, "stay in its storage") {
		t.Errorf("old files = %q", got)
	}
	doc.AssertNone(`[data-rewrite-delete-now]`)
}

// Applying a rewrite takes a repo owner, a recent sign-in, and the repo's
// name typed out.
func TestRepoRewriteApply(t *testing.T) {
	t.Parallel()
	f, fake := rewriteFixture(t, true)
	good := url.Values{"confirm": {"rowan/widgets"}, "reason": {" a key leaked "}, "delete_now": {"1"}}

	for _, handle := range []string{"remy", "drew"} {
		if status, _, _ := f.send(t, handle, rewritePath+"/apply", good); status != http.StatusNotFound {
			t.Errorf("%s applies: %d, want 404", handle, status)
		}
	}
	f.signIn("rowan", time.Now().Add(-sessions.RecentAuth-time.Minute))
	reauth := "/login/reauth?next=" + url.QueryEscape(rewritePath)
	if _, to, _ := f.send(t, "rowan", rewritePath+"/apply", good); to != reauth {
		t.Errorf("a stale sign-in goes to %q, want %q", to, reauth)
	}
	resp := f.get(t, "rowan", rewritePath)
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != reauth {
		t.Errorf("the page with a stale sign-in goes to %q, want %q", got, reauth)
	}
	f.signIn("rowan", time.Now())
	if _, to, body := f.send(t, "rowan", rewritePath+"/apply", url.Values{"confirm": {"widgets"}}); to != "" || !strings.Contains(body, "Type rowan/widgets to confirm.") {
		t.Errorf("the wrong name: %q %s", to, body)
	}
	if _, to, body := f.send(t, "root", rewritePath+"/apply", url.Values{"confirm": {"rowan/widgets"}, "reason": {" "}}); to != "" || !strings.Contains(body, "Say why.") {
		t.Errorf("a site admin with no reason: %q %s", to, body)
	}
	if len(fake.applied) != 0 {
		t.Fatalf("a refused confirm applied %+v", fake.applied)
	}

	fake.err = &gitserver.RewriteRefusal{Code: gitserver.RewriteRefsMoved, Message: "the repo changed after the rewrite was prepared; discard it and start again", Items: []string{"refs/heads/<x>"}}
	if _, to, body := f.send(t, "rowan", rewritePath+"/apply", good); to != "" || !strings.Contains(body, "The repo changed after the rewrite was prepared; discard it and start again.") || !strings.Contains(body, "refs/heads/&lt;x&gt;") {
		t.Errorf("a refusal: %q %s", to, body)
	}
	fake.err = nil
	if _, to, _ := f.send(t, "rowan", rewritePath+"/apply", good); to != rewritePath {
		t.Errorf("applied, then to %q", to)
	}
	if req := fake.applied[len(fake.applied)-1]; req.ID != "rw1" || req.ActorULID != f.uids["rowan"] || req.Reason != "a key leaked" || !req.DeleteNow || req.Repo.String() != "rowan/widgets" {
		t.Errorf("applied %+v", req)
	}
	if _, to, _ := f.send(t, "rowan", rewritePath+"/cancel", nil); to != rewritePath || fake.calls[0] != "cancel rw1" {
		t.Errorf("cancel: %q %v", to, fake.calls)
	}
}

func TestRepoRewriteRecord(t *testing.T) {
	t.Parallel()
	f, fake := rewriteFixture(t, true)
	fake.rw.State, fake.rw.AppliedAt, fake.rw.AppliedBy, fake.rw.Reason = gitserver.RewriteSwitched, time.Now(), f.uids["rowan"], "a key leaked"
	fake.rw.Report.Files = nil
	fake.rw.Steps = map[string]gitserver.RewriteStep{
		gitserver.RewriteStepMarker: {DoneAt: time.Now()}, gitserver.RewriteStepApp: {DoneAt: time.Now(), SkippedBy: "x"},
		gitserver.RewriteStepGitHub: {Error: "GitHub said no", Tries: 2},
	}
	doc := htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	doc.AssertNone(`form[data-rewrite-confirm]`)
	for step, want := range map[string]string{"marker": "done", "app": "skipped", "github": "GitHub said no", "files": "waiting"} {
		if got := doc.One(`[data-rewrite-step="` + step + `"]`).Text(); !strings.Contains(got, want) {
			t.Errorf("step %s = %q, want %q", step, got, want)
		}
	}
	doc.One(`[data-rewrite-github-open] a[href="/rowan/widgets/settings#github"]`)
	doc.One(`form[hx-post="` + rewritePath + `/retry"]`)
	if _, to, _ := f.send(t, "rowan", rewritePath+"/retry", nil); to != rewritePath || len(fake.calls) != 1 || fake.calls[0] != "retry rw1" {
		t.Errorf("retry: %q %v", to, fake.calls)
	}

	settings := htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings"))
	if got := settings.One(`a[data-rewrites-row][href="` + rewritePath + `"]`).Text(); !strings.Contains(got, "340 commits") || !strings.Contains(got, "finishing") {
		t.Errorf("settings row = %q", got)
	}
	settings.One(`a[data-rewrites-allow][href="/rowan/widgets/settings/removed-file"]`)

	// Once every step is over, only one that was given up is worth a line.
	fake.rw.State = gitserver.RewriteDone
	doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	doc.One(`[data-rewrite-step="app"]`)
	doc.AssertNone(`[data-rewrite-step="marker"]`, `[data-rewrite-step="github"]`)
	fake.rw.State, fake.rw.Report.GitHub, fake.rw.Steps = gitserver.RewriteSwitched, nil, nil
	doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	doc.One(`[data-rewrite-step="app"]`)
	doc.AssertNone(`[data-rewrite-step="github"]`)

	fake.rw.State, fake.rw.UndoneAt, fake.rw.UndoneBy = gitserver.RewriteUndone, time.Now(), f.uids["root"]
	doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`[data-rewrite-state]`).Text(); got != "undone" {
		t.Errorf("state = %q", got)
	}
	doc.AssertNone(`[data-rewrite-steps]`, `[data-rewrite-remains]`)
	settings = htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings"))
	settings.One(`a[data-rewrites-row]`)
	settings.AssertNone(`a[data-rewrites-allow]`)

	// A discarded one, or one left too long, is not a record worth a line.
	fake.rw.State = gitserver.RewriteCancelled
	htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings")).AssertNone(`#history-rewrites`)
	fake.rw.State, fake.rw.CreatedAt = gitserver.RewriteVerified, time.Now().Add(-gitserver.RewriteWait-time.Hour)
	htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings")).AssertNone(`#history-rewrites`)
	htmltest.Parse(t, f.page(t, "rowan", rewritePath)).AssertNone(`form[data-rewrite-confirm]`)
}

func TestRepoRemovedFileAllow(t *testing.T) {
	t.Parallel()
	f, fake := rewriteFixture(t, true)
	fake.rw.State, fake.rw.AppliedAt = gitserver.RewriteDone, time.Now()
	const path = "/rowan/widgets/settings/removed-file"
	id := strings.Repeat("ab", 20)
	htmltest.Parse(t, f.page(t, "rowan", path)).One(`form[data-removed-file-form] input[name="file"]`)

	if _, to, body := f.send(t, "rowan", path, url.Values{"file": {id}}); to != "" || !strings.Contains(body, "to confirm") || len(fake.allowed) != 0 {
		t.Errorf("with no name typed: %q %v", to, fake.allowed)
	}
	if status, _, _ := f.send(t, "remy", path, url.Values{"file": {id}, "confirm": {"rowan/widgets"}}); status != http.StatusNotFound {
		t.Errorf("a reader: %d", status)
	}
	_, to, _ := f.send(t, "rowan", path, url.Values{"file": {" " + strings.ToUpper(id)}, "confirm": {"rowan/widgets"}})
	if len(fake.allowed) != 1 || fake.allowed[0] != id {
		t.Fatalf("allowed %v", fake.allowed)
	}
	htmltest.Parse(t, f.page(t, "rowan", to)).One(`[data-rewrites-notice]`)
	f.signIn("rowan", time.Now().Add(-time.Hour))
	if _, to, _ := f.send(t, "rowan", path, url.Values{"file": {id}, "confirm": {"rowan/widgets"}}); !strings.HasPrefix(to, "/login/reauth") || len(fake.allowed) != 1 {
		t.Errorf("a stale sign-in: %q %v", to, fake.allowed)
	}
}
