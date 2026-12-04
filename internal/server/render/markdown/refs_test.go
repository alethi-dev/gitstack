package markdown

import (
	"strings"
	"testing"
)

func TestLinkRefs(t *testing.T) {
	resolve := func(word string) (RefLink, bool) {
		switch word {
		case "I12", "#4", "ENG-12", "gh#7":
			return RefLink{Href: "/acme/web/issues/" + strings.TrimPrefix(word, "#")}, true
		case "R24":
			return RefLink{Href: "/acme/web/reviews/R24", Title: "auth: login UI"}, true
		case "@robin":
			return RefLink{Href: "/robin"}, true
		}
		return RefLink{}, false
	}
	render := func(md string) string {
		out, err := RenderPreview(md)
		if err != nil {
			t.Fatal(err)
		}
		return LinkRefs(out, resolve)
	}
	cases := []struct {
		name, md   string
		want, none []string
	}{
		{name: "issue and review", md: "Same as I12, fixed in R24.",
			want: []string{`<a href="/acme/web/issues/I12" class="gs-ref">I12</a>,`, `<a href="/acme/web/reviews/R24" class="gs-ref" title="auth: login UI">R24</a>.`}},
		{name: "github and aliases", md: "See #4 and ENG-12 and gh#7",
			want: []string{`>#4</a>`, `>ENG-12</a>`, `>gh#7</a>`}},
		{name: "person", md: "thanks @robin!", want: []string{`<a href="/robin" class="gs-ref">@robin</a>!`}},
		{name: "unknown words stay text", md: "I13 and R99 and @nobody", none: []string{"<a"}},
		{name: "code span", md: "`I12` and I12", want: []string{"<code>I12</code>", `>I12</a>`}},
		{name: "code block", md: "```\nR24 I12\n```", none: []string{"<a"}},
		{name: "existing link", md: "[I12](https://example.com/x)", none: []string{"gs-ref"}},
		{name: "glued", md: "mail bob@robin, path a/R24, url x#4, foo-I12", none: []string{"gs-ref"}},
		{name: "heading and list", md: "# Fix R24\n\n- I12", want: []string{`>R24</a>`, `>I12</a>`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := render(tc.md)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("missing %q in %s", w, got)
				}
			}
			for _, n := range tc.none {
				if strings.Contains(got, n) {
					t.Errorf("unexpected %q in %s", n, got)
				}
			}
		})
	}
}

// Text with nothing to link comes back as it went in, byte for byte.
func TestLinkRefsUnchanged(t *testing.T) {
	in := "<p>no refs &amp; here, 5 &lt; 6</p>\n"
	if got := LinkRefs(in, func(string) (RefLink, bool) { return RefLink{}, false }); got != in {
		t.Fatalf("got %q", got)
	}
}
