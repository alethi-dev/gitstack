package server_test

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// stubReleases is a release check that learned newest and latest.
type stubReleases struct{ newest, latest string }

func (s stubReleases) Newest() string { return s.newest }
func (s stubReleases) Latest() string { return s.latest }

// TestAdminHeaderUpdateNotice: the admin header names a newer release
// than the server runs, and which gs releases need the upgrade.
func TestAdminHeaderUpdateNotice(t *testing.T) {
	saved := buildinfo.Version
	t.Cleanup(func() { buildinfo.Version = saved })

	for _, c := range []struct {
		name, running    string
		releases         server.ReleaseInfo
		show             bool
		gsNote, running2 string
	}{
		{name: "newer, supported", running: "0.11.0+2026.11.01.a1b2c3d", releases: stubReleases{"0.12.0", "0.12.0"}, show: true, running2: "0.11.0"},
		{name: "newer gs needs it", running: "0.10.1", releases: stubReleases{"0.12.0", "0.11.2"}, show: true, gsNote: "gs releases after 0.11.2 need a newer server.", running2: "0.10.1"},
		{name: "none supported", running: "0.9.0", releases: stubReleases{"0.12.0", ""}, show: true, gsNote: "gs 0.12.0 needs a newer server.", running2: "0.9.0"},
		{name: "current", running: "0.12.0", releases: stubReleases{"0.12.0", "0.12.0"}},
		{name: "ahead", running: "0.12.1+2026.11.05.0011223", releases: stubReleases{"0.12.0", "0.12.0"}},
		{name: "dev server", running: "dev", releases: stubReleases{"0.12.0", "0.12.0"}},
		{name: "nothing learned", running: "0.10.1", releases: stubReleases{}},
		{name: "no release check", running: "0.10.1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			buildinfo.Version = c.running
			_, hs, opts := testutil.NewTestServerWithOptions(t, func(o *server.Options) { o.Releases = c.releases })
			_, adminCookie := seedFeedbackAdmin(t, opts)
			html := adminOverviewHTML(t, hs.URL, adminCookie)
			if got := strings.Contains(html, "data-admin-update="); got != c.show {
				t.Fatalf("notice shown = %v; want %v", got, c.show)
			}
			if !c.show {
				return
			}
			for _, want := range []string{
				"GitStack 0.12.0 is available.",
				"This server runs " + c.running2 + ".",
				`href="https://gitstack.sh/changelog#gs-0.12.0"`,
			} {
				if !strings.Contains(html, want) {
					t.Errorf("notice missing %q", want)
				}
			}
			if got := strings.Contains(html, "data-admin-update-gs"); got != (c.gsNote != "") {
				t.Errorf("gs note shown = %v; want %v", got, c.gsNote != "")
			}
			if c.gsNote != "" && !strings.Contains(html, c.gsNote) {
				t.Errorf("notice missing %q", c.gsNote)
			}
		})
	}
}
