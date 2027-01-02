package server_test

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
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
	commits []gitserver.RewrittenBranch
	asked   []gitserver.RewriteCommitsRequest
	applied []gitserver.ApplyRewriteRequest
	removed []gitserver.RemovedFile
	calls   []string
	err     error
}

func (f *fakeRewrites) ListRewrites(context.Context, gitserver.RepoID) ([]gitserver.Rewrite, error) {
	return []gitserver.Rewrite{f.rw}, nil
}

func (f *fakeRewrites) GetRewrite(_ context.Context, _ gitserver.RepoID, id string) (gitserver.Rewrite, error) {
	if id != f.rw.ID {
		return gitserver.Rewrite{}, &gitserver.RewriteRefusal{Code: gitserver.RewriteNotFound}
	}
	return f.rw, nil
}

func (f *fakeRewrites) RewriteCommits(_ context.Context, req gitserver.RewriteCommitsRequest) ([]gitserver.RewrittenBranch, error) {
	f.asked = append(f.asked, req)
	return f.commits, nil
}

func (f *fakeRewrites) RewriteFiles(context.Context, gitserver.RepoID, string, int) ([]gitserver.RewrittenFileChange, error) {
	return []gitserver.RewrittenFileChange{{FileChange: gitserver.FileChange{Path: "docs/partners.md", Status: "M", Added: 1, Removed: 1}, Old: oldSHA, New: newSHA}}, nil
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

func (f *fakeRewrites) RemovedFiles(_ context.Context, _ gitserver.RepoID, blobs []string) ([]gitserver.RemovedFile, error) {
	var out []gitserver.RemovedFile
	for _, file := range f.removed {
		if slices.Contains(blobs, file.ID) {
			out = append(out, file)
		}
	}
	return out, nil
}

func (f *fakeRewrites) AllowRemovedFiles(_ context.Context, _ gitserver.RepoID, blobs []string, by string) error {
	for i := range f.removed {
		if slices.Contains(blobs, f.removed[i].ID) {
			f.removed[i].AllowedAt, f.removed[i].AllowedBy = time.Now(), by
			f.rw.Allowed = append(f.rw.Allowed, f.removed[i])
		}
	}
	return f.err
}

const rewritePath = "/rowan/widgets/settings/rewrites/rw1"

var oldSHA, newSHA = strings.Repeat("a1", 20), strings.Repeat("b2", 20)

// fakeRewriteDiffs knows one change, and only inside rewrite rw1.
type fakeRewriteDiffs struct{ gitserver.Diffs }

func (fakeRewriteDiffs) FileList(_ context.Context, _ gitserver.RepoID, rng gitserver.DiffRange) (gitserver.FileList, error) {
	if rng.Rewrite != "rw1" {
		return gitserver.FileList{}, errors.New("read outside the rewrite")
	}
	if rng.Base != oldSHA {
		return gitserver.FileList{}, nil
	}
	return gitserver.FileList{Files: []gitserver.FileChange{{Path: "docs/partners.md", Status: "M", Added: 1, Removed: 1}}}, nil
}

func (fakeRewriteDiffs) FileDiff(_ context.Context, req gitserver.FileDiffRequest, w io.Writer) (gitserver.FileDiffInfo, error) {
	if req.Range.Rewrite != "rw1" || req.Range.Base != oldSHA || req.Range.Tip != newSHA {
		return gitserver.FileDiffInfo{}, gitserver.ErrPathNotFound
	}
	_, err := io.WriteString(w, "diff --git a/docs/partners.md b/docs/partners.md\n--- a/docs/partners.md\n+++ b/docs/partners.md\n@@ -1 +1 @@\n-the key\n+removed\n")
	return gitserver.FileDiffInfo{Base: oldSHA, Change: gitserver.FileChange{Path: "docs/partners.md", Status: "M", Added: 1, Removed: 1}}, err
}

func (fakeRewriteDiffs) DiffBlob(_ context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	if req.Rewrite != "rw1" {
		return gitserver.BlobInfo{}, nil, errors.New("read outside the rewrite")
	}
	return gitserver.BlobInfo{}, io.NopCloser(strings.NewReader("removed\n")), nil
}

func rewriteFixture(t *testing.T, deletes bool) (*repoSettingsFixture, *fakeRewrites) {
	t.Helper()
	fake := &fakeRewrites{}
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.Rewrites, o.StorageDeletes, o.Diffs = fake, deletes, fakeRewriteDiffs{o.Diffs}
	})
	fake.rw = gitserver.Rewrite{ID: "rw1", State: gitserver.RewriteVerified, CreatedAt: time.Now(), CreatedBy: f.uids["casey"],
		Report: gitserver.RewriteReport{Commits: 1204, Rewritten: 340, FirstRewritten: "4c1d09a11111", FileCount: 1,
			Files:    []gitserver.RewrittenFile{{Path: "docs/partners.md", Commits: 38}},
			Refs:     []gitserver.RewrittenRef{{Name: "refs/heads/main", Old: "9f2ab1022222", New: "77de0c433333", SameFiles: false}, {Name: "refs/tags/v1", Old: "a", New: "b"}},
			Diffs:    []gitserver.RewrittenPatchset{{ReviewID: "R4", Patchset: 2}},
			Lost:     []gitserver.RewrittenPatchset{{ReviewID: "R5", Patchset: 1}},
			Comments: []gitserver.RewrittenFileComment{{ReviewID: "R4", CommentID: "c1", File: "docs/partners.md"}}, CommentCount: 1,
			GitHub: &gitserver.RewriteGitHub{Repo: "acme/site", Branches: []string{"main"}, Ahead: []string{"hotfix"}, Unknown: []string{"refs/heads/wip"}, Rules: map[string]string{"main": `ruleset "protect-main" blocks force pushes`},
				Pulls: []int{7, 12}, PullsUnknown: 1}}}
	fake.commits = []gitserver.RewrittenBranch{
		{Ref: "refs/heads/main", Total: 60, Commits: []gitserver.RewrittenCommit{{Old: oldSHA, New: newSHA, Title: "add <partners>", ReviewID: "R4"}}},
		{Ref: "refs/heads/a", Total: 1}, {Ref: "refs/tags/v1", Total: 1}, {Ref: gitserver.RewrittenInReviews, Total: 2},
	}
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

