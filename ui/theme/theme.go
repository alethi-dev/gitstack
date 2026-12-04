// Package theme resolves the UI color theme (dark or light) from the
// gs_theme cookie, and the palette (default or vivid) from the gs_palette
// cookie, and carries both through the request context, so server-rendered
// pages can stamp <html data-theme="…" data-palette="…"> on first paint and
// avoid a flash of the wrong colors.
package theme

import (
	"context"
	"net/http"
)

// CookieName is the cookie the browser writes when the user toggles the
// theme (see ui/static/shell.js). It is non-HttpOnly by design: the
// browser sets it client-side; the server only ever reads it.
const CookieName = "gs_theme"

// Theme values. Dark is the default for an absent or unrecognized cookie.
const (
	Dark  = "dark"
	Light = "light"
)

// PaletteCookieName is the cookie the browser writes when the user picks a
// palette. Like gs_theme it is non-HttpOnly: set client-side, read here.
const PaletteCookieName = "gs_palette"

// Palette values, an axis independent of the dark/light theme. Default is
// used for an absent or unrecognized cookie.
const (
	Default = "default"
	Vivid   = "vivid"
)

type ctxKey struct{}

type paletteCtxKey struct{}

// Middleware reads the gs_theme and gs_palette cookies and stores both in the
// request context. WithTheme and WithPalette do the normalizing (defaulting
// to Dark and Default).
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := WithTheme(r.Context(), cookieValue(r, CookieName))
		ctx = WithPalette(ctx, cookieValue(r, PaletteCookieName))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// cookieValue is the named cookie's raw value, "" when absent; WithTheme and
// WithPalette normalize it.
func cookieValue(r *http.Request, name string) string {
	if c, err := r.Cookie(name); err == nil {
		return c.Value
	}
	return ""
}

// WithTheme returns a context carrying the given theme value, normalized:
// anything but Light is Dark. Middleware passes the cookie through it; tests
// and non-HTTP rendering paths call it directly.
func WithTheme(ctx context.Context, v string) context.Context {
	if v != Light {
		v = Dark
	}
	return context.WithValue(ctx, ctxKey{}, v)
}

// FromContext returns the theme stored by Middleware, or Dark if Middleware
// did not run on this request.
func FromContext(ctx context.Context) string {
	if v, ok := ctx.Value(ctxKey{}).(string); ok {
		return v
	}
	return Dark
}

// WithPalette returns a context carrying the given palette, normalized:
// anything but Vivid is Default. Middleware passes the cookie through it;
// tests and non-HTTP rendering paths call it directly.
func WithPalette(ctx context.Context, v string) context.Context {
	if v != Vivid {
		v = Default
	}
	return context.WithValue(ctx, paletteCtxKey{}, v)
}

// PaletteFromContext returns the palette stored by Middleware, or Default if
// Middleware did not run on this request.
func PaletteFromContext(ctx context.Context) string {
	if v, ok := ctx.Value(paletteCtxKey{}).(string); ok {
		return v
	}
	return Default
}
