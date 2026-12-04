package theme

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFromContext_DefaultsDarkWithoutMiddleware(t *testing.T) {
	if got := FromContext(context.Background()); got != Dark {
		t.Fatalf("FromContext(empty) = %q, want %q", got, Dark)
	}
}

func themeAfter(t *testing.T, cookie *http.Cookie) string {
	t.Helper()
	var got string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = FromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

func TestMiddleware(t *testing.T) {
	cases := []struct {
		name   string
		cookie *http.Cookie
		want   string
	}{
		{"absent", nil, Dark},
		{"light", &http.Cookie{Name: CookieName, Value: "light"}, Light},
		{"dark", &http.Cookie{Name: CookieName, Value: "dark"}, Dark},
		{"malformed", &http.Cookie{Name: CookieName, Value: "purple"}, Dark},
		{"empty value", &http.Cookie{Name: CookieName, Value: ""}, Dark},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := themeAfter(t, tc.cookie); got != tc.want {
				t.Fatalf("theme = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPaletteFromContext_DefaultsWithoutMiddleware(t *testing.T) {
	if got := PaletteFromContext(context.Background()); got != Default {
		t.Fatalf("PaletteFromContext(empty) = %q, want %q", got, Default)
	}
}

func paletteAfter(t *testing.T, cookies ...*http.Cookie) string {
	t.Helper()
	var got string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = PaletteFromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	h.ServeHTTP(httptest.NewRecorder(), req)
	return got
}

func TestMiddlewarePalette(t *testing.T) {
	cases := []struct {
		name   string
		cookie *http.Cookie
		want   string
	}{
		{"absent", nil, Default},
		{"vivid", &http.Cookie{Name: PaletteCookieName, Value: "vivid"}, Vivid},
		{"default", &http.Cookie{Name: PaletteCookieName, Value: "default"}, Default},
		{"malformed", &http.Cookie{Name: PaletteCookieName, Value: "neon"}, Default},
		{"empty value", &http.Cookie{Name: PaletteCookieName, Value: ""}, Default},
		{"theme cookie only", &http.Cookie{Name: CookieName, Value: "vivid"}, Default},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cookies []*http.Cookie
			if tc.cookie != nil {
				cookies = append(cookies, tc.cookie)
			}
			if got := paletteAfter(t, cookies...); got != tc.want {
				t.Fatalf("palette = %q, want %q", got, tc.want)
			}
		})
	}
}

// The two axes resolve independently: a vivid palette keeps the theme the
// gs_theme cookie names.
func TestMiddlewareThemeAndPaletteIndependent(t *testing.T) {
	var theme, palette string
	h := Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		theme, palette = FromContext(r.Context()), PaletteFromContext(r.Context())
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: CookieName, Value: "light"})
	req.AddCookie(&http.Cookie{Name: PaletteCookieName, Value: "vivid"})
	h.ServeHTTP(httptest.NewRecorder(), req)
	if theme != Light || palette != Vivid {
		t.Fatalf("theme, palette = %q, %q; want %q, %q", theme, palette, Light, Vivid)
	}
}