func TestRepoRewriteWaiting(t *testing.T) {
	t.Parallel()
	f, fake := rewriteFixture(t, true)
	fake.rw.Report.Unsigned = 1204
	for i := range 7 {
		fake.commits = append(fake.commits, gitserver.RewrittenBranch{Ref: "refs/tags/old-" + strconv.Itoa(i), Total: 1})
	}
	doc := htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`#rewrite-heading`).Text(); !strings.Contains(got, "Remove content from 1 file") || !strings.Contains(got, "Not started") {
		t.Errorf("heading = %q", got)
	}
	for step, want := range map[string]string{"confirm": "Not started", "gitstack": "Not started", "github": "Not started"} {
		if got := doc.One(`[data-rewrite-step="` + step + `"]`).Text(); !strings.Contains(got, want) {
			t.Errorf("step %s = %q, want %q", step, got, want)
		}
	}
	if got := doc.One(`[data-rewrite-notice="rules"]`).Text(); !strings.Contains(got, `Ruleset "protect-main" blocks force pushes.`) {
		t.Errorf("rules = %q", got)
	}
	doc.One(`[data-rewrite-notice="rules"] a[href="https://github.com/acme/site/settings/rules"]`)
	if got := doc.One(`[data-rewrite-notice="ahead"]`).Text(); !strings.Contains(got, "A branch on GitHub has newer commits.") || !strings.Contains(got, "hotfix") {
		t.Errorf("ahead = %q", got)
	}
	doc.One(`[data-rewrite-files] [data-widget="diff-viewer"]`)
	doc.AssertNone(`#rewrite-progress[hx-get]`, `[data-rewrite-todos]`)

	got := doc.One(`[data-rewrite-commits]`).Text()
	for _, want := range []string{"340 of 1,204", "add <partners>", "Show 50 more", "Show 1 more branch", "Only in reviews"} {
		if !strings.Contains(got, want) {
			t.Errorf("commits lack %q: %q", want, got)
		}
	}
	// Until it starts the old commit is the one to open.
	doc.One(`[data-rewrite-branch="refs/heads/main"] a[href="/rowan/widgets/commit/` + oldSHA + `"]`)
	// A row's own target must not reach its links, which are boosted.
	doc.One(`[data-rewrite-branch="refs/heads/main"] details[hx-trigger="toggle once"][hx-disinherit="*"] a[href="/rowan/widgets/reviews/R4"]`)
	// The first branch is open. The others ask for their commits once opened.
	doc.One(`details[open][data-rewrite-branch]`)
	doc.One(`details[open][data-rewrite-branch="refs/heads/main"] [data-rewrite-commit]`)
	doc.One(`[data-rewrite-branch="refs/tags/v1"] [data-rewrite-more][hx-trigger="toggle from:closest details once"][hx-get*="skip=0"]`)
	if fake.asked[0].Limit == 0 || fake.asked[0].Ref != "" {
		t.Errorf("asked for %+v", fake.asked[0])
	}

	if got := doc.One(`#rewrite-dialog`).Text(); !strings.Contains(got, "1,204 commits lose their signature. 1 older version of a review loses its diff.") || strings.Contains(got, "author") {
		t.Errorf("dialog = %q", got)
	}
	doc.One(`#rewrite-dialog form[data-rewrite-confirm="rowan/widgets"] button[type="submit"][disabled]`)
	doc.One(`[data-rewrite-delete-now]`)
	doc.AssertNone(`input[name="reason"]`)
	// A site admin who does not own the repo has to say why.
	htmltest.Parse(t, f.page(t, "root", rewritePath)).One(`input[name="reason"][required]`)

	// One that can no longer be applied has nothing to confirm.
	for want, moved := range map[string][]string{
		"side and 1 more changed after this was prepared": {"refs/gitstack/branches/side/manifest", "refs/gitstack/reviews/R7/patchsets/1", "refs/heads/main", "refs/heads/side"},
		"The repo changed after this was prepared":        {"refs/gitstack/reviews/R7/patchsets/1"},
	} {
		fake.rw.Moved = moved
		doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
		if got := doc.One(`[data-rewrite-state="warn"]`).Text(); got != "Out of date" {
			t.Errorf("state = %q", got)
		}
		if got := doc.One(`[data-rewrite-notice="moved"]`).Text(); !strings.Contains(got, want) {
			t.Errorf("notice = %q, want %q", got, want)
		}
	}
	doc.One(`[data-rewrite-notice="moved"] button[hx-post="` + rewritePath + `/cancel"]`)
	doc.One(`[data-rewrite-command] [data-copy-text="gs repo rewrite-history remove"]`)
	doc.AssertNone(`#rewrite-dialog`, `[data-rewrite-ask]`, `[data-rewrite-notice="rules"]`)

	off, _ := rewriteFixture(t, false)
	htmltest.Parse(t, off.page(t, "rowan", rewritePath)).AssertNone(`[data-rewrite-delete-now]`)
}

