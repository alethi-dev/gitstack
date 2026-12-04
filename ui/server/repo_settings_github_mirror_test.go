package server_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// fakeMirror is Options.MirrorRepoToGitHub: it records the request and
// answers refusal, or links the repo the way the JSON API does.
type fakeMirror struct {
	repos   registry.Store
	refusal *uiserver.GitHubRepoError
	// pending answers as still waiting on the app's access.
	pending bool
	got     uiserver.GitHubMirrorRequest
	calls   int
}

func (m *fakeMirror) mirror(ctx context.Context, req uiserver.GitHubMirrorRequest) (uiserver.GitHubMirrorResult, error) {
	m.calls++
	m.got = req
	if m.refusal != nil {
		return uiserver.GitHubMirrorResult{}, m.refusal
	}
	if m.pending {
		return uiserver.GitHubMirrorResult{Link: req.Repo.GitHubLink, PendingInstall: true, InstallURL: "/github/install/start"}, nil
	}
	owner, name := req.GitHubOwner, req.Name
	if l := req.Repo.GitHubLink; l.Owner != "" {
		owner, name = l.Owner, l.Repo // finishing a pending link
	}
	link := registry.GitHubLink{Owner: owner, Repo: name, InstallationID: 1, MirrorEnabled: true}
	if err := m.repos.SetGitHubLink(ctx, req.Repo.Namespace, req.Repo.Name, link); err != nil {
		return uiserver.GitHubMirrorResult{}, err
	}
	return uiserver.GitHubMirrorResult{Link: link, URL: "https://github.com/" + owner + "/" + name}, nil
}

func mirrorSettingsFixture(t *testing.T, refusal *uiserver.GitHubRepoError) (*repoSettingsFixture, *fakeMirror) {
	t.Helper()
	m := &fakeMirror{refusal: refusal}
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) {
		o.GitHubAppEnabled = true
		o.MirrorRepoToGitHub = m.mirror
	})
	m.repos = f.opts.Repos
	return f, m
}

// An unlinked repo on a server with the GitHub App gets the Mirror to
// GitHub form; submitting it mirrors the repo, and the page then shows the
// mirror with a confirmation.
func TestRepoSettingsMirrorToGitHub(t *testing.T) {
	t.Parallel()
	f, m := mirrorSettingsFixture(t, nil)
	html := f.page(t, "rowan", "/rowan/widgets/settings")
	for _, want := range []string{
		`id="github"`, `data-github-mirror-form`, `action="/rowan/widgets/settings/github/mirror"`,
		`name="name"`, `value="widgets"`, `<option value="private" selected>`, "Mirror to GitHub", "Not mirrored",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	target := f.post(t, "rowan", "/rowan/widgets/settings/github/mirror", url.Values{
		"github_owner": {"acme"}, "name": {"widgets-gh"}, "visibility": {"public"},
	})
	if m.calls != 1 || m.got.GitHubOwner != "acme" || m.got.Name != "widgets-gh" || m.got.Visibility != "public" || m.got.Caller.Handle != "rowan" {
		t.Fatalf("mirror request = %+v (%d calls); want acme/widgets-gh public as rowan", m.got, m.calls)
	}
	if !strings.Contains(target, "mirrored=1") || !strings.HasSuffix(target, "#github") {
		t.Fatalf("redirect = %q; want mirrored=1 on #github", target)
	}
	html = f.page(t, "rowan", target)
	if !strings.Contains(html, "Mirroring to acme/widgets-gh. Branches are pushing to GitHub.") || strings.Contains(html, `data-github-mirror-form`) {
		t.Errorf("after the mirror: want the notice and no form")
	}
}

// A refusal comes back under the form with what was submitted, and with
// the link that fixes it when there is one.
func TestRepoSettingsMirrorToGitHubRefused(t *testing.T) {
	t.Parallel()
	f, _ := mirrorSettingsFixture(t, &uiserver.GitHubRepoError{Status: http.StatusForbidden, Code: "github_app_install_required", Message: "not installed"})
	target := f.post(t, "rowan", "/rowan/widgets/settings/github/mirror", url.Values{
		"github_owner": {"acme"}, "name": {"other"}, "visibility": {"private"},
	})
	if !strings.Contains(target, "err=github_app_install_required") || !strings.HasSuffix(target, "#github") {
		t.Fatalf("redirect = %q; want the refusal on #github", target)
	}
	html := f.page(t, "rowan", target)
	for _, want := range []string{
		`data-github-mirror-error`, "The GitStack app is not installed on that GitHub account.",
		`href="/github/install/start?next=%2Frowan%2Fwidgets%2Fsettings"`, `value="acme"`, `value="other"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("refused page missing %q", want)
		}
	}
	if strings.Contains(html, `data-repo-add-error`) {
		t.Error("the refusal also shows under the Access form")
	}
}

// A repo linked to a GitHub repository the app cannot reach waits on the
// app instead of offering the form; a server without the GitHub App and a
// viewer who cannot manage the repo get neither.
func TestRepoSettingsMirrorToGitHubPendingAndHidden(t *testing.T) {
	t.Parallel()
	f, _ := mirrorSettingsFixture(t, nil)
	if err := f.opts.Repos.SetGitHubLink(context.Background(), "rowan", "widgets", registry.GitHubLink{Owner: "acme", Repo: "widgets", MirrorEnabled: true}); err != nil {
		t.Fatal(err)
	}
	html := f.page(t, "rowan", "/rowan/widgets/settings")
	if !strings.Contains(html, `data-github-mirror-pending`) || strings.Contains(html, `data-github-mirror-form`) || !strings.Contains(html, "Waiting for the GitHub App") ||
		!strings.Contains(html, `data-github-mirror-recheck`) {
		t.Errorf("pending link: want the wait on the app with Check again, not the form")
	}

	off := newRepoSettingsFixtureWithOptions(t, nil)
	if html := off.page(t, "rowan", "/rowan/widgets/settings"); strings.Contains(html, `data-github-mirror-form`) {
		t.Error("a server without the GitHub App offers Mirror to GitHub")
	}

	resp := f.get(t, "remy", "/rowan/widgets/settings")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("reader's settings page = %d; want 404", resp.StatusCode)
	}
}

// Check again on a pending link runs the mirror again: still unreachable,
// the section says so; reachable, it shows the mirror. An owner who did not
// start it (casey) can run it.
func TestRepoSettingsMirrorToGitHubCheckAgain(t *testing.T) {
	t.Parallel()
	f, m := mirrorSettingsFixture(t, nil)
	if err := f.opts.Repos.SetGitHubLink(context.Background(), "rowan", "widgets", registry.GitHubLink{Owner: "acme", Repo: "widgets", MirrorEnabled: true}); err != nil {
		t.Fatal(err)
	}
	m.pending = true
	target := f.post(t, "casey", "/rowan/widgets/settings/github/mirror", url.Values{})
	if m.calls != 1 || !strings.Contains(target, "pending=1") {
		t.Fatalf("check again while unreachable: %d calls, redirect %q", m.calls, target)
	}
	if html := f.page(t, "casey", target); !strings.Contains(html, `data-github-mirror-still-pending`) {
		t.Error("check again: the section does not say access is still missing")
	}
	m.pending = false
	target = f.post(t, "casey", "/rowan/widgets/settings/github/mirror", url.Values{})
	if html := f.page(t, "casey", target); !strings.Contains(html, "Mirroring to acme/widgets.") {
		t.Error("check again once reachable: the mirror is not shown")
	}
}
