package server

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/marketing"
)

// Search text drops code and markdown marks and keeps link text.
func TestSearchText(t *testing.T) {
	t.Parallel()
	got := searchText("## Heading\n\nRun `gs sync` or see [the docs](/docs).\n\n```bash\ngs push\n```\n\n- **bold** item\n> quoted\n")
	if want := "Heading\nRun   or see the docs.\nbold item\nquoted"; got != want {
		t.Errorf("searchText = %q; want %q", got, want)
	}
}

// A rendered post splits after its leading h1, for the byline between.
func TestSplitLeadH1(t *testing.T) {
	t.Parallel()
	head, body := splitLeadH1("<h1>Title</h1>\n<p>Body</p>")
	if head != "<h1>Title</h1>" || body != "\n<p>Body</p>" {
		t.Errorf("split = %q, %q", head, body)
	}
	if head, body := splitLeadH1("<p>No title</p>"); head != "" || body != "<p>No title</p>" {
		t.Errorf("split without h1 = %q, %q", head, body)
	}
}

func TestSiteDisplayDate(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"2026-07-17": "Jul 17, 2026", "": "", "soon": "soon"} {
		if got := siteDisplayDate(in); got != want {
			t.Errorf("siteDisplayDate(%q) = %q; want %q", in, got, want)
		}
	}
}

// Reading time counts prose words in full and fenced code at half, skips
// images and link URLs, rounds to the nearest minute, and is never 0.
func TestReadingMinutes(t *testing.T) {
	t.Parallel()
	words := func(n int, w string) string { return strings.TrimSpace(strings.Repeat(w+" ", n)) }
	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"empty", "", 1},
		{"short", "# Title\n\nA few words.", 1},
		{"prose", words(460, "word"), 2},
		{"rounds", words(575, "word"), 3},
		{"code counts half", words(230, "word") + "\n\n```go\n" + words(460, "x") + "\n```\n", 2},
		{"tilde fences", words(230, "word") + "\n\n~~~\n" + words(460, "x") + "\n~~~\n", 2},
		{"images and urls skipped", words(230, "word") + "\n\n![" + words(400, "alt") + "](/a.png)\n\n[link](https://example.com/" + words(1, "u") + ")", 1},
		{"punctuation is not a word", words(230, "word") + "\n" + words(300, "-") + "\n" + words(300, "#"), 1},
	} {
		if got := readingMinutes(tc.body); got != tc.want {
			t.Errorf("%s: readingMinutes = %d; want %d", tc.name, got, tc.want)
		}
	}
}

// The embedded content is built once per release the docs name: again
// when marketing.SetRelease's answer moves, not on every call.
func TestLoadSiteContentFollowsRelease(t *testing.T) {
	newest := "9.9.9"
	marketing.SetRelease(func() string { return newest })
	t.Cleanup(func() { marketing.SetRelease(nil) })
	first := loadSiteContent()
	if again := loadSiteContent(); again != first {
		t.Fatal("rebuilt with nothing changed")
	}
	newest = "9.9.10"
	if second := loadSiteContent(); second == first || second.version == first.version {
		t.Fatalf("not rebuilt after the release moved: version %q", second.version)
	}
}
