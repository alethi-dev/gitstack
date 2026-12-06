package markdown

import (
	"fmt"
	"strings"
	"testing"
)

// SiteSlug must match the React renderer's slugify exactly: deep links,
// search hits and outside links point at the ids it makes.
func TestSiteSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Getting started":           "getting-started",
		"gs review rebase":          "gs-review-rebase",
		".gitstack/policy.toml":     "gitstackpolicytoml",
		"  Spaces   and -- dashes ": "spaces-and-dashes",
		"What's new? (2026)":        "whats-new-2026",
		"Café ünïcode":              "caf-ncode",
		"-leading and trailing-":    "leading-and-trailing",
	} {
		if got := SiteSlug(in); got != want {
			t.Errorf("SiteSlug(%q) = %q; want %q", in, got, want)
		}
	}
}

func TestRenderSite_HeadingIDs(t *testing.T) {
	out, err := RenderSite("# Title\n\n## Use `gs sync`\n\n### Use *gs sync*\n\n## Use gs sync\n\n#### Deep\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<h1>Title</h1>`,
		`<h2 id="use-gs-sync">Use <code>gs sync</code><a class="site-heading-anchor" href="#use-gs-sync" aria-label="Copy link to &#34;Use gs sync&#34;" data-site-heading-anchor="">#</a></h2>`,
		`<h3 id="use-gs-sync-2">`,
		`<h2 id="use-gs-sync-3">`,
		`<h4>Deep</h4>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Documents rendered onto one page share their ids: a heading repeated in a
// later document, or named like an id the page sets itself, gets a suffix.
func TestRenderSiteWith_SharedIDs(t *testing.T) {
	ids := NewSiteIDs("stack-bases", "gs-0.7.0")
	first, err := RenderSiteWith("## Retargeting\n\n## Stack bases\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	second, err := RenderSiteWith("## Retargeting\n\n### gs 0.7.0\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	for out, wants := range map[string][]string{
		first:  {`<h2 id="retargeting">`, `<h2 id="stack-bases-2">`},
		second: {`<h2 id="retargeting-2">`, `<h3 id="gs-070">`},
	} {
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	}
}

func TestRenderSite_CodeFrames(t *testing.T) {
	out, err := RenderSite("```bash\ngs push\n```\n\n```\nplain <text>\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div class="site-code" data-minimap="code"><div class="site-code-head"><span class="site-code-lang">bash</span><button type="button" class="site-code-copy" data-site-copy=""`,
		`<div class="site-code-body"><pre class="chroma"><code>`,
		// No language: a plain frame, no header or copy button.
		`<div class="site-code" data-minimap="code"><div class="site-code-body"><pre><code>plain &lt;text&gt;</code></pre></div></div>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// External links open in a new tab; site links stay in place. Raw HTML is
// dropped, as react-markdown did.
func TestRenderSite_LinksAndRawHTML(t *testing.T) {
	out, err := RenderSite("[out](https://alethi.dev) [docs](/docs/reviews#gs-sync) [blog](/blog) [log](/changelog#x) [like](httpish) [doc2](/docsy) <b>bold</b>\n\n<script>x()</script>\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<a href="https://alethi.dev" target="_blank" rel="noopener noreferrer">out</a>`,
		`<a href="/docs/reviews#gs-sync">docs</a>`,
		`<a href="/blog">blog</a>`,
		`<a href="/changelog#x">log</a>`,
		`<a href="httpish">like</a>`,
		`<a href="/docsy">doc2</a>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"<b>", "<script"} {
		if strings.Contains(out, bad) {
			t.Errorf("raw HTML %q survived:\n%s", bad, out)
		}
	}
}

// RenderSiteDoc lists the h2 and h3 headings with their ids, source text
// (markers stripped) and source lines, for a page's contents and search.
func TestRenderSiteDoc_Headings(t *testing.T) {
	doc, err := RenderSiteDoc("# Title\n\n## Use `gs sync`\n\ntext\n\n### *Deep* dive\n\n#### Skipped\n\n## Use gs sync\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []SiteHeading{
		{Level: 2, ID: "use-gs-sync", Text: "Use gs sync", Line: 3},
		{Level: 3, ID: "deep-dive", Text: "Deep dive", Line: 7},
		{Level: 2, ID: "use-gs-sync-2", Text: "Use gs sync", Line: 11},
	}
	if len(doc.Headings) != len(want) {
		t.Fatalf("headings = %+v", doc.Headings)
	}
	for i, h := range doc.Headings {
		if h != want[i] {
			t.Errorf("heading %d = %+v; want %+v", i, h, want[i])
		}
	}
}

// Callouts: the marker paragraph sets the kind (with the React site's
// aliases) and title and is dropped; [!details] collapses; a plain
// blockquote stays one.
func TestRenderSite_Callouts(t *testing.T) {
	out, err := RenderSite("> [!warning] Mind the gap\n>\n> Body **here**.\n\n> [!NOTE]\n>\n> Untitled.\n\n> [!details] More\n>\n> Hidden.\n\n> Just a quote.\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div class="site-callout site-callout-warn" data-minimap="callout"><div class="site-callout-head"><span class="site-callout-icon" aria-hidden="true">⚠</span><span class="site-callout-title">Mind the gap</span></div><div class="site-callout-body">`,
		`<p>Body <strong>here</strong>.</p>`,
		`<span class="site-callout-title">info</span>`,
		`<details class="site-details" data-minimap="details"><summary>`,
		`<span>More</span></summary><div class="site-details-body">`,
		`<blockquote>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "[!") {
		t.Errorf("callout marker survived:\n%s", out)
	}
}

// A table renders as the table plus one card per row with header labels.
func TestRenderSite_Table(t *testing.T) {
	out, err := RenderSite("| Command | What |\n|---|---|\n| `gs stack` | show **it** |\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div class="site-table"><div class="site-table-wide" data-minimap="table"><table>`,
		`<div class="site-table-cards" data-minimap="table"><div class="site-table-card"><div class="site-table-cell"><div class="site-table-label">Command</div><div class="site-table-value"><code>gs stack</code></div></div><div class="site-table-cell"><div class="site-table-label">What</div><div class="site-table-value">show <strong>it</strong></div></div></div></div></div>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// A table inside a list item takes its frame in the item, in its place,
// with the item's text around it kept in order.
func TestRenderSite_TableInListItem(t *testing.T) {
	out, err := RenderSite("1. Add a builder:\n\n   | Kind | Fields |\n   |---|---|\n   | Webhook | URL |\n\n   Then save.\n2. Next.\n")
	if err != nil {
		t.Fatal(err)
	}
	out = strings.ReplaceAll(out, "\n", "")
	want := `<li><p>Add a builder:</p>` +
		`<div class="site-table"><div class="site-table-wide" data-minimap="table"><table>`
	if !strings.Contains(out, want) {
		t.Fatalf("missing %q in:\n%s", want, out)
	}
	for _, want := range []string{
		`<div class="site-table-label">Kind</div><div class="site-table-value">Webhook</div>`,
		`</div></div><p>Then save.</p></li>`,
		`<li><p>Next.</p></li>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "<table>") != 1 {
		t.Errorf("want one table in:\n%s", out)
	}
}

func TestRenderSite_Images(t *testing.T) {
	out, err := RenderSite("![A map](/og/x.png)\n")
	if err != nil {
		t.Fatal(err)
	}
	if want := `<img src="/og/x.png" alt="A map" loading="lazy" data-minimap="image"/>`; !strings.Contains(out, want) {
		t.Errorf("missing %q in:\n%s", want, out)
	}
}

// A themed diagram renders both of its exports in one frame, which the
// minimap draws as one image; other images are untouched.
func TestRenderSite_ThemedImages(t *testing.T) {
	out, err := RenderSite("![A store](/assets/blog/x/store.260f85a7.svg#themed \"Store\")\n\n![Plain](/assets/x.svg)\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<p><span class="site-themed" data-minimap="image">` +
			`<img class="site-themed-dark" src="/assets/blog/x/store.260f85a7-dark.svg" alt="A store" title="Store" loading="lazy"/>` +
			`<img class="site-themed-light" src="/assets/blog/x/store.260f85a7-light.svg" alt="A store" title="Store" loading="lazy"/>` +
			`</span></p>`,
		`<img src="/assets/x.svg" alt="Plain" loading="lazy" data-minimap="image"/>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "#themed") {
		t.Errorf("#themed leaked into:\n%s", out)
	}
}

// A themed diagram with narrow exports (#themed-narrow) wraps each theme's
// image in a picture whose source swaps in the narrow export on phones.
func TestRenderSite_ThemedNarrowImages(t *testing.T) {
	out, err := RenderSite("![A stack](/assets/blog/x/rebase.28fa9ee1.svg#themed-narrow \"Stack\")\n")
	if err != nil {
		t.Fatal(err)
	}
	want := `<p><span class="site-themed" data-minimap="image">` +
		`<picture class="site-themed-dark">` +
		`<source media="(max-width: 560px)" srcset="/assets/blog/x/rebase.28fa9ee1-dark-narrow.svg"/>` +
		`<img src="/assets/blog/x/rebase.28fa9ee1-dark.svg" alt="A stack" title="Stack" loading="lazy"/>` +
		`</picture>` +
		`<picture class="site-themed-light">` +
		`<source media="(max-width: 560px)" srcset="/assets/blog/x/rebase.28fa9ee1-light-narrow.svg"/>` +
		`<img src="/assets/blog/x/rebase.28fa9ee1-light.svg" alt="A stack" title="Stack" loading="lazy"/>` +
		`</picture>` +
		`</span></p>`
	if !strings.Contains(out, want) {
		t.Errorf("missing %q in:\n%s", want, out)
	}
	if strings.Contains(out, "#themed") {
		t.Errorf("#themed leaked into:\n%s", out)
	}
}

// An image whose src is a video renders as a muted, looping, inline video
// labeled by its alt text, with its play / pause button, and no autoplay
// (site-docs.js decides when it plays). Other images stay images.
func TestRenderSite_Videos(t *testing.T) {
	out, err := RenderSite("![Clicking a review](/assets/blog/x/round-trip.c084693b.mp4)\n\n" +
		"![Live](/assets/x/live.WEBM?v=2 \"Two browsers\")\n\n![Still](/assets/x/still.png)\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<p><span class="site-video" data-site-video="" data-minimap="image">` +
			`<video src="/assets/blog/x/round-trip.c084693b.mp4" muted="" loop="" playsinline="" preload="metadata" aria-label="Clicking a review"></video>` +
			`<button type="button" class="site-video-toggle" aria-label="Play animation" data-site-video-toggle="">`,
		`<video src="/assets/x/live.WEBM?v=2" muted="" loop="" playsinline="" preload="metadata" aria-label="Live" title="Two browsers"></video>`,
		`<img src="/assets/x/still.png" alt="Still" loading="lazy" data-minimap="image"/>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "<video"); n != 2 {
		t.Errorf("%d videos; want 2 in:\n%s", n, out)
	}
	if strings.Contains(out, "autoplay") {
		t.Errorf("video autoplays:\n%s", out)
	}
}

// Shell arguments and JSON keys get the classes the site colors them by.
func TestRenderSite_CodeTokens(t *testing.T) {
	out, err := RenderSite("```bash\ngs review create c1 \\\n  -t \"x\" | cat\nls -la\n```\n\n```json\n{\"a\": \"b\"}\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<span class="ts-function">gs</span> <span class="site-sh-arg">review</span> <span class="site-sh-arg">create</span> <span class="site-sh-arg">c1</span>`,
		// The continued line still belongs to the command; the pipe ends it.
		`  <span class="site-sh-arg">-t</span> <span class="ts-string">&#34;x&#34;</span> <span class="ts-operator">|</span> <span class="ts-function">cat</span>`,
		`<span class="ts-function">ls</span> <span class="site-sh-arg">-la</span>`,
		`{<span class="site-json-key">&#34;a&#34;</span>: <span class="ts-string">&#34;b&#34;</span>}`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// A line list after the fence's language wraps every line and marks the
// listed ones; the code's text stays what the fence holds.
func TestRenderSite_MarkedLines(t *testing.T) {
	out, err := RenderSite("```go {1,3-4}\npackage a\n\nfunc F() {\n}\nvar x = 1\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div class="site-code site-code-marks" data-minimap="code">`,
		`<span class="site-code-lang">go</span>`,
		`<code><span class="site-code-line site-code-line-marked"><span class="ts-keyword">package</span> <span class="ts-variable">a</span></span>` + "\n" +
			`<span class="site-code-line"></span>` + "\n" +
			`<span class="site-code-line site-code-line-marked"><span class="ts-keyword">func</span> <span class="ts-function">F</span>() {</span>` + "\n" +
			`<span class="site-code-line site-code-line-marked">}</span>` + "\n" +
			`<span class="site-code-line"><span class="ts-keyword">var</span>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "data-mark-lines") {
		t.Errorf("data-mark-lines leaked into:\n%s", out)
	}
}

// Marks work on every highlighter's output: chroma's per-line wrappers are
// split and copied onto their line, and a fence with no language keeps its
// plain frame.
func TestRenderSite_MarkedLinesOtherHighlighters(t *testing.T) {
	for _, tc := range []struct{ name, src, want string }{
		{"chroma", "```toml {2}\na = 1\nb = 2\n```\n", `<span class="site-code-line site-code-line-marked"><span class="line">`},
		{"templ", "```templ {2}\ntempl A() {\n\t<p>hi</p>\n}\n```\n", "<span class=\"site-code-line site-code-line-marked\">\t&lt;<span class=\"ts-tag\">p</span>&gt;hi&lt;/<span class=\"ts-tag\">p</span>&gt;</span>"},
		{"no language", "``` {1}\nplain\nmore\n```\n", `<pre><code><span class="site-code-line site-code-line-marked">plain</span>` + "\n" + `<span class="site-code-line">more</span></code></pre>`},
	} {
		out, err := RenderSite(tc.src)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: missing %q in:\n%s", tc.name, tc.want, out)
		}
		if !strings.Contains(out, "site-code-marks") {
			t.Errorf("%s: frame not tagged site-code-marks:\n%s", tc.name, out)
		}
	}
}

// The docs' policy.star examples use starlark fences: highlighted, with
// the language chip and a marked line.
func TestRenderSite_StarlarkFence(t *testing.T) {
	out, err := RenderSite("```starlark {2}\ndef review(r):\n    return [lgtms(1)]\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div class="site-code site-code-marks" data-minimap="code">`,
		`<span class="site-code-lang">starlark</span>`,
		`<span class="site-code-line"><span class="ts-keyword">def</span> <span class="ts-function">review</span>`,
		`<span class="site-code-line site-code-line-marked">    <span class="ts-keyword">return</span>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestParseMarkedLines(t *testing.T) {
	marked := parseMarkedLines("2, 5-7,x,9-8")
	var got []int
	for line := 1; line <= 10; line++ {
		if marked(line) {
			got = append(got, line)
		}
	}
	if fmt.Sprint(got) != "[2 5 6 7]" {
		t.Errorf("marked lines = %v; want [2 5 6 7]", got)
	}
	if parseMarkedLines("x, 0") != nil {
		t.Error("a list with no line should mark nothing")
	}
}

// A fence without a line list renders as before: no line wrappers.
func TestRenderSite_NoMarkedLines(t *testing.T) {
	out, err := RenderSite("```go\nvar x = 1\n```\n\n```go {}\nvar y = 2\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "site-code-line") || strings.Contains(out, "site-code-marks") {
		t.Errorf("unexpected line wrappers in:\n%s", out)
	}
}
