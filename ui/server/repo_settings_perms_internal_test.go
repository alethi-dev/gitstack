package server

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestRepoSettingsData_PermissionSplit pins the page for each half of the
// repo settings permissions: a viewer who may only delete gets the Danger
// zone and nothing about access; one who may only manage access gets no
// Danger zone.
func TestRepoSettingsData_PermissionSplit(t *testing.T) {
	t.Parallel()
	root := repocachetest.Root(t)
	s := &Server{opts: Options{RepoRoot: root, Settings: local.New(root), Users: users.NewPostgresStore(dbtest.Open(t))}}
	rec := &registry.Repo{ID: repotest.ID("acme", "tools"), Namespace: "acme", Name: "tools", Visibility: registry.VisibilityPrivate}
	render := func(d views.RepoSettingsData) string {
		t.Helper()
		var buf bytes.Buffer
		if err := views.RepoSettings(d, "csrf").Render(context.Background(), &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return buf.String()
	}
	railKeys := func(d views.RepoSettingsData) string {
		var keys []string
		for _, it := range d.Rail {
			keys = append(keys, it.Key)
		}
		return strings.Join(keys, ",")
	}

	deleteOnly := s.repoSettingsData(context.Background(), rec, nil, repoSettingsPerms{Delete: true}, url.Values{})
	if got := railKeys(deleteOnly); got != "danger" {
		t.Errorf("delete-only rail = %q; want danger", got)
	}
	html := render(deleteOnly)
	if !strings.Contains(html, `id="danger"`) || !strings.Contains(html, `data-repo-delete`) || !strings.Contains(html, `data-repo="acme/tools"`) || !strings.Contains(html, `data-redirect="/acme"`) {
		t.Error("delete-only page is missing the Danger zone and its delete button")
	}
	for _, gone := range []string{`id="access"`, "data-repo-add-collaborator", "owners.toml", `id="settings-rail-access"`} {
		if strings.Contains(html, gone) {
			t.Errorf("delete-only page renders %q", gone)
		}
	}
	if text := htmltest.Parse(t, html).Text(); !strings.Contains(text, "Permanently delete acme/tools and all of its reviews. This cannot be undone.") {
		t.Error("danger copy missing")
	}

	manageOnly := s.repoSettingsData(context.Background(), rec, nil, repoSettingsPerms{ManageAccess: true}, url.Values{})
	if got := railKeys(manageOnly); got != "profile,access" {
		t.Errorf("manage-only rail = %q; want profile,access", got)
	}
	html = render(manageOnly)
	if strings.Contains(html, `id="danger"`) || strings.Contains(html, "data-repo-delete") {
		t.Error("manage-only page renders the Danger zone")
	}

	both := s.repoSettingsData(context.Background(), rec, nil, repoSettingsPerms{ManageAccess: true, Delete: true}, url.Values{})
	if got := railKeys(both); got != "profile,access,danger" {
		t.Errorf("rail = %q; want profile,access,danger", got)
	}
	if it := both.Rail[2]; it.Label != "Danger zone" || it.Status != "Rename, archive, delete" || it.Tone != views.ToneGray {
		t.Errorf("danger rail item = %+v", it)
	}
}
