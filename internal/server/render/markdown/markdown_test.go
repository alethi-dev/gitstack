package markdown

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/chroma/v2"
	"github.com/alethi-dev/gitstack/internal/syntax/treesitter"
)

func TestRenderBasic(t *testing.T) {
	htmlCache.Purge()
	out, err := Render("c1", "**hi**")
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(out, "<strong>hi</strong>") {
		t.Errorf("missing <strong>: %s", out)
	}
}

func TestRenderHardWraps(t *testing.T) {
	out, err := Render("c1", "line1\nline2")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<br") {
		t.Errorf("hard-wrap missing <br>: %s", out)
	}
}

func TestRenderGFMTable(t *testing.T) {
	src := "| a | b |\n|---|---|\n| 1 | 2 |\n"
	out, err := Render("c1", src)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<table>") || !strings.Contains(out, "<td>1</td>") {
		t.Errorf("table not rendered: %s", out)
	}
}

func TestRenderGFMStrikethrough(t *testing.T) {
	out, err := Render("c1", "~~gone~~")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<del>gone</del>") {
		t.Errorf("strikethrough missing: %s", out)
	}
}

func TestRenderGFMTaskList(t *testing.T) {
	out, err := Render("c1", "- [x] done\n- [ ] todo\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `type="checkbox"`) {
		t.Errorf("task-list checkbox missing: %s", out)
	}
}

func TestRenderStripsScriptTag(t *testing.T) {
	out, err := Render("c1", "before<script>alert(1)</script>after")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<script") {
		t.Errorf("script tag survived sanitization: %s", out)
	}
}

func TestRenderStripsRawHTML(t *testing.T) {
	out, err := Render("c1", "<iframe src=evil></iframe>")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<iframe") {
		t.Errorf("iframe rendered as raw HTML: %s", out)
	}
}

func TestRenderStripsImages(t *testing.T) {
	out, err := Render("c1", "![alt](http://example.com/x.png)")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<img") {
		t.Errorf("image element survived: %s", out)
	}
}

// The following tests pin the benign raw-HTML constructs that bot summaries
// (Greptile, Dependabot, CodeRabbit) and humans routinely embed in comments.
// Before the WithUnsafe + allowlist change, an HTML *block* like
// "<h3>…</h3>" was dropped entirely — heading text and all.

func TestRenderKeepsRawHTMLHeading(t *testing.T) {
	out, err := Render("c1", "<h3>Greptile Summary</h3>")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<h3>Greptile Summary</h3>") {
		t.Errorf("raw <h3> heading dropped: %q", out)
	}
}

func TestRenderKeepsDetailsSummary(t *testing.T) {
	out, err := Render("c1", "<details><summary>more</summary>body</details>")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<details>") || !strings.Contains(out, "<summary>more</summary>") {
		t.Errorf("collapsible dropped: %q", out)
	}
}

func TestRenderKeepsKbd(t *testing.T) {
	out, err := Render("c1", "Press <kbd>Ctrl</kbd>")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<kbd>Ctrl</kbd>") {
		t.Errorf("<kbd> dropped: %q", out)
	}
}

func TestRenderKeepsBlockAlign(t *testing.T) {
	out, err := Render("c1", `<div align="center">centered</div>`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `align="center"`) {
		t.Errorf("div align dropped: %q", out)
	}
}

func TestRenderKeepsOrderedListStart(t *testing.T) {
	out, err := Render("c1", "5. five\n6. six\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `start="5"`) {
		t.Errorf("ordered-list start offset dropped: %q", out)
	}
}

