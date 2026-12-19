package server

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/ui/theme"
)

func TestImageSize(t *testing.T) {
	t.Parallel()
	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 40, 10))); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, path string
		head       []byte
		want       markdown.ImageSize
		ok         bool
	}{
		{"png", "a.png", pngBuf.Bytes(), markdown.ImageSize{Width: 40, Height: 10, Natural: true}, true},
		{"svg size", "a.svg", []byte(`<?xml version="1.0"?><!-- logo --><svg xmlns="http://www.w3.org/2000/svg" width="120px" height="30" viewBox="0 0 1 1">`), markdown.ImageSize{Width: 120, Height: 30, Natural: true}, true},
		{"svg viewBox", "a.svg", []byte(`<svg viewBox="0 0 1200,300" width="100%">`), markdown.ImageSize{Width: 1200, Height: 300}, true},
		{"svg in em", "a.svg", []byte(`<svg width="10em" height="2em">`), markdown.ImageSize{}, false},
		{"not svg", "a.svg", []byte(`<html><svg viewBox="0 0 1 1">`), markdown.ImageSize{}, false},
		{"truncated png", "a.png", pngBuf.Bytes()[:10], markdown.ImageSize{}, false},
	}
	for _, tc := range cases {
		got, ok := imageSize(tc.path, tc.head)
		if ok != tc.ok || got != tc.want {
			t.Errorf("%s: imageSize = %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// A README renders for the viewer's theme, its first image sized from the
// file at the tree's commit and the rest left to load lazily.
func TestRepositoryMarkdownImagesAtCommit(t *testing.T) {
	t.Parallel()
	bare := seedCodeBrowseFixture(t)
	pushFiles(t, bare, map[string]string{
		"docs/banner.svg": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1200 300"></svg>`,
		"docs/README.md": `<img src="banner.svg" width="100%">

<picture><source media="(prefers-color-scheme: dark)" srcset="d.svg"><img src="l.svg" alt="diagram"></picture>
`,
	})
	ct, err := openFixtureTree(t, bare, "main")
	if err != nil {
		t.Fatal(err)
	}
	body, blob, _, err := ct.readBlob(context.Background(), "docs/README.md")
	if err != nil {
		t.Fatal(err)
	}
	ctx := theme.WithTheme(context.Background(), theme.Light)
	out, err := renderRepositoryMarkdownHTML(ctx, ct, "testns", "fixture", "docs/README.md", blob, string(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`width="100%" style="aspect-ratio: auto 1200 / 300;"`,
		`<source media="not all" data-gs-media="(prefers-color-scheme: dark)"`,
		`alt="diagram" loading="lazy" decoding="async"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	dark, err := renderRepositoryMarkdownHTML(theme.WithTheme(context.Background(), theme.Dark), ct, "testns", "fixture", "docs/README.md", blob, string(body))
	if err != nil {
		t.Fatal(err)
	}
	if want := `<source media="all" data-gs-media="(prefers-color-scheme: dark)"`; !strings.Contains(dark, want) {
		t.Errorf("dark theme lacks %q:\n%s", want, dark)
	}
}