// What a waiting rewrite removes takes a recent sign-in to read, by any of
// its addresses.
func TestRepoRewriteContent(t *testing.T) {
	t.Parallel()
	f, fake := rewriteFixture(t, true)
	pair := "old=" + oldSHA + "&new=" + newSHA
	content := []string{rewritePath, rewritePath + "/commits?ref=refs/heads/main&skip=1", rewritePath + "/commits?" + pair, rewritePath + "/diff?file=docs/partners.md"}
	resp := f.get(t, "", rewritePath)
	resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/login?next="+url.QueryEscape(rewritePath) {
		t.Errorf("signed out, the page goes to %q", got)
	}
	f.signIn("rowan", time.Now().Add(-sessions.RecentAuth-time.Minute))
	for _, path := range content {
		resp := f.get(t, "rowan", path)
		resp.Body.Close()
		if got := resp.Header.Get("Location"); got != "/login/reauth?next="+url.QueryEscape(rewritePath) {
			t.Errorf("%s with a stale sign-in goes to %q", path, got)
		}
	}
	for _, path := range append(content, rewritePath+"/status") {
		resp := f.get(t, "remy", path)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("a reader gets %s: %d", path, resp.StatusCode)
		}
	}
	f.signIn("rowan", time.Now())

	fake.commits = fake.commits[:1]
	rows := f.page(t, "rowan", content[1])
	if req := fake.asked[len(fake.asked)-1]; req.Ref != "refs/heads/main" || req.Skip != 1 || !strings.Contains(rows, "Show 50 more") || !strings.Contains(rows, "skip=2") {
		t.Errorf("the next commits: %+v %s", req, rows)
	}
	if got := f.page(t, "rowan", content[2]); !strings.Contains(got, `data-widget="diff-viewer"`) || !strings.Contains(got, "docs/partners.md") {
		t.Errorf("an opened commit = %s", got)
	}
	if got := f.page(t, "rowan", rewritePath+"/commits?old="+newSHA+"&new="+oldSHA); !strings.Contains(got, "Same files") {
		t.Errorf("a commit with the same files = %s", got)
	}
	for _, path := range []string{content[3], content[3] + "&" + pair} {
		if got := f.page(t, "rowan", path); !strings.Contains(got, "the key") || strings.Contains(got, "new_blob_lines") || !strings.Contains(got, `"tip_sha":""`) {
			t.Errorf("%s = %s", path, got)
		}
	}
	for path, want := range map[string]int{"/diff?file=other.md": 404, "/commits?old=main&new=HEAD": 400, "/commits?ref=refs/heads/main": 400} {
		resp := f.get(t, "rowan", rewritePath+path)
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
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
	if req := fake.applied[len(fake.applied)-1]; req.ID != "rw1" || req.ActorULID != f.uids["rowan"] || req.Reason != "a key leaked" || !req.DeleteNow || !req.Background || req.Repo.String() != "rowan/widgets" {
		t.Errorf("applied %+v", req)
	}
	if _, to, _ := f.send(t, "rowan", rewritePath+"/cancel", nil); to != rewritePath || fake.calls[0] != "cancel rw1" {
		t.Errorf("cancel: %q %v", to, fake.calls)
	}
}