func TestRenderStillStripsDangerousRawHTML(t *testing.T) {
	// WithUnsafe must not weaken the sanitizer: scripts, iframes, event
	// handlers, and javascript: URLs stay stripped even when emitted raw.
	cases := []struct{ name, in, banned string }{
		{"script", `<script>alert(1)</script>`, "<script"},
		{"iframe", `<iframe src="evil"></iframe>`, "<iframe"},
		{"onerror", `<div onerror="alert(1)">x</div>`, "onerror"},
		{"js-url", `<a href="javascript:alert(1)">x</a>`, "javascript:"},
	}
	for _, c := range cases {
		out, err := Render("c1", c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if strings.Contains(out, c.banned) {
			t.Errorf("%s: dangerous content survived: %q", c.name, out)
		}
	}
}

// Repository files are often hard-wrapped at ~72 columns. Rendering each
// source newline as <br> pinned paragraphs to that width; a newline must
// reflow, while an explicit trailing backslash still breaks the line.
func TestRenderRepositorySoftBreaksReflow(t *testing.T) {
	htmlCache.Purge()
	out, err := RenderRepository("wrap", "line1\nline2\n\nkept\\\nbreak", RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "<p>line1\nline2</p>") {
		t.Errorf("soft break did not reflow: %s", out)
	}
	if !strings.Contains(out, "kept<br") {
		t.Errorf("explicit hard break lost: %s", out)
	}
}

// A table of contents like "[The mental model](#1-the-mental-model)" must
// land on its heading: headings carry GitHub's slugs under the user-content-
// prefix, and links into this file or another markdown file get the prefix.
func TestRenderRepositoryHeadingAnchors(t *testing.T) {
	htmlCache.Purge()
	body := "- [model](#1-the-mental-model)\n- [other](other.md#setup)\n- [line](main.go#L3)\n- [web](https://example.com/a.md#x)\n\n" +
		"## 1. The mental model\n\n## Café `gs push` & more\n\n## Notes\n\n## Notes\n"
	out, err := RenderRepository("anchors", body, RepositoryOptions{
		ResolveLink: func(raw string) string {
			if strings.HasPrefix(raw, "#") || strings.Contains(raw, "://") {
				return raw
			}
			return "/alice/site/blob/main/" + raw
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<h2 id="user-content-1-the-mental-model">`,
		`<h2 id="user-content-café-gs-push--more">`,
		`<h2 id="user-content-notes">`,
		`<h2 id="user-content-notes-1">`,
		`href="#user-content-1-the-mental-model"`,
		`href="/alice/site/blob/main/other.md#user-content-setup"`,
		`href="/alice/site/blob/main/main.go#L3"`,
		`href="https://example.com/a.md#x"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q: %s", want, out)
		}
	}
}

// Raw HTML in a README or comment may not set an id the page's own markup
// or scripts look up; only the user-content- heading anchors survive.
func TestRenderDropsUnprefixedIDs(t *testing.T) {
	htmlCache.Purge()
	src := `<div id="csrf-token">x</div><h2 id="main">Title</h2><p id="user-content-ok">y</p>`
	repo, err := RenderRepository("ids", src, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	comment, err := Render("c-ids", src)
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"repository": repo, "comment": comment} {
		if strings.Contains(out, `id="csrf-token"`) || strings.Contains(out, `id="main"`) {
			t.Errorf("%s: unprefixed id survived: %s", name, out)
		}
	}
	if !strings.Contains(repo, `<h2 id="user-content-title">`) {
		t.Errorf("repository heading anchor missing: %s", repo)
	}
}

func TestRenderRepositoryKeepsImagesAndRewritesRelativeURLs(t *testing.T) {
	htmlCache.Purge()
	out, err := RenderRepository("doc1", "[guide](docs/guide.md)\n\n![diagram](img/diagram.png)", RepositoryOptions{
		ResolveLink: func(raw string) string {
			if raw == "docs/guide.md" {
				return "/alice/site/blob/main/docs/guide.md"
			}
			return raw
		},
		ResolveImage: func(raw string) string {
			if raw == "img/diagram.png" {
				return "/api/v1/repos/alice/site/blob/main/img/diagram.png?raw=1"
			}
			return raw
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`href="/alice/site/blob/main/docs/guide.md"`,
		`<img`,
		`src="/api/v1/repos/alice/site/blob/main/img/diagram.png?raw=1"`,
		`alt="diagram"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("repository markdown missing %q: %s", want, out)
		}
	}
}

// A task list's <input> checkbox once made the HTML post-processing bail
// out, so a document with one task item kept its relative links unrewritten
// and its fenced code unhighlighted, in comments and repository files alike.
func TestTaskListKeepsLinkRewriteAndHighlighting(t *testing.T) {
	htmlCache.Purge()
	body := "[guide](docs/guide.md)\n\n- [x] done\n- [ ] not yet\n\n```go\nfunc main() {}\n```\n"
	out, err := RenderRepository("tasks", body, RepositoryOptions{
		ResolveLink: func(raw string) string { return "/alice/site/blob/main/" + raw },
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`href="/alice/site/blob/main/docs/guide.md"`, `type="checkbox"`, `<span class="`} {
		if !strings.Contains(out, want) {
			t.Errorf("repository markdown missing %q: %s", want, out)
		}
	}
	comment, err := Render("c-tasks", "- [x] done\n\n```go\nfunc main() {}\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(comment, `<span class="`) {
		t.Errorf("comment code not highlighted beside a task list: %s", comment)
	}
}

func TestRenderRepositoryStillEscapesRawHTML(t *testing.T) {
	out, err := RenderRepository("doc1", "<script>alert(1)</script>", RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<script") {
		t.Errorf("script tag survived repository rendering: %s", out)
	}
}

func TestRenderRepositoryHighlightsFencedCode(t *testing.T) {
	// README fenced code is highlighted the same way comment fenced code is:
	// bundled languages via tree-sitter, others via Chroma. No line gutter.
	out, err := RenderRepository("doc1", "```go\nfunc Add(a int) int { return a }\n```\n", RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ts-function") || !strings.Contains(out, "ts-type") {
		t.Errorf("README fenced Go code not tree-sitter highlighted: %s", out)
	}
	if strings.Contains(out, `class="lntable"`) {
		t.Errorf("README fenced code should not have a line-number gutter: %s", out)
	}
}

func TestRenderRepositoryKeepsSafeBasicHTML(t *testing.T) {
	htmlCache.Purge()
	src := `<div align="center" style="text-align: center;">
  <img src="gopher-batman.png" alt="Description" style="width: 50%; max-width: 300px;">
</div>

<p align="center"><a href="https://pkg.go.dev/github.com/Permify/policy-enforcer?tab=doc"
target="_blank"></a><img src="https://img.shields.io/badge/Go-1.22+-00ADD8?style=for-the-badge&logo=go" alt="go version" />&nbsp;&nbsp;<img src="https://img.shields.io/github/license/grindlemire/gothem-stack?style=for-the-badge" alt="license" />`
	out, err := RenderRepository("doc1", src, RepositoryOptions{
		ResolveImage: func(raw string) string {
			if raw == "gopher-batman.png" {
				return "/api/v1/repos/alice/site/blob/main/gopher-batman.png?raw=1"
			}
			return raw
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<div align="center" style="text-align: center;">`,
		`src="/api/v1/repos/alice/site/blob/main/gopher-batman.png?raw=1"`,
		`style="width: 50%; max-width: 300px;"`,
		`<p align="center">`,
		`href="https://pkg.go.dev/github.com/Permify/policy-enforcer?tab=doc"`,
		`target="_blank"`,
		`src="https://img.shields.io/badge/Go-1.22+-00ADD8?style=for-the-badge&amp;logo=go"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("repository html missing %q: %s", want, out)
		}
	}
}

func TestRenderRepositoryKeepsSafePictureHTML(t *testing.T) {
	htmlCache.Purge()
	src := `<p align="center">
  <picture>
    <source media="(prefers-color-scheme: light)" srcset="docs/public/go-tui-logo-light-bg.svg">
    <source media="(prefers-color-scheme: dark)" srcset="docs/public/go-tui-logo.svg">
    <img alt="go-tui" src="docs/public/go-tui-logo.svg" width="310">
  </picture>
</p>`
	out, err := RenderRepository("doc1", src, RepositoryOptions{
		ResolveImage: func(raw string) string {
			switch raw {
			case "docs/public/go-tui-logo-light-bg.svg":
				return "/api/v1/repos/alice/site/blob/main/docs/public/go-tui-logo-light-bg.svg?raw=1&inline_image=1"
			case "docs/public/go-tui-logo.svg":
				return "/api/v1/repos/alice/site/blob/main/docs/public/go-tui-logo.svg?raw=1&inline_image=1"
			default:
				return raw
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<p align="center">`,
		`<picture>`,
		`<source media="(prefers-color-scheme: light)" srcset="/api/v1/repos/alice/site/blob/main/docs/public/go-tui-logo-light-bg.svg?raw=1&amp;inline_image=1"`,
		`<source media="(prefers-color-scheme: dark)" srcset="/api/v1/repos/alice/site/blob/main/docs/public/go-tui-logo.svg?raw=1&amp;inline_image=1"`,
		`<img alt="go-tui" src="/api/v1/repos/alice/site/blob/main/docs/public/go-tui-logo.svg?raw=1&amp;inline_image=1" width="310"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("repository picture html missing %q: %s", want, out)
		}
	}
}

func TestRenderRepositoryStripsUnsafeStyle(t *testing.T) {
	out, err := RenderRepository("doc1", `<div style="position: fixed; background: url(javascript:alert(1)); text-align: center;">ok</div>`, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "position") || strings.Contains(out, "javascript") {
		t.Errorf("unsafe style survived: %s", out)
	}
	if !strings.Contains(out, `style="text-align: center;"`) {
		t.Errorf("safe style was not preserved: %s", out)
	}
}

func TestRenderStripsJavascriptLink(t *testing.T) {
	out, err := Render("c1", "[click](javascript:alert(1))")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "javascript:") {
		t.Errorf("javascript: scheme survived: %s", out)
	}
}

func TestRenderKeepsHTTPLink(t *testing.T) {
	out, err := Render("c1", "[ok](https://example.com)")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `href="https://example.com"`) {
		t.Errorf("https link stripped: %s", out)
	}
	if !strings.Contains(out, `rel="`) || !strings.Contains(out, "noreferrer") {
		t.Errorf("rel=noreferrer not set: %s", out)
	}
}

func TestRenderKeepsChromaClassesOnCode(t *testing.T) {
	src := "```go\nfunc main() {}\n```"
	out, err := Render("c1", src)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `class="chroma"`) {
		t.Errorf("fenced code block missing chroma wrapper: %s", out)
	}
	if !strings.Contains(out, `<span class="`) || !strings.Contains(out, "func") {
		t.Errorf("fenced code block was not syntax highlighted: %s", out)
	}
	in := "<span class=\"chroma k\">if</span>"
	got := sanitize(in)
	if !strings.Contains(got, `class="chroma k"`) {
		t.Errorf("chroma class stripped by sanitizer: %s", got)
	}
}

func TestSanitizerAllowsTreeSitterClasses(t *testing.T) {
	for _, class := range []string{"ts-function", "ts-type", "ts-variable-parameter", "ts-string", "ts-comment"} {
		in := `<pre><code><span class="` + class + `">x</span></code></pre>`
		out := sanitize(in)
		if !strings.Contains(out, `class="`+class+`"`) {
			t.Errorf("sanitizer stripped %q; tree-sitter spans must survive", class)
		}
	}
}

func TestRenderFencedCodeUsesTreeSitter(t *testing.T) {
	body := "```go\nfunc Add(a int) int { return a }\n```\n"
	out, err := Render("c1", body)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(out, "ts-function") || !strings.Contains(out, "ts-type") {
		t.Errorf("fenced Go code not tree-sitter highlighted: %s", out)
	}
	if strings.Contains(out, `class="lntable"`) {
		t.Errorf("fenced code should not have a line-number gutter: %s", out)
	}
	if !strings.Contains(out, "<pre") {
		t.Errorf("fenced code must stay wrapped in <pre>: %s", out)
	}
}

// Starlark fences (policy.star, Bazel) read as Python through its
// tree-sitter grammar, whichever name the fence uses.
func TestRenderFencedStarlarkUsesTreeSitter(t *testing.T) {
	for _, lang := range []string{"starlark", "star", "bzl", "python"} {
		body := "```" + lang + "\ndef review(r):\n    return [lgtms(1)]\n```\n"
		out, err := Render("star-"+lang, body)
		if err != nil {
			t.Fatalf("%s: render: %v", lang, err)
		}
		if !strings.Contains(out, `<span class="ts-keyword">def</span>`) || !strings.Contains(out, `<span class="ts-function">review</span>`) {
			t.Errorf("%s fence not tree-sitter highlighted: %s", lang, out)
		}
	}
}

func TestRenderFencedCodeFallsBackToChroma(t *testing.T) {
	// cobol has no bundled tree-sitter grammar, so this exercises the Chroma
	// fallback path. The leading spaces are deliberate: Chroma's COBOL lexer is
	// column-sensitive (fixed-format) and only keeps the DISPLAY verb intact
	// when it starts past the sequence-number area (columns 1-6).
	body := "```cobol\n       DISPLAY 'HI'.\n```\n"
	out, err := Render("c2", body)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(out, "DISPLAY") {
		t.Errorf("fallback Chroma render lost content: %s", out)
	}
}

func TestRenderCacheHit(t *testing.T) {
	htmlCache.Purge()
	a, _ := Render("c1", "**hi**")
	b, _ := Render("c1", "**hi**")
	if a != b {
		t.Errorf("cache returned different rendering: a=%q b=%q", a, b)
	}
	if got := htmlCache.Len(); got != 1 {
		t.Errorf("cache len = %d; want 1", got)
	}
}

func TestRenderCacheMissOnBodyChange(t *testing.T) {
	htmlCache.Purge()
	_, _ = Render("c1", "**hi**")
	_, _ = Render("c1", "**bye**")
	if got := htmlCache.Len(); got != 2 {
		t.Errorf("cache len = %d; want 2 (different bodies)", got)
	}
}

func TestRenderCacheMissOnCommentChange(t *testing.T) {
	htmlCache.Purge()
	_, _ = Render("c1", "**hi**")
	_, _ = Render("c2", "**hi**")
	if got := htmlCache.Len(); got != 2 {
		t.Errorf("cache len = %d; want 2 (different comment IDs)", got)
	}
}

// TestClassAllowlistOnUserHTML covers the sanitizer's class handling on
// user-authored raw HTML in both the comment and the repository (README)
// policies: only the exact highlighter tokens survive, and a class list that
// mixes an allowed token with a foreign one loses the whole attribute
// (bluemonday matches the full value; there is no per-token rewrite).
func TestClassAllowlistOnUserHTML(t *testing.T) {
	htmlCache.Purge()
	cases := []struct {
		name string
		body string
		want string
	}{
		{"tailwind utilities stripped", `<span class="fixed inset-0 z-50">x</span>`, `<span>x</span>`},
		{"mixed allowed and foreign drops attribute", `<span class="k fixed">x</span>`, `<span>x</span>`},
		{"mixed foreign first drops attribute", `<span class="fixed k">x</span>`, `<span>x</span>`},
		{"pseudo-class token stripped", `<span class="chroma:hover">x</span>`, `<span>x</span>`},
		{"arbitrary-value token stripped", `<span class="k[x]">x</span>`, `<span>x</span>`},
		{"slash token stripped", `<span class="a/b">x</span>`, `<span>x</span>`},
		{"bare ts- prefix stripped", `<span class="ts-">x</span>`, `<span>x</span>`},
		{"unknown ts- class stripped", `<span class="ts-fixed">x</span>`, `<span>x</span>`},
		{"uppercase token stripped", `<span class="K">x</span>`, `<span>x</span>`},
		{"uppercase language marker stripped", `<code class="Language-go">x</code>`, `<code>x</code>`},
		{"bare language marker stripped", `<code class="language-">x</code>`, `<code>x</code>`},
		{"pre with utility stripped", `<pre class="fixed">x</pre>`, `<pre>x</pre>`},
		{"chroma token kept", `<span class="k">x</span>`, `<span class="k">x</span>`},
		{"chroma line pair kept", `<span class="line hl">x</span>`, `<span class="line hl">x</span>`},
		{"tree-sitter class kept", `<span class="ts-keyword">x</span>`, `<span class="ts-keyword">x</span>`},
		{"language marker kept on inline code", `<code class="language-go">x</code>`, `<code class="language-go">x</code>`},
		{"language marker with symbols kept", `<code class="language-c++">x</code>`, `<code class="language-c++">x</code>`},
	}
	for _, tc := range cases {
		t.Run("comment/"+tc.name, func(t *testing.T) {
			out, err := Render("cls", tc.body)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("Render(%q) = %q, want it to contain %q", tc.body, out, tc.want)
			}
		})
		t.Run("repository/"+tc.name, func(t *testing.T) {
			out, err := RenderRepository("cls", tc.body, RepositoryOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out, tc.want) {
				t.Errorf("RenderRepository(%q) = %q, want it to contain %q", tc.body, out, tc.want)
			}
		})
	}
}

// TestFencedCodeKeepsHighlighterClasses asserts that tightening the class
// allowlist did not strip what the highlighters emit: a chroma-rendered block
// keeps its wrapper and line classes and a known token class, and a
// tree-sitter block keeps its ts-* spans, in both policies.
func TestFencedCodeKeepsHighlighterClasses(t *testing.T) {
	htmlCache.Purge()
	cases := []struct {
		name string
		body string
		want []string
	}{
		{
			name: "chroma fallback",
			body: "```cobol\n       DISPLAY 'HI'.\n```\n",
			want: []string{`<pre class="chroma">`, `<span class="line">`, `<span class="cl">`, `<span class="kr">`, `<span class="s1">`},
		},
		{
			name: "tree-sitter",
			body: "```go\nfunc Add(a int) int { return a }\n```\n",
			want: []string{`<pre class="chroma">`, `<span class="ts-keyword">`, `<span class="ts-function">`, `<span class="ts-type">`},
		},
	}
	for _, tc := range cases {
		comment, err := Render("fenced", tc.body)
		if err != nil {
			t.Fatal(err)
		}
		repo, err := RenderRepository("fenced", tc.body, RepositoryOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range tc.want {
			if !strings.Contains(comment, want) {
				t.Errorf("%s: comment output missing %q: %s", tc.name, want, comment)
			}
			if !strings.Contains(repo, want) {
				t.Errorf("%s: repository output missing %q: %s", tc.name, want, repo)
			}
		}
	}
}

// TestHighlightClassAllowlistIsExact is the drift test for the sanitizer's
// class allowlist. It pins the literal token set so a chroma or tree-sitter
// upgrade that adds, renames or removes a class shows up as a review decision
// here rather than as silently stripped (or silently admitted) markup, and it
// checks every token from both source tables round-trips through the
// sanitizer on each element the policy allows class on.
func TestHighlightClassAllowlistIsExact(t *testing.T) {
	want := strings.Fields(`bg bp c c1 ch chroma cl cm cp cpf cs dl err fm g gd ge gh gi gl go gp gr gs gt gu hl il k kc kd kn kp kr kt l ld line ln lnlinks lnt lntable lntd m mb mf mh mi mo n na nb nc nd ne nf ni nl nn no nt nv nx o or ow p py s s1 s2 sa sb sc sd se sh si sr ss sx ts-attribute ts-comment ts-constant ts-function ts-keyword ts-number ts-operator ts-property ts-punctuation ts-string ts-tag ts-type ts-variable ts-variable-parameter vc vg vi vm w x`)
	got := highlightClasses()
	if !slices.Equal(got, want) {
		t.Fatalf("highlightClasses() drifted from the pinned set.\n got: %v\nwant: %v", got, want)
	}
	// Every source-table class must be admitted on every element the policies
	// allow class on; a missing one would strip highlighter output.
	var fromTables []string
	for _, class := range chroma.StandardTypes {
		if class != "" {
			fromTables = append(fromTables, class)
		}
	}
	fromTables = append(fromTables, treesitter.Classes()...)
	for _, class := range fromTables {
		if !slices.Contains(got, class) {
			t.Errorf("source table class %q is not in highlightClasses()", class)
		}
		for _, el := range []string{"pre", "code", "span"} {
			in := `<` + el + ` class="` + class + `">x</` + el + `>`
			if out := sanitize(in); out != in {
				t.Errorf("sanitize(%q) = %q; highlighter class must survive", in, out)
			}
		}
	}
}

// TestHighlighterOutputSurvivesSanitizer renders both highlighter paths end to
// end and checks the set of class tokens after sanitization equals the set
// before it: the allowlist admits everything the emitters actually produce.
func TestHighlighterOutputSurvivesSanitizer(t *testing.T) {
	classAttrRe := regexp.MustCompile(`class="([^"]*)"`)
	classSet := func(html string) []string {
		seen := map[string]bool{}
		for _, m := range classAttrRe.FindAllStringSubmatch(html, -1) {
			for _, tok := range strings.Fields(m[1]) {
				seen[tok] = true
			}
		}
		out := make([]string, 0, len(seen))
		for tok := range seen {
			out = append(out, tok)
		}
		slices.Sort(out)
		return out
	}
	for _, body := range []string{
		"```cobol\n       DISPLAY 'HI'.\n```\n",
		"```go\nfunc Add(a int) int { return a }\n```\n",
	} {
		var buf strings.Builder
		if err := md.Convert([]byte(body), &buf); err != nil {
			t.Fatal(err)
		}
		raw := highlightCommentCodeBlocks(buf.String())
		before := classSet(raw)
		if len(before) == 0 {
			t.Fatalf("highlighter emitted no classes for %q: %s", body, raw)
		}
		after := classSet(sanitize(raw))
		if !slices.Equal(before, after) {
			t.Errorf("sanitizer changed the highlighter class set for %q\nbefore: %v\n after: %v", body, before, after)
		}
	}
}

// RenderPreview is the comment pipeline without the cache: same output as
// Render, and no cache entry left behind to evict a real comment's.
func TestRenderPreviewMatchesRenderWithoutCaching(t *testing.T) {
	body := "preview-only body " + t.Name() + "\n\n- a\n- b"
	before := htmlCache.Len()
	got, err := RenderPreview(body)
	if err != nil {
		t.Fatal(err)
	}
	if htmlCache.Len() != before {
		t.Fatalf("RenderPreview added a cache entry (%d -> %d)", before, htmlCache.Len())
	}
	want, err := Render("c-preview", body)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("RenderPreview = %q; want Render's %q", got, want)
	}
}

// TestSanitizersDropHtmxAttributes pins that no htmx attribute survives
// either sanitizer: rendered markdown sits in pages htmx runs on, and an
// hx-* (or data-hx-*) attribute that got through would make a request as
// the viewer.
func TestSanitizersDropHtmxAttributes(t *testing.T) {
	body := `<div hx-post="/x" hx-trigger="load" data-hx-get="/y" hx-on:click="z">a</div>` +
		"\n\n" + `<a href="https://example.com/" hx-boost="true" hx-get="/x">b</a>`
	comment, err := Render("", body)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := RenderRepository("htmx", body, RepositoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for name, out := range map[string]string{"comment": comment, "repository": repo} {
		if strings.Contains(out, "hx-") {
			t.Errorf("%s render kept an htmx attribute:\n%s", name, out)
		}
		if !strings.Contains(out, `<a href="https://example.com/"`) {
			t.Errorf("%s render dropped the link itself:\n%s", name, out)
		}
	}
}
