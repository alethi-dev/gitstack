package server_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

func profileChecked(html string) string {
	for _, m := range []string{activity.ModeActivity, activity.ModeCommits} {
		if strings.Contains(html, `value="`+m+`" checked`) {
			return m
		}
	}
	return ""
}

// TestSettings_ProfileSection pins the Profile section: Activity by
// default, a change saves through the htmx POST and answers with the
// section and its rail line, the stored mode decides what the chart opens
// on, and an unknown mode is refused.
func TestSettings_ProfileSection(t *testing.T) {
	t.Parallel()
	var rec *activity.Recorder
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *uiserver.Options, sqlDB *sql.DB) {
		rec = activity.New(sqlDB, sqlDB)
		o.Activity = rec
	})
	uid, sid := settingsViewer(t, opts, users.User{Handle: "joel"})

	_, _, html := settingsGet(t, hs, sid, "/settings")
	for _, want := range []string{
		`id="profile"`, `chart opens on</span>`, `hx-post="/settings/profile"`,
		`data-settings-rail-text>Chart opens on Activity<`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("settings page missing %q", want)
		}
	}
	if got := profileChecked(html); got != activity.ModeActivity {
		t.Fatalf("checked = %q; want activity", got)
	}

	status, frag := settingsPost(t, hs, sid, "/settings/profile", url.Values{"mode": {"commits"}})
	if status != http.StatusOK || profileChecked(frag) != activity.ModeCommits {
		t.Fatalf("POST = %d, checked %q; body=%s", status, profileChecked(frag), frag)
	}
	for _, want := range []string{`data-settings-profile-saved`, `id="settings-rail-profile"`, `hx-swap-oob="true"`, `data-settings-rail-text>Chart opens on Commits<`} {
		if !strings.Contains(frag, want) {
			t.Errorf("fragment missing %q", want)
		}
	}
	if m, _ := rec.ChartMode(context.Background(), uid); m != activity.ModeCommits {
		t.Fatalf("stored = %q; want commits", m)
	}

	status, frag = settingsPost(t, hs, sid, "/settings/profile", url.Values{"mode": {"weekly"}})
	if status != http.StatusOK || !strings.Contains(frag, `data-settings-profile-error`) || profileChecked(frag) != activity.ModeCommits {
		t.Fatalf("unknown mode = %d, want the inline error over the stored choice; body=%s", status, frag)
	}
}

// Without the chart wired the section is not on the page.
func TestSettings_ProfileSectionNeedsTheChart(t *testing.T) {
	t.Parallel()
	_, hs, opts := testutil.NewTestServer(t)
	_, sid := settingsViewer(t, opts, users.User{Handle: "joel"})
	if _, _, html := settingsGet(t, hs, sid, "/settings"); strings.Contains(html, `id="profile"`) {
		t.Error("settings page has a Profile section with no chart")
	}
}
