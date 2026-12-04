package server_test

import (
	"context"
	"io"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// fakeModeration is a RepoModeration keeping its block list in memory.
type fakeModeration struct{ blocked []string }

func (m *fakeModeration) Blocked(context.Context, *registry.Repo) ([]views.RepoSettingsBlocked, error) {
	var out []views.RepoSettingsBlocked
	for _, h := range m.blocked {
		out = append(out, views.RepoSettingsBlocked{Handle: h, Since: "2026-10-31"})
	}
	return out, nil
}

func (m *fakeModeration) Block(_ context.Context, _ *registry.Repo, actor *users.User, handle string) error {
	switch handle {
	case "nobody":
		return uiserver.ErrBlockUnknownUser
	case actor.Handle, "casey":
		return uiserver.ErrCannotBlock
	}
	m.blocked = append(m.blocked, handle)
	return nil
}

func (m *fakeModeration) Unblock(_ context.Context, _ *registry.Repo, handle string) error {
	m.blocked = slices.DeleteFunc(m.blocked, func(h string) bool { return h == handle })
	return nil
}

// A public repo's settings list its blocked users for whoever manages
// access, block by handle with the refusals worded in the section, and
// unblock; a private repo has no Blocked section.
func TestRepoSettings_Blocked(t *testing.T) {
	t.Parallel()
	mod := &fakeModeration{}
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) { o.Moderation = mod })
	page := func() string {
		t.Helper()
		resp := f.get(t, "rowan", "/rowan/widgets/settings")
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	if strings.Contains(page(), `data-settings-section="blocked"`) {
		t.Fatal("a private repo's settings show a Blocked section")
	}
	if err := f.opts.Repos.SetVisibility(t.Context(), "rowan", "widgets", registry.VisibilityPublic); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page(), `data-settings-section="blocked"`) {
		t.Fatal("a public repo's settings have no Blocked section")
	}

	for handle, want := range map[string]string{"nobody": "user_not_found", "casey": "cannot_block"} {
		target := f.post(t, "rowan", "/rowan/widgets/settings/blocks", url.Values{"handle": {handle}})
		if !strings.Contains(target, "err="+want) || !strings.HasSuffix(target, "#blocked") {
			t.Errorf("block %s redirects to %q; want err=%s on #blocked", handle, target, want)
		}
	}
	target := f.post(t, "rowan", "/rowan/widgets/settings/blocks", url.Values{"handle": {"@Drew"}})
	if !slices.Equal(mod.blocked, []string{"drew"}) || !strings.Contains(target, "blocked=drew") {
		t.Fatalf("block @Drew: blocked %v, redirect %q", mod.blocked, target)
	}
	if body := page(); !strings.Contains(body, `data-blocked-row="drew"`) {
		t.Error("the blocked user is not listed")
	}
	f.post(t, "rowan", "/rowan/widgets/settings/blocks/drew/unblock", nil)
	if len(mod.blocked) != 0 {
		t.Fatalf("after unblock: blocked %v", mod.blocked)
	}

	// Someone who cannot manage access cannot block.
	resp := f.get(t, "remy", "/rowan/widgets/settings")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("read collaborator settings = %d; want 404", resp.StatusCode)
	}
}
