package analytics

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReferringDomain(t *testing.T) {
	cases := []struct {
		name    string
		referer string
		want    string
	}{
		{"other site", "https://www.linkedin.com/", "www.linkedin.com"},
		{"lowercased, port and path dropped", "https://News.YCombinator.com:443/item?id=1", "news.ycombinator.com"},
		{"app referrer", "android-app://com.linkedin.android/", "com.linkedin.android"},
		{"same host", "http://example.com/blog/post", ""},
		{"same host other port", "http://example.com:8443/docs", ""},
		{"same host other case", "http://EXAMPLE.com/", ""},
		{"empty", "", ""},
		{"unparseable", "http://%zz/", ""},
		{"no host", "/relative/path", ""},
		{"not a hostname", "http://bad_host!.com/", ""},
		{"too long", "https://" + strings.Repeat("a.", 130) + "com/", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://example.com/", nil)
			if tc.referer != "" {
				r.Header.Set("Referer", tc.referer)
			}
			if got := ReferringDomain(r); got != tc.want {
				t.Errorf("ReferringDomain(%q) = %q, want %q", tc.referer, got, tc.want)
			}
		})
	}
}

func TestLandingReferrer(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		referer string
		want    string
	}{
		{"own ref param wins", "/login?ref=www.linkedin.com", "https://t.co/", "www.linkedin.com"},
		{"ref param normalized", "/login?ref=WWW.LinkedIn.COM", "", "www.linkedin.com"},
		{"invalid ref param falls back to the referer", "/login?ref=%3Cscript%3E", "https://t.co/x", "t.co"},
		{"same-host referer, no ref", "/login", "http://example.com/", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://example.com"+tc.target, nil)
			if tc.referer != "" {
				r.Header.Set("Referer", tc.referer)
			}
			if got := LandingReferrer(r); got != tc.want {
				t.Errorf("LandingReferrer = %q, want %q", got, tc.want)
			}
		})
	}
}

// Campaign tags win over the referring domain; the referring domain is the
// fallback for an untagged visit from another site.
func TestLandingAttribution(t *testing.T) {
	cases := []struct {
		name    string
		target  string
		referer string
		want    string
	}{
		{"own utm tags", "/?utm_source=linkedin&utm_medium=social", "https://www.linkedin.com/", "utm_medium=social&utm_source=linkedin"},
		{"same-host tagged referer", "/docs/start", "http://example.com/?utm_source=bsky", "utm_source=bsky"},
		{"untagged from another site", "/", "https://www.linkedin.com/", "ref=www.linkedin.com"},
		{"ref param passes through", "/login?ref=www.linkedin.com", "http://example.com/", "ref=www.linkedin.com"},
		{"direct visit", "/", "", ""},
		{"internal navigation", "/docs/start", "http://example.com/", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "http://example.com"+tc.target, nil)
			if tc.referer != "" {
				r.Header.Set("Referer", tc.referer)
			}
			if got := LandingAttribution(r); got != tc.want {
				t.Errorf("LandingAttribution = %q, want %q", got, tc.want)
			}
		})
	}
}
