package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/ui/views"
)

func TestPageWrapperDisabledIsPassThrough(t *testing.T) {
	t.Parallel()
	s := &Server{opts: Options{Analytics: nil}} // disabled
	var had bool
	h := s.page(func(w http.ResponseWriter, r *http.Request) {
		_, had = views.AnalyticsInfoForTest(r.Context())
	})
	h(httptest.NewRecorder(), httptest.NewRequest("GET", "/dashboard", nil))
	if had {
		t.Error("ctx info set with analytics disabled")
	}
}

func TestPageWrapperEnabledStampsCtx(t *testing.T) {
	t.Parallel()
	s := &Server{opts: Options{Analytics: analytics.New("phc_x", "https://us.i.posthog.com")}}
	var got views.AnalyticsInfo
	var had bool
	h := s.page(func(w http.ResponseWriter, r *http.Request) {
		got, had = views.AnalyticsInfoForTest(r.Context())
	})
	h(httptest.NewRecorder(), httptest.NewRequest("GET", "/dashboard", nil))
	if !had {
		t.Fatal("ctx info not set with analytics enabled")
	}
	if got.Key != "phc_x" {
		t.Errorf("Key = %q, want phc_x", got.Key)
	}
	// Src comes from widgetSrc("analytics"); just assert it's a dist path.
	if got.Src == "" {
		t.Error("Src is empty")
	}
}

func TestAllowConnectAddsOrigin(t *testing.T) {
	t.Parallel()
	h := http.Header{}
	h.Set("Content-Security-Policy", "default-src 'self'; connect-src 'self'; object-src 'none'")
	allowConnect(h, views.AhrefsOrigin)
	want := "default-src 'self'; connect-src 'self' " + views.AhrefsOrigin + "; object-src 'none'"
	if got := h.Get("Content-Security-Policy"); got != want {
		t.Errorf("CSP = %q, want %q", got, want)
	}

	// No policy to amend: allowConnect must not invent one.
	empty := http.Header{}
	allowConnect(empty, views.AhrefsOrigin)
	if got := empty.Get("Content-Security-Policy"); got != "" {
		t.Errorf("CSP = %q on a response without one", got)
	}
}

// Anonymous site visitors are cookieless, which leaves PostHog no IP to
// geolocate, so the site page carries Cloudflare's country for them.
func TestSitePageStampsVisitorCountry(t *testing.T) {
	t.Parallel()
	s := &Server{opts: Options{Analytics: analytics.New("phc_x", "https://us.i.posthog.com")}}
	var got views.AnalyticsInfo
	h := s.sitePage(func(w http.ResponseWriter, r *http.Request) {
		got, _ = views.AnalyticsInfoForTest(r.Context())
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Cf-Ipcountry", "DE")
	h(httptest.NewRecorder(), req)
	if got.Country != "DE" {
		t.Errorf("Country = %q, want DE", got.Country)
	}
}
