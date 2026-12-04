package markdown

import (
	"strings"
	"testing"
)

// templ markup and its Go both get the tree-sitter classes, and a tag left
// open at the end of a line keeps its attributes classed on the next.
func TestHighlightTempl(t *testing.T) {
	src := "templ FileDiff(f File) {\n" +
		"\t<section class=\"file-diff\" id={ \"file-\" + f.ID }>\n" +
		"\t\t<!-- rows -->\n" +
		"\t\tfor _, l := range f.Lines {\n" +
		"\t\t\t@DiffLine(l, nil)\n" +
		"\t\t\t<span\n" +
		"\t\t\t\tclass=\"n\"\n" +
		"\t\t\t>{ strconv.Itoa(l.Number) }</span>\n" +
		"\t\t}\n" +
		"\t</section>\n" +
		"}\n" +
		"x := <-ch // `raw`\n"
	out := highlightTempl(src)
	for _, want := range []string{
		`<span class="ts-keyword">templ</span> <span class="ts-function">FileDiff</span>(f File) {`,
		`&lt;<span class="ts-tag">section</span> <span class="ts-attribute">class</span>=<span class="ts-string">&#34;file-diff&#34;</span> <span class="ts-attribute">id</span>={ <span class="ts-string">&#34;file-&#34;</span> <span class="ts-operator">+</span> f.ID }&gt;`,
		`<span class="ts-comment">&lt;!-- rows --&gt;</span>`,
		`<span class="ts-keyword">for</span> _, l <span class="ts-operator">:=</span> <span class="ts-keyword">range</span> f.Lines {`,
		`<span class="ts-function">@DiffLine</span>(l, <span class="ts-constant">nil</span>)`,
		"&lt;<span class=\"ts-tag\">span</span>\n\t\t\t\t<span class=\"ts-attribute\">class</span>=<span class=\"ts-string\">&#34;n&#34;</span>\n\t\t\t&gt;{ strconv.<span class=\"ts-function\">Itoa</span>(l.Number) }&lt;/<span class=\"ts-tag\">span</span>&gt;",
		// "<-" opens a Go line, not markup.
		`x <span class="ts-operator">:=</span> <span class="ts-operator">&lt;-</span>ch <span class="ts-comment">// `,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	// Every byte of the source survives, unescaped, in the text.
	if text := nodeText(firstElementNode("<pre>" + out + "</pre>")); text != src {
		t.Errorf("text = %q; want the source %q", text, src)
	}
}

// A span never holds a newline, the same shape tree-sitter emits, so the
// marked-line splitter never cuts a span.
func TestHighlightTempl_NoNewlineInSpans(t *testing.T) {
	out := highlightTempl("/* a\nb */\nx := `c\nd`\n")
	for _, span := range strings.Split(out, "<span")[1:] {
		if body, _, _ := strings.Cut(span, "</span>"); strings.Contains(body, "\n") {
			t.Errorf("span holds a newline: %q", body)
		}
	}
}

func TestRenderSite_TemplFence(t *testing.T) {
	out, err := RenderSite("```templ\ntempl Row() {\n\t<li>{ name }</li>\n}\n```\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<span class="site-code-lang">templ</span>`,
		`<pre class="chroma"><code><span class="ts-keyword">templ</span> <span class="ts-function">Row</span>() {`,
		`&lt;<span class="ts-tag">li</span>&gt;{ name }&lt;/<span class="ts-tag">li</span>&gt;`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}
