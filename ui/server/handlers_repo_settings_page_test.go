package server_test

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// page GETs path as handle and returns the body, failing on a non-200.
func (f *repoSettingsFixture) page(t *testing.T, handle, path string) string {
	t.Helper()
	resp := f.get(t, handle, path)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s as %s = %d; want 200\n%s", path, handle, resp.StatusCode, body)
	}
	return string(body)
}

func TestRepoSettings_LayoutAndRail(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	html := f.page(t, "rowan", "/rowan/widgets/settings")
	for _, want := range []string{
		`data-settings-page`,
		`aria-label="Repository settings sections"`,
		`id="settings-rail-access"`,
		`id="access"`,
		// The rail head's arrow and name lead back to the repository.
		`aria-label="Back to rowan/widgets"`,
		`href="/rowan/widgets" class="text-console-ink-95 no-underline hover:text-console-blue" data-repo-settings-home>widgets</a>`,
		`/static/settings.js`,
		// Two collaborators on a private repo.
		`>2 people</span>`,
		`data-tone="green"`,
		`data-repo-visibility>private</span>`,
		`data-repo-role-legend`,
		"Also manage access and delete the repository.",
		`data-confirm-remove-collab="remy"`,
		">Remove</button>",
		// The role select saves as soon as it changes.
		`hx-trigger="change"`,
		// The owner may delete, so the Danger zone and its rail line render,
		// with the delete button the shared confirm dialog drives.
		`id="danger"`,
		`id="settings-rail-danger"`,
		`>Rename, archive, delete</span>`,
		`data-repo-rename`,
		`data-repo-archive`,
		`data-repo-delete`,
		`data-repo="rowan/widgets"`,
		`data-redirect="/rowan"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// The inline confirm carries the approved copy.
	if text := htmltest.Parse(t, html).Text(); !strings.Contains(text, "Remove @remy's access?") {
		t.Error("collaborator confirm copy missing")
	}
	// A personal namespace has no org settings to link to.
	if strings.Contains(html, "rowan settings</a>") {
		t.Error("personal repo links to org settings")
	}
	if strings.Contains(html, "<script>") {
		t.Error("repo settings page carries an inline script")
	}
}

// A repo that still has .gitstack/owners.toml gets nothing from it: access
// is the repo's grants alone.
func TestRepoSettings_LegacyOwnersFileGrantsNothing(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	testutil.MustRegisterRepo(t, f.opts, "rowan", "legacy", f.uids["rowan"])
	seedMain(t, repotest.Path(f.opts.RepoRoot, "rowan", "legacy"), map[string]string{
		".gitstack/owners.toml": "writers = [\"drew\"]\n",
	})
	html := f.page(t, "rowan", "/rowan/legacy/settings")
	if strings.Contains(html, `data-collab-row="drew"`) {
		t.Error("the owners file granted drew a row")
	}
}

// TestRepoSettings_ErrorPlacement pins where each refusal renders: handle
// errors under the add field, row refusals on their row.
func TestRepoSettings_ErrorPlacement(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)

	html := f.page(t, "rowan", "/rowan/widgets/settings?err=user_not_found")
	for _, want := range []string{`data-repo-add-error`, "No GitStack user with that handle.", `aria-invalid="true"`} {
		if !strings.Contains(html, want) {
			t.Errorf("add error page missing %q", want)
		}
	}

	html = f.page(t, "rowan", "/rowan/widgets/settings?collaborator=remy&err=internal")
	if !strings.Contains(html, `data-collab-error="remy"`) || !strings.Contains(html, "Something went wrong. Try again.") {
		t.Error("row refusal missing from remy's row")
	}
	if strings.Contains(html, "data-repo-add-error") {
		t.Error("row refusal also rendered under the add form")
	}

}

// An empty repo still takes grants: access needs no commit.
func TestRepoSettings_EmptyRepoTakesGrants(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	testutil.MustRegisterRepo(t, f.opts, "rowan", "blank", f.uids["rowan"])
	html := f.page(t, "rowan", "/rowan/blank/settings")
	if !strings.Contains(html, "data-repo-add-collaborator") {
		t.Error("empty repo hides the add form")
	}
	if !strings.Contains(html, "No collaborators yet.") || !strings.Contains(html, ">No collaborators</span>") {
		t.Error("empty repo missing its empty state or rail line")
	}
	if target := f.post(t, "rowan", "/rowan/blank/settings/collaborators", url.Values{"handle": {"drew"}, "role": {"write"}}); target != "/rowan/blank/settings?granted=drew" {
		t.Errorf("grant on an empty repo redirect = %q", target)
	}
}

// TestRepoSettings_OrgSettingsLink proves the rail links to the owning
// org's settings only for viewers who manage that org.
func TestRepoSettings_OrgSettingsLink(t *testing.T) {
	t.Parallel()
	f := newRepoSettingsFixture(t)
	if err := f.opts.OrgNamespaces.Add(context.Background(), registry.OrgNamespace{Handle: "acme", CreatedByULID: f.uids["rowan"], CreatedAt: "2026-07-16T00:00:00Z"}); err != nil {
		t.Fatalf("OrgNamespaces.Add: %v", err)
	}
	if err := f.opts.OrgMembers.SeedOwner(context.Background(), "acme", f.uids["rowan"], "2026-07-16T00:00:00Z"); err != nil {
		t.Fatalf("SeedOwner: %v", err)
	}
	testutil.MustRegisterRepo(t, f.opts, "acme", "tools", f.uids["rowan"])
	html := f.page(t, "rowan", "/acme/tools/settings")
	if !strings.Contains(html, `href="/acme/-/settings"`) || !strings.Contains(html, ">acme settings</a>") {
		t.Error("org owner's rail is missing the org settings link")
	}
}