// rewriteSwitched is the fixture once the repo moved.
func rewriteSwitched(t *testing.T) (*repoSettingsFixture, *fakeRewrites) {
	t.Helper()
	f, fake := rewriteFixture(t, true)
	fake.rw.State, fake.rw.AppliedAt, fake.rw.AppliedBy = gitserver.RewriteSwitched, time.Now(), f.uids["rowan"]
	fake.rw.Report.Files = nil
	// Nothing it removed shows any more, so an older sign-in will do.
	f.signIn("rowan", time.Now().Add(-sessions.RecentAuth-time.Minute))
	return f, fake
}

func TestRepoRewriteProgress(t *testing.T) {
	t.Parallel()
	f, fake := rewriteSwitched(t)
	over := gitserver.RewriteStep{DoneAt: time.Now()}
	gitstack := map[string]gitserver.RewriteStep{gitserver.RewriteStepMarker: over, gitserver.RewriteStepApp: over}
	with := func(name string, st gitserver.RewriteStep) map[string]gitserver.RewriteStep {
		out := maps.Clone(gitstack)
		out[name] = st
		return out
	}
	all := with(gitserver.RewriteStepGitHub, over)
	all[gitserver.RewriteStepFiles] = over
	skipped := maps.Clone(all)
	skipped[gitserver.RewriteStepGitHub] = gitserver.RewriteStep{DoneAt: time.Now(), SkippedBy: "x"}
	const refused = "remote: error: GH013: Repository rule violations found for refs/heads/main."

	for name, tc := range map[string]struct {
		state       string
		steps       map[string]gitserver.RewriteStep
		mark, line  string
		app, github string
		notice      string
		say         []string
	}{
		"just switched":   {state: gitserver.RewriteSwitched, mark: "run", line: "In progress", app: "In progress", github: "Not started"},
		"a step failed":   {state: gitserver.RewriteSwitched, steps: with(gitserver.RewriteStepApp, gitserver.RewriteStep{Error: "step app: no database"}), mark: "bad", line: "Failed", app: "Failed", github: "Not started", notice: "failed", say: []string{"Updating GitStack failed.", "no database", "Try again"}},
		"pushing":         {state: gitserver.RewriteSwitched, steps: with(gitserver.RewriteStepGitHub, gitserver.RewriteStep{Code: gitserver.RewriteGitHubPushing, Error: "step github: the pushes go on"}), mark: "run", line: "In progress", app: "Complete", github: "In progress"},
		"refused":         {state: gitserver.RewriteSwitched, steps: with(gitserver.RewriteStepGitHub, gitserver.RewriteStep{Error: refused}), mark: "bad", line: "Failed", app: "Complete", github: "Failed", notice: "blocked", say: []string{`Ruleset "protect-main" blocks force pushes.`, "Landing is paused.", "Try again", "Open GitHub rules"}},
		"push failed":     {state: gitserver.RewriteSwitched, steps: with(gitserver.RewriteStepGitHub, gitserver.RewriteStep{Error: "step github: connection reset"}), mark: "bad", line: "Failed", app: "Complete", github: "Failed", notice: "push", say: []string{"The push to GitHub failed.", "connection reset", "Try again"}},
		"ahead":           {state: gitserver.RewriteSwitched, steps: with(gitserver.RewriteStepGitHub, gitserver.RewriteStep{Code: gitserver.RewriteGitHubAhead, Branches: []string{"main"}}), mark: "bad", line: "Failed", app: "Complete", github: "Failed", notice: "ahead", say: []string{"GitHub has newer commits.", "Try again", "See the commits"}},
		"releasing files": {state: gitserver.RewriteSwitched, steps: with(gitserver.RewriteStepGitHub, over), mark: "run", line: "In progress", app: "In progress", github: "Complete"},
		"done":            {state: gitserver.RewriteDone, steps: all, mark: "done", line: "Complete", app: "Complete", github: "Complete"},
		"GitHub skipped":  {state: gitserver.RewriteDone, steps: skipped, mark: "warn", line: "Complete, GitHub skipped", app: "Complete", github: "Skipped"},
		"being undone":    {state: gitserver.RewriteUndoing, steps: with(gitserver.RewriteStepGitHub, gitserver.RewriteStep{Error: refused}), mark: "bad", line: "Failed", app: "Complete", github: "Failed", notice: "blocked"},
		"undoing":         {state: gitserver.RewriteUndoing, mark: "run", line: "Undoing", app: "In progress", github: "Not started"},
	} {
		fake.rw.State, fake.rw.Steps = tc.state, tc.steps
		doc := htmltest.Parse(t, f.page(t, "rowan", rewritePath))
		if got := doc.One(`[data-rewrite-state="` + tc.mark + `"]`).Text(); got != tc.line {
			t.Errorf("%s: %q, want %q", name, got, tc.line)
		}
		for step, want := range map[string]string{"gitstack": tc.app, "github": tc.github} {
			if got := doc.One(`[data-rewrite-step="` + step + `"]`).Text(); !strings.Contains(got, want) {
				t.Errorf("%s: step %s = %q, want %q", name, step, got, want)
			}
		}
		if tc.notice != "" {
			got := doc.One(`[data-rewrite-notice="` + tc.notice + `"]`).Text()
			for _, want := range tc.say {
				if !strings.Contains(got, want) {
					t.Errorf("%s: %q lacks %q", name, got, want)
				}
			}
		} else {
			doc.AssertNone(`[data-rewrite-notice]`)
		}
		doc.AssertNone(`[data-rewrite-files]`, `#rewrite-dialog`, `[data-rewrite-ask]`, `[data-rewrite-commits] details[hx-get]`)
		if tc.state == gitserver.RewriteDone {
			doc.AssertNone(`#rewrite-progress[hx-get]`)
			continue
		}
		// The region asks for itself, and hears nothing until something changes.
		poll := doc.One(`#rewrite-progress`).Attr("hx-get")
		resp := f.get(t, "rowan", poll)
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Errorf("%s: an unchanged region answers %d", name, resp.StatusCode)
		}
		fake.rw.State, fake.rw.Steps = gitserver.RewriteDone, all
		if got := f.page(t, "rowan", poll); !strings.Contains(got, `data-rewrite-state="done"`) || strings.Count(got, `hx-swap-oob="true"`) != 2 {
			t.Errorf("%s: once done the region answers %s", name, got)
		}
	}

	fake.rw.State, fake.rw.Steps = gitserver.RewriteSwitched, with(gitserver.RewriteStepGitHub, gitserver.RewriteStep{Code: gitserver.RewriteGitHubAhead, Branches: []string{"main"}})
	doc := htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	doc.One(`[data-copy-text="gs repo resync-github --force main rowan/widgets"]`)
	doc.One(`[data-rewrite-notice="ahead"] a[href="https://github.com/acme/site/commits/main"]`)
	// Now the new commit is the one to open.
	doc.One(`[data-rewrite-commits] a[href="/rowan/widgets/commit/` + newSHA + `"][title="` + newSHA + `"]`)
	if _, to, _ := f.send(t, "rowan", rewritePath+"/retry", nil); to != rewritePath || len(fake.calls) != 1 || fake.calls[0] != "retry rw1" {
		t.Errorf("retry: %q %v", to, fake.calls)
	}

	// With no mirror there is no GitHub to speak of.
	fake.rw.Report.GitHub, fake.rw.Steps = nil, nil
	htmltest.Parse(t, f.page(t, "rowan", rewritePath)).AssertNone(`[data-rewrite-step="github"]`)
}

