package searchmatch

import (
	"reflect"
	"testing"
)

func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		q, text string
		fuzzy   bool
		want    Kind
	}{
		{"sse", "ui/SSE.ts", false, Phrase},
		// Separators are one: space, dash, underscore, slash, dot.
		{"sse demo", "alice/sse-demo", false, Phrase},
		{"nav search", "ui/server/nav_search.go", false, Phrase},
		{"server/nav", "ui/server/nav_search.go", false, Phrase},
		{"sse-demo", "sse demo page", false, Phrase},
		// Words in any order.
		{"billing proration", "proration: billing for plan changes", false, Words},
		{"billing proration", "billing only", false, None},
		// Fuzzy only where asked, and only from three letters.
		{"nsh", "ui/server/nav_search_handler.go", true, Fuzzy},
		{"nsh", "ui/server/nav_search_handler.go", false, None},
		{"ns", "ui/server/nav_search_handler.go", true, None},
		{"zzz", "ui/server/nav_search_handler.go", true, None},
		// A query of separators alone matches nothing.
		{"/", "a/b", true, None},
		{"", "anything", true, None},
	} {
		if got := New(tc.q).Match(Fold(tc.text), tc.fuzzy); got != tc.want {
			t.Errorf("New(%q).Match(%q, %v) = %v; want %v", tc.q, tc.text, tc.fuzzy, got, tc.want)
		}
	}
}

func TestEqualAndPrefix(t *testing.T) {
	q := New("  SSE   demo ")
	if !q.Equal(Fold("sse-demo")) || !q.Equal(Fold("SSE_Demo")) || q.Equal(Fold("sse-demos")) {
		t.Error("Equal should ignore case and separators, and only those")
	}
	if !q.HasPrefix(Fold("sse-demo-2")) || q.HasPrefix(Fold("my-sse-demo")) {
		t.Error("HasPrefix should match the start only")
	}
}

func TestRanges(t *testing.T) {
	for _, tc := range []struct {
		q, text string
		path    bool
		want    [][2]int
	}{
		{"sse", "sse bus: one sse stream", false, [][2]int{{0, 3}}},
		// A path marks the file name's occurrence.
		{"sse", "ui/sse/sse.ts", true, [][2]int{{7, 10}}},
		{"sse demo", "alice/sse-demo", false, [][2]int{{6, 14}}},
		// Words mark each, in text order, merged where they touch.
		{"billing proration", "proration: billing", false, [][2]int{{0, 9}, {11, 18}}},
		{"pro ration", "proration", false, [][2]int{{0, 9}}},
		// A word that is missing leaves the others marked.
		{"bus nope", "sse bus", false, [][2]int{{4, 7}}},
		// Fuzzy letters land in the file name when they fit there.
		{"nsh", "nav/nav_search_handler.go", true, [][2]int{{4, 5}, {8, 9}, {15, 16}}},
		{"nsh", "src/NavSearchHandler.ts", true, [][2]int{{4, 5}, {7, 8}, {13, 14}}},
		// Lowercasing that changes byte length marks nothing.
		{"x", "Ⱥx", false, nil},
	} {
		if got := New(tc.q).Ranges(tc.text, tc.path); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("New(%q).Ranges(%q, %v) = %v; want %v", tc.q, tc.text, tc.path, got, tc.want)
		}
	}
}

func TestFind(t *testing.T) {
	q := New("billing proration")
	if at, n := q.Find(Fold("we fix proration and then billing")); at != 7 || n != 9 {
		t.Errorf("Find = %d, %d; want the first word found, 7, 9", at, n)
	}
	if at, n := New("sse demo").Find(Fold("the sse-demo page")); at != 4 || n != 8 {
		t.Errorf("Find = %d, %d; want the phrase, 4, 8", at, n)
	}
	if at, _ := New("nope").Find(Fold("text")); at != -1 {
		t.Errorf("Find = %d; want -1", at)
	}
}

func TestFuzzyScoreFavorsWordStarts(t *testing.T) {
	q := New("nsh")
	good, bad := "ui/server/nav_search_handler.go", "ui/server/ansshe.go"
	if g, b := q.FuzzyScore(good, Fold(good)), q.FuzzyScore(bad, Fold(bad)); g <= b {
		t.Errorf("FuzzyScore(%q) = %d should beat FuzzyScore(%q) = %d", good, g, bad, b)
	}
	camel := "src/NavSearchHandler.ts"
	if s := q.FuzzyScore(camel, Fold(camel)); s < 12 {
		t.Errorf("FuzzyScore(%q) = %d; camel-case starts should score", camel, s)
	}
}

func TestSplitLine(t *testing.T) {
	for _, tc := range []struct {
		q    string
		path string
		line int
	}{
		{"nav_search.go:412", "nav_search.go", 412},
		{"ui/a.go:1", "ui/a.go", 1},
		{"a.go", "a.go", 0},
		{"a.go:", "a.go:", 0},
		{"a.go:0", "a.go:0", 0},
		{"a.go:+3", "a.go:+3", 0},
		{"a.go:12x", "a.go:12x", 0},
		{":12", ":12", 0},
		{"a.go:99999999999999999999", "a.go:99999999999999999999", 0},
	} {
		if path, line := SplitLine(tc.q); path != tc.path || line != tc.line {
			t.Errorf("SplitLine(%q) = %q, %d; want %q, %d", tc.q, path, line, tc.path, tc.line)
		}
	}
}
