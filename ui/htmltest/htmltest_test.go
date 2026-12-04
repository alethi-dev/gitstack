package htmltest

import "testing"

func TestQueries(t *testing.T) {
	doc := Parse(t, `<nav aria-label="Location"><a href="/a?x=1&amp;y=2" data-k="a">  One
	<span>two</span></a><a data-k="b" hidden>Three</a></nav>`)
	if !doc.Has(`a[href="/a?x=1&y=2"]`) {
		t.Error("attribute values should compare decoded")
	}
	if n := doc.Count(`nav[aria-label="Location"] a`); n != 2 {
		t.Errorf("count = %d; want 2", n)
	}
	if got := doc.One(`[data-k="a"]`).Text(); got != "One two" {
		t.Errorf("text = %q; want whitespace collapsed", got)
	}
	b := doc.One(`[data-k="b"]`)
	if _, ok := b.LookupAttr("hidden"); !ok || b.Attr("hidden") != "" {
		t.Error("a bare boolean attribute should be present with an empty value")
	}
	all := doc.All(`[data-k="b"], [data-k="a"]`)
	if len(all) != 2 || all[0].Attr("data-k") != "a" {
		t.Error("All should return matches in document order")
	}
	doc.Remove(`[data-k="a"]`)
	if doc.Has(`[data-k="a"]`) {
		t.Error("Remove left the node in place")
	}
}