func TestRepoRewriteOver(t *testing.T) {
	t.Parallel()
	f, fake := rewriteSwitched(t)
	settings := htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings"))
	if got := settings.One(`a[data-rewrites-row][href="` + rewritePath + `"]`).Text(); !strings.Contains(got, "340 commits") || !strings.Contains(got, "finishing") {
		t.Errorf("settings row = %q", got)
	}

	fake.rw.State = gitserver.RewriteDone
	doc := htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`h1`).Text(); got != "Removed content from 1 file" {
		t.Errorf("title = %q", got)
	}
	doc.One(`[data-rewrite-todo="clones"] [data-copy-text="gs clone rowan/widgets"]`)
	doc.One(`[data-rewrite-todo="github"] a[href^="https://docs.github.com/"]`)
	doc.One(`[data-rewrite-todo="branches"] a[href="https://github.com/acme/site/branches"]`)
	doc.One(`[data-rewrite-todo="comments"] a[href="/rowan/widgets/reviews/R4#comment-c1"]`)
	fake.rw.Report.GitHub, fake.rw.Report.Comments, fake.rw.DeleteNow = nil, nil, true
	doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`[data-rewrite-state]`).Text(); got != "Complete" {
		t.Errorf("state = %q", got)
	}
	doc.One(`[data-rewrite-todo="clones"]`)
	doc.AssertNone(`[data-rewrite-todo="github"]`, `[data-rewrite-todo="branches"]`, `[data-rewrite-todo="comments"]`, `[data-rewrite-todo="storage"]`)

	fake.rw.State, fake.rw.UndoneAt, fake.rw.UndoneBy = gitserver.RewriteUndone, time.Now(), f.uids["root"]
	doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`[data-rewrite-state]`).Text(); !strings.HasPrefix(got, "Undone ") || strings.Contains(got, "root") {
		t.Errorf("state = %q", got)
	}
	doc.AssertNone(`[data-rewrite-step]`, `[data-rewrite-todos]`, `[data-rewrite-commits]`)
	settings = htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings"))
	settings.One(`a[data-rewrites-row]`)

	// A discarded one, or one left too long, is not a record worth a line.
	for line, rw := range map[string]gitserver.Rewrite{
		"Discarded": {ID: "rw1", State: gitserver.RewriteCancelled},
		"Expired":   {ID: "rw1", State: gitserver.RewriteVerified, CreatedAt: time.Now().Add(-gitserver.RewriteWait - time.Hour)},
	} {
		fake.rw = rw
		htmltest.Parse(t, f.page(t, "rowan", "/rowan/widgets/settings")).AssertNone(`#history-rewrites`)
		doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
		if got := doc.One(`[data-rewrite-state]`).Text(); got != line {
			t.Errorf("state = %q, want %q", got, line)
		}
		doc.AssertNone(`#rewrite-dialog`, `[data-rewrite-commits]`, `[data-rewrite-files]`, `[data-rewrite-step]`)
	}
}

