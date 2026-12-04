package views_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestPageHeadFingerprintsShellAssets pins the ?v= fingerprint on the page
// head's stylesheet and scripts: the CDN stretches their browser cache to
// hours, so an unversioned URL keeps serving the previous deploy's bytes.
func TestPageHeadFingerprintsShellAssets(t *testing.T) {
	html := renderRepoHome(t, views.RepoHomeData{Namespace: "dev", Name: "sandbox"})
	for _, name := range []string{"app.css", "shell.js", "vendor/htmx.min.js"} {
		u := ui.AssetURL(name)
		if !regexp.MustCompile(`^/static/` + regexp.QuoteMeta(name) + `\?v=[0-9a-f]{12}$`).MatchString(u) {
			t.Fatalf("AssetURL(%q) = %q; want a 12-hex ?v= fingerprint", name, u)
		}
		if !strings.Contains(html, `"`+u+`"`) {
			t.Errorf("page head missing %q", u)
		}
	}
}

// TestAssetURLTracksServedBytes pins that each asset's fingerprint is its own
// served bytes: replacing one asset changes only that asset's URL.
func TestAssetURLTracksServedBytes(t *testing.T) {
	body, _, ok := ui.Asset("settings.js")
	if !ok {
		t.Fatal("settings.js not registered")
	}
	t.Cleanup(func() { ui.SetAsset("settings.js", body) })
	before, other := ui.AssetURL("settings.js"), ui.AssetURL("codebrowse.js")
	ui.SetAsset("settings.js", append([]byte("/*changed*/"), body...))
	if ui.AssetURL("settings.js") == before {
		t.Errorf("settings.js URL unchanged after its bytes changed")
	}
	if ui.AssetURL("codebrowse.js") != other {
		t.Errorf("codebrowse.js URL changed when only settings.js did")
	}
}
