package markdown

import (
	"math"
	"strings"
	"testing"
)

// The first image keeps the browser's loading defaults; every later one
// loads lazily and decodes async, unless its author said otherwise.
func TestRenderRepositoryImageLoading(t *testing.T) {
	htmlCache.Purge()
	src := "![banner](banner.svg)\n\n![a](a.png)\n\n<picture><source media=\"(prefers-color-scheme: dark)\" srcset=\"b-dark.svg\"><img src=\"b.svg\" alt=\"b\"></picture>\n\n<img src=\"c.png\" loading=\"eager\" decoding=\"sync\">\n"
	out, err := RenderRepository("loading", src, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<img src="banner.svg" alt="banner"/>`,
		`<img src="a.png" alt="a" loading="lazy" decoding="async"/>`,
		`<img src="b.svg" alt="b" loading="lazy" decoding="async"/>`,
		`<img src="c.png" loading="eager" decoding="sync"/>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestRenderRepositorySizesFirstImage(t *testing.T) {
	cases := []struct {
		name, src string
		size      ImageSize
		want      string
	}{
		{
			name: "natural size",
			src:  `<img src="logo.png" alt="logo">`,
			size: ImageSize{Width: 640, Height: 320, Natural: true},
			want: `<img src="logo.png" alt="logo" width="640" height="320"/>`,
		},
		{
			name: "author width keeps it and reserves the height by ratio",
			src:  `<img src="banner.svg" width="100%">`,
			size: ImageSize{Width: 1200, Height: 300},
			want: `<img src="banner.svg" width="100%" style="aspect-ratio: auto 1200 / 300;"/>`,
		},
		{
			name: "ratio joins the author's style",
			src:  `<img src="banner.svg" width="60%" style="max-width: 300px">`,
			size: ImageSize{Width: 2.5, Height: 1},
			want: `<img src="banner.svg" width="60%" style="max-width: 300px; aspect-ratio: auto 2.5 / 1;"/>`,
		},
		{
			name: "a ratio alone sizes nothing without a width",
			src:  `<img src="diagram.svg">`,
			size: ImageSize{Width: 4, Height: 3},
			want: `<img src="diagram.svg"/>`,
		},
		{
			name: "author height wins",
			src:  `<img src="logo.png" height="40">`,
			size: ImageSize{Width: 640, Height: 320, Natural: true},
			want: `<img src="logo.png" height="40"/>`,
		},
		{
			name: "author aspect-ratio is dropped",
			src:  `<img src="x.png" style="aspect-ratio: 1 / 9">`,
			want: `<img src="x.png"/>`,
		},
		{
			name: "a themed picture's img keeps no natural size",
			src:  `<picture><source media="(prefers-color-scheme: dark)" srcset="d.svg"><img src="l.svg" alt="x"></picture>`,
			size: ImageSize{Width: 400, Height: 100, Natural: true},
			want: `<img src="l.svg" alt="x"/>`,
		},
		{
			name: "a themed picture's author width still gets the ratio",
			src:  `<picture><source media="(prefers-color-scheme: dark)" srcset="d.svg"><img src="l.svg" width="100%"></picture>`,
			size: ImageSize{Width: 1200, Height: 300},
			want: `<img src="l.svg" width="100%" style="aspect-ratio: auto 1200 / 300;"/>`,
		},
		{
			name: "NaN side sizes nothing",
			src:  `<img src="logo.png" alt="logo">`,
			size: ImageSize{Width: 1, Height: math.NaN(), Natural: true},
			want: `<img src="logo.png" alt="logo"/>`,
		},
		{
			name: "infinite side sizes nothing",
			src:  `<img src="logo.png" alt="logo">`,
			size: ImageSize{Width: math.Inf(1), Height: 1, Natural: true},
			want: `<img src="logo.png" alt="logo"/>`,
		},
		{
			name: "absurd ratio keeps the author's style alone",
			src:  `<img src="banner.svg" width="100%" style="max-width: 300px">`,
			size: ImageSize{Width: 1e300, Height: 1},
			want: `<img src="banner.svg" width="100%" style="max-width: 300px;"/>`,
		},
		{
			name: "the side bound is inclusive",
			src:  `<img src="logo.png" alt="logo">`,
			size: ImageSize{Width: 1e5, Height: 1, Natural: true},
			want: `<img src="logo.png" alt="logo" width="100000" height="1"/>`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			htmlCache.Purge()
			var asked []string
			out, err := RenderRepository("size", tc.src+"\n\n![second](second.png)\n", RepositoryOptions{
				ImageSize: func(src string) (ImageSize, bool) {
					asked = append(asked, src)
					return tc.size, tc.size.Width > 0
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out)
			}
			// Only the first image is ever sized (and not even it when its
			// author fixed the height).
			if len(asked) > 1 || len(asked) == 1 && strings.Contains(asked[0], "second") {
				t.Errorf("sized %v, want at most the first image", asked)
			}
		})
	}
}

func TestThemePictureSources(t *testing.T) {
	cases := []struct {
		media, theme, want string
	}{
		{"(prefers-color-scheme: dark)", "dark", `media="all" data-gs-media="(prefers-color-scheme: dark)"`},
		{"(prefers-color-scheme: dark)", "light", `media="not all" data-gs-media="(prefers-color-scheme: dark)"`},
		{"(prefers-color-scheme:LIGHT)", "light", `media="all" data-gs-media="(prefers-color-scheme:LIGHT)"`},
		{"(min-width: 600px) and (prefers-color-scheme: dark)", "dark", `media="(min-width: 600px)" data-gs-media="(min-width: 600px) and (prefers-color-scheme: dark)"`},
		{"screen and (prefers-color-scheme: light)", "dark", `media="not all" data-gs-media="screen and (prefers-color-scheme: light)"`},
		// What theme.js leaves alone, this does too.
		{"(prefers-color-scheme: dark), print", "dark", `media="(prefers-color-scheme: dark), print" srcset`},
		{"not (prefers-color-scheme: dark)", "dark", `media="not (prefers-color-scheme: dark)" srcset`},
		{"(min-width: 600px) or (prefers-color-scheme: dark)", "dark", `media="(min-width: 600px) or (prefers-color-scheme: dark)" srcset`},
		{"(min-width: 600px)", "dark", `media="(min-width: 600px)" srcset`},
	}
	for _, tc := range cases {
		in := `<picture><source media="` + tc.media + `" srcset="x.svg"/><img src="y.svg"/></picture>`
		got := ThemePictureSources(in, tc.theme)
		if !strings.Contains(got, `<source `+tc.want) {
			t.Errorf("%q in %s theme:\n got %s\nwant <source %s", tc.media, tc.theme, got, tc.want)
		}
		if strings.Count(got, "data-gs-media") > 1 {
			t.Errorf("%q: data-gs-media written twice: %s", tc.media, got)
		}
	}
}

// The whole path: a README's picture renders through the sanitizer, then
// answers for the theme without touching its other attributes.
func TestRenderRepositoryPictureForTheme(t *testing.T) {
	htmlCache.Purge()
	src := `<picture><source media="(prefers-color-scheme: dark)" srcset="d.svg"><img src="l.svg" alt="x"></picture>`
	out, err := RenderRepository("pic", src, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	light := ThemePictureSources(out, "light")
	if want := `<source media="not all" data-gs-media="(prefers-color-scheme: dark)" srcset="d.svg"/>`; !strings.Contains(light, want) {
		t.Errorf("light theme lacks %q:\n%s", want, light)
	}
	dark := ThemePictureSources(out, "dark")
	if want := `<source media="all" data-gs-media="(prefers-color-scheme: dark)" srcset="d.svg"/>`; !strings.Contains(dark, want) {
		t.Errorf("dark theme lacks %q:\n%s", want, dark)
	}
	if plain := "<p>no pictures</p>"; ThemePictureSources(plain, "light") != plain {
		t.Error("markdown without themed pictures changed")
	}
}