// The address a refused push prints opens a form with its files filled in.
// Once they are back in, the rewrite's page lists them.
func TestRepoRemovedFilesAllow(t *testing.T) {
	t.Parallel()
	f, fake := rewriteFixture(t, true)
	fake.rw.State, fake.rw.AppliedAt = gitserver.RewriteDone, time.Now()
	a, b := strings.Repeat("ab", 20), strings.Repeat("cd", 20)
	fake.removed = []gitserver.RemovedFile{{ID: a, Path: "docs/<partners>.md", RewriteID: "rw1"}, {ID: b, RewriteID: "rw1"}}
	const path = "/rowan/widgets/settings/removed-file"
	htmltest.Parse(t, f.page(t, "rowan", rewritePath)).AssertNone(`[data-rewrite-allowed]`)
	status := func(handle, path string) (int, string) {
		t.Helper()
		resp := f.get(t, handle, path)
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}

	link := path + "?file=" + strings.ToUpper(a) + "&file=" + b + "&file=" + a
	doc := htmltest.Parse(t, f.page(t, "rowan", link))
	doc.One(`form[data-removed-file-form] input[type="hidden"][name="file"][value="` + a + `"]`)
	doc.One(`form[data-removed-file-form] input[type="hidden"][name="file"][value="` + b + `"]`)
	if got := doc.One(`main ul`).Text(); !strings.Contains(got, "docs/<partners>.md") || !strings.Contains(got, b) {
		t.Errorf("the form names %q", got)
	}
	for _, none := range []string{path, path + "?file=" + a[:12], path + "?file=" + strings.Repeat("ef", 20)} {
		if code, _ := status("rowan", none); code != http.StatusNotFound {
			t.Errorf("GET %s = %d", none, code)
		}
	}
	if code, _ := status("remy", link); code != http.StatusNotFound {
		t.Errorf("a reader sees the form: %d", code)
	}

	files := url.Values{"file": {a, b}}
	if _, to, body := f.send(t, "rowan", path, files); to != "" || !strings.Contains(body, "to confirm") || len(fake.rw.Allowed) != 0 {
		t.Errorf("with no name typed: %q %v", to, fake.rw.Allowed)
	}
	files.Set("confirm", "rowan/widgets")
	if code, _, _ := f.send(t, "remy", path, files); code != http.StatusNotFound || len(fake.rw.Allowed) != 0 {
		t.Errorf("a reader: %d %v", code, fake.rw.Allowed)
	}
	f.signIn("rowan", time.Now().Add(-time.Hour))
	back := url.QueryEscape(path + "?file=" + a + "&file=" + b)
	if _, to, _ := f.send(t, "rowan", path, files); to != "/login/reauth?next="+back || len(fake.rw.Allowed) != 0 {
		t.Errorf("a stale sign-in: %q %v", to, fake.rw.Allowed)
	}
	f.signIn("rowan", time.Now())
	if _, to, _ := f.send(t, "rowan", path, files); to != rewritePath || len(fake.rw.Allowed) != 2 {
		t.Fatalf("allow: %q %v", to, fake.rw.Allowed)
	}
	doc = htmltest.Parse(t, f.page(t, "rowan", rewritePath))
	if got := doc.One(`[data-rewrite-allowed-file="` + a + `"]`).Text(); !strings.Contains(got, "docs/<partners>.md") || !strings.Contains(got, "by rowan") {
		t.Errorf("the record = %q", got)
	}
	doc.One(`[data-rewrite-allowed-file="` + b + `"]`)
	if code, to := status("rowan", link); code != http.StatusSeeOther || to != rewritePath {
		t.Errorf("the address again: %d %q", code, to)
	}
}
