package views

import (
	"context"
	"strings"
	"testing"
)

func renderLayout(ctx context.Context) string {
	var sb strings.Builder
	_ = ConsoleLayout("t", "csrf123", "").Render(ctx, &sb)
	return sb.String()
}

func TestPageHeadOmitsAnalyticsByDefault(t *testing.T) {
	out := renderLayout(context.Background())
	if strings.Contains(out, "posthog-key") {
		t.Error("analytics meta rendered without ctx info")
	}
}

func TestPageHeadRendersAnalytics(t *testing.T) {
	ctx := WithAnalytics(context.Background(), AnalyticsInfo{
		Key: "phc_x", Src: "/static/dist/analytics-abc.js",
		UserULID: "01H", UserHandle: "joel", Route: "/{ns}/{repo}/reviews/{id}",
	})
	out := renderLayout(ctx)
	for _, want := range []string{
		`name="posthog-key" content="phc_x"`,
		`name="posthog-route" content="/{ns}/{repo}/reviews/{id}"`,
		`name="posthog-user" content="01H"`,
		`name="posthog-handle" content="joel"`,
		`name="posthog-build" content="dev"`,
		`src="/static/dist/analytics-abc.js"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestPageHeadRendersCountry(t *testing.T) {
	info := AnalyticsInfo{Key: "phc_x", Src: "/static/dist/analytics-abc.js"}
	if out := renderLayout(WithAnalytics(context.Background(), info)); strings.Contains(out, "posthog-country") {
		t.Error("country meta rendered without a country")
	}
	info.Country = "DE"
	if out := renderLayout(WithAnalytics(context.Background(), info)); !strings.Contains(out, `name="posthog-country" content="DE"`) {
		t.Errorf("country meta missing in:\n%s", out)
	}
}

func TestPageHeadAnonymousOmitsUserMeta(t *testing.T) {
	ctx := WithAnalytics(context.Background(), AnalyticsInfo{
		Key: "phc_x", Src: "/static/dist/analytics-abc.js",
	})
	out := renderLayout(ctx)
	if strings.Contains(out, "posthog-user") {
		t.Error("user meta rendered for anonymous request")
	}
	if !strings.Contains(out, "posthog-key") {
		t.Error("key meta missing for anonymous request")
	}
}
