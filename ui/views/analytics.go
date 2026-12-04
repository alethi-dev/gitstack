package views

import "context"

// AnalyticsInfo is the per-request PostHog page config rendered into
// pageHead as meta tags + the analytics script tag. Zero value = render
// nothing. Set by ui/server's page wrapper when analytics is enabled.
type AnalyticsInfo struct {
	Key        string // publishable project API key
	Src        string // manifest-resolved /static/dist/ URL of the analytics entry
	UserULID   string // empty for anonymous requests
	UserHandle string
	Route      string // matched chi route pattern, so events group by page
	Country    string // anonymous site visitors' country code, for cookieless events
}

type analyticsCtxKey struct{}

// WithAnalytics returns a ctx carrying info for pageHead to render.
func WithAnalytics(ctx context.Context, info AnalyticsInfo) context.Context {
	return context.WithValue(ctx, analyticsCtxKey{}, info)
}

func analyticsFrom(ctx context.Context) (AnalyticsInfo, bool) {
	info, ok := ctx.Value(analyticsCtxKey{}).(AnalyticsInfo)
	return info, ok && info.Key != "" && info.Src != ""
}

// AnalyticsInfoForTest exposes analyticsFrom for tests in other packages.
func AnalyticsInfoForTest(ctx context.Context) (AnalyticsInfo, bool) {
	return analyticsFrom(ctx)
}

// AhrefsOrigin serves the Ahrefs Web Analytics script and receives its
// page-view beacons. The site pages' CSP lets the script connect back to it.
const AhrefsOrigin = "https://analytics.ahrefs.com"

type ahrefsCtxKey struct{}

// WithAhrefsKey returns a ctx carrying the Ahrefs Web Analytics key for
// SiteHead to render. The public site sets it; console pages never do.
func WithAhrefsKey(ctx context.Context, key string) context.Context {
	return context.WithValue(ctx, ahrefsCtxKey{}, key)
}

func ahrefsKeyFrom(ctx context.Context) string {
	key, _ := ctx.Value(ahrefsCtxKey{}).(string)
	return key
}
