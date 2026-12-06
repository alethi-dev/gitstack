package views_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Remove's confirm names the branch whose policy.star asks the builder for
// its checks: the repo's base branch, whatever it is called.
func TestRepoBuildersRemoveNamesTheBaseBranch(t *testing.T) {
	t.Parallel()
	b := &views.RepoSettingsBuilders{Action: "/acme/api/settings/builders", BaseBranch: "trunk",
		Builders: []views.RepoSettingsBuilder{{Name: "gha", Kind: "github", Label: "GitHub Actions", UsedBy: []string{"build", "lint"}}}}
	var buf bytes.Buffer
	if err := views.RepoBuildersSection(b).Render(context.Background(), &buf); err != nil {
		t.Fatal(err)
	}
	got := htmltest.Parse(t, buf.String()).One(`[data-builder="gha"] [data-builder-remove]`).Attr("data-builder-remove-message")
	want := "The policy.star on trunk asks gha for build and lint. With it gone, reviews that need those checks cannot land until another builder runs them."
	if got != want {
		t.Errorf("remove message = %q, want %q", got, want)
	}
}
