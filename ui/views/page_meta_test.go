package views

import (
	"context"
	"strings"
	"testing"
)

// TestPageHeadRendersPageMeta pins the console head's canonical and share
// tags: absolute URLs from the stamped address, the page title as the share
// title, and the description in all three description tags.
func TestPageHeadRendersPageMeta(t *testing.T) {
	ctx := WithPageURL(context.Background(), PageURL{Origin: "https://gitstack.sh", Path: "/demo/acme-pay/reviews/R7/1"})
	ctx = WithPageDescription(ctx, "Review R7 in demo/acme-pay.")
	out := renderLayout(ctx)
	for _, want := range []string{
		`<meta name="description" content="Review R7 in demo/acme-pay.">`,
		`<link rel="canonical" href="https://gitstack.sh/demo/acme-pay/reviews/R7/1">`,
		`<meta property="og:title" content="t">`,
		`<meta property="og:description" content="Review R7 in demo/acme-pay.">`,
		`<meta property="og:url" content="https://gitstack.sh/demo/acme-pay/reviews/R7/1">`,
		`<meta name="twitter:card" content="summary">`,
		`<meta name="twitter:description" content="Review R7 in demo/acme-pay.">`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// No card stamped: no image tags, and never the marketing site's card.
	for _, unwanted := range []string{"og:image", "twitter:image", "og-default.png"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("%q rendered without a card:\n%s", unwanted, out)
		}
	}
}

// TestPageHeadPageMetaParts pins what renders without each part: no
// address leaves out the canonical and share tags (they must be absolute),
// and no description leaves out only the description tags.
func TestPageHeadPageMetaParts(t *testing.T) {
	out := renderLayout(WithPageDescription(context.Background(), "d"))
	if !strings.Contains(out, `<meta name="description" content="d">`) {
		t.Errorf("description missing without an address:\n%s", out)
	}
	if strings.Contains(out, "canonical") || strings.Contains(out, "og:") {
		t.Errorf("share tags rendered without an address:\n%s", out)
	}

	out = renderLayout(WithPageURL(context.Background(), PageURL{Origin: "https://gitstack.sh", Path: "/login"}))
	if !strings.Contains(out, `<link rel="canonical" href="https://gitstack.sh/login">`) {
		t.Errorf("canonical missing:\n%s", out)
	}
	if strings.Contains(out, "description") {
		t.Errorf("description tags rendered without a description:\n%s", out)
	}
}

// TestPageHeadRendersPageImage: a page's card is og:image and
// twitter:image, on the page's origin with its query, with the large X card.
func TestPageHeadRendersPageImage(t *testing.T) {
	ctx := WithPageURL(context.Background(), PageURL{Origin: "https://gitstack.sh", Path: "/alice/site"})
	ctx = WithPageImage(ctx, "/og/repo/alice/site.png?v=abc")
	out := renderLayout(ctx)
	for _, want := range []string{
		`<meta property="og:image" content="https://gitstack.sh/og/repo/alice/site.png?v=abc">`,
		`<meta property="og:image:width" content="1200">`,
		`<meta property="og:image:height" content="630">`,
		`<meta name="twitter:card" content="summary_large_image">`,
		`<meta name="twitter:image" content="https://gitstack.sh/og/repo/alice/site.png?v=abc">`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "og-default.png") {
		t.Errorf("default card still named:\n%s", out)
	}
}
