package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/changelog"
)

var testSite = Site{Origin: "https://gitstack.sh", ReleaseRepo: "alethi-dev/gitstack-releases"}

func entry(slug string, mod func(*changelog.Entry)) changelog.Entry {
	e := changelog.Entry{
		Slug:      slug,
		Title:     "Title " + slug,
		Summary:   "Summary " + slug + ".",
		Body:      "Body of " + slug + ".",
		Date:      time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		Surface:   changelog.SurfaceCLI,
		GSVersion: "1.2.0",
	}
	if mod != nil {
		mod(&e)
	}
	return e
}

func quiet(e *changelog.Entry)     { e.Quiet = true }
func highlight(e *changelog.Entry) { e.Highlight = true }
func web(e *changelog.Entry)       { e.Surface, e.GSVersion = changelog.SurfaceWeb, "" }

func TestReleaseMessages(t *testing.T) {
	all := []changelog.Entry{
		entry("plain-a", nil),
		entry("small-b", quiet),
		entry("big-c", highlight),
		entry("fixed-d", func(e *changelog.Entry) { e.Fix = true }),
		entry("web-f", web),
		entry("other-g", func(e *changelog.Entry) { e.GSVersion = "1.1.0" }),
		entry("both-h", func(e *changelog.Entry) {
			e.Surface = changelog.SurfaceBoth
			e.Link, e.LinkLabel = "/docs/reviews#x", "How it works"
		}),
	}
	entries := ReleaseEntries(all, "1.2.0")
	if got := slugs(entries); got != "plain-a small-b big-c fixed-d both-h" {
		t.Fatalf("release entries = %s", got)
	}
	msgs := ReleaseMessages(testSite, "1.2.0", entries)
	if len(msgs) != 1 {
		t.Fatalf("%d messages, want 1", len(msgs))
	}
	p := msgs[0]
	if p.Username != "GitStack" || p.AvatarURL != "https://gitstack.sh/assets/brand/gitstack-mark-256.png" {
		t.Errorf("username %q, avatar %q", p.Username, p.AvatarURL)
	}
	if want := "**[gs 1.2.0](<https://gitstack.sh/changelog#gs-1.2.0>) is out.** Update with `gs update`."; p.Content != want {
		t.Errorf("content %q, want %q", p.Content, want)
	}
	var titles []string
	for _, e := range p.Embeds {
		titles = append(titles, e.Title)
		if e.Color != 0x5aa0ff || !strings.HasPrefix(e.URL, "https://gitstack.sh/changelog#") {
			t.Errorf("%s: color %#x, url %q", e.Title, e.Color, e.URL)
		}
	}
	if got, want := strings.Join(titles, " | "), "Title big-c | Title plain-a | Title fixed-d (fix) | Title both-h | Title small-b"; got != want {
		t.Errorf("cards %s, want %s", got, want)
	}
	if e := p.Embeds[0]; e.URL != "https://gitstack.sh/changelog#big-c" || e.Description != "Body of big-c." {
		t.Errorf("first card %+v", e)
	}
	if d := p.Embeds[3].Description; d != "Body of both-h.\n\n[How it works](https://gitstack.sh/docs/reviews#x)" {
		t.Errorf("a card with a link: %q", d)
	}
}

func TestMentionsNeverPing(t *testing.T) {
	var msgs []Payload
	msgs = append(msgs, ReleaseMessages(testSite, "1.2.0", []changelog.Entry{entry("a", nil)})...)
	msgs = append(msgs, ReleaseMessages(testSite, "1.2.0", nil)...)
	msgs = append(msgs, DeployMessages(testSite, []changelog.Entry{entry("a", web)})...)
	for _, p := range msgs {
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `"allowed_mentions":{"parse":[]}`) {
			t.Errorf("payload does not turn mentions off: %s", raw)
		}
	}
}

func TestReleaseWithNoEntries(t *testing.T) {
	msgs := ReleaseMessages(testSite, "1.3.0", nil)
	if len(msgs) != 1 || len(msgs[0].Embeds) != 0 {
		t.Fatalf("got %+v, want one message with no cards", msgs)
	}
	want := "**[gs 1.3.0](<https://github.com/alethi-dev/gitstack-releases/releases/tag/v1.3.0>) is out.** Update with `gs update`."
	if msgs[0].Content != want {
		t.Errorf("content %q, want %q", msgs[0].Content, want)
	}
	raw, _ := json.Marshal(msgs[0])
	if !strings.Contains(string(raw), `"embeds":[]`) {
		t.Errorf("payload %s", raw)
	}
}

func TestDeployMessages(t *testing.T) {
	if msgs := DeployMessages(testSite, nil); len(msgs) != 0 {
		t.Fatalf("no entries made %d messages", len(msgs))
	}
	msgs := DeployMessages(testSite, []changelog.Entry{entry("a", func(e *changelog.Entry) { web(e); e.Quiet = true }), entry("b", web)})
	if len(msgs) != 1 || msgs[0].Content != "**New on gitstack.sh**" {
		t.Fatalf("got %+v", msgs)
	}
	if e := msgs[0].Embeds; len(e) != 2 || e[0].Title != "Title b" || e[1].Title != "Title a" {
		t.Errorf("cards %+v, want b before the quiet a", e)
	}
}

// An entry with no body shows its summary.
func TestCardWithoutBody(t *testing.T) {
	c := Card(testSite, entry("a", func(e *changelog.Entry) { e.Body = "" }))
	if c[0].Description != "Summary a." {
		t.Errorf("description %q", c[0].Description)
	}
}

func TestCardImages(t *testing.T) {
	var body strings.Builder
	body.WriteString("Intro.\n\n")
	for i := range 6 {
		fmt.Fprintf(&body, "![Shot %d](/assets/changelog/shot-%d.png)\n\nText %d.\n\n", i, i, i)
	}
	body.WriteString("![A video](/assets/changelog/clip.mp4)\n")
	c := Card(testSite, entry("pics", func(e *changelog.Entry) { e.Body = body.String() }))
	if len(c) != maxImages {
		t.Fatalf("%d embeds, want %d (a gallery capped at four)", len(c), maxImages)
	}
	for i, e := range c {
		if e.URL != "https://gitstack.sh/changelog#pics" || e.Image == nil || e.Image.URL != fmt.Sprintf("https://gitstack.sh/assets/changelog/shot-%d.png", i) {
			t.Errorf("embed %d: %+v", i, e)
		}
		if i > 0 && (e.Title != "" || e.Description != "") {
			t.Errorf("gallery embed %d carries text: %+v", i, e)
		}
	}
	d := c[0].Description
	for _, want := range []string{"Intro.\n\nText 0.\n\nText 1.", "[Watch the video](https://gitstack.sh/changelog#pics)", "[More screenshots on the changelog](https://gitstack.sh/changelog#pics)"} {
		if !strings.Contains(d, want) {
			t.Errorf("description lacks %q:\n%s", want, d)
		}
	}
	if strings.Contains(d, "![") || strings.Contains(d, "/assets/") {
		t.Errorf("an image is left in the text:\n%s", d)
	}
}

func TestLongBodyIsCut(t *testing.T) {
	para := strings.Repeat("word ", 199) + "end." // 1000 characters
	body := strings.Repeat(para+"\n\n", 6)
	c := Card(testSite, entry("long", func(e *changelog.Entry) { e.Body = body }))
	d := c[0].Description
	if length(d) > maxDescription {
		t.Fatalf("description is %d long", length(d))
	}
	if want := "end.\n\n[Read the rest on the changelog](https://gitstack.sh/changelog#long)"; !strings.HasSuffix(d, want) {
		t.Errorf("does not end at a paragraph with the link: ...%s", tail(d))
	}
	if n := strings.Count(d, para); n != 4 {
		t.Errorf("kept %d paragraphs, want 4", n)
	}
	// One block too long on its own is cut at a line, its fence closed.
	fence := "```\n" + strings.Repeat("line of code\n", 400) + "```"
	d = Card(testSite, entry("code", func(e *changelog.Entry) { e.Body = fence }))[0].Description
	if length(d) > maxDescription || !strings.HasSuffix(d, "line of code\n```\n\n[Read the rest on the changelog](https://gitstack.sh/changelog#code)") {
		t.Errorf("long code block: %d long, ends ...%s", length(d), tail(d))
	}
}

func TestPacking(t *testing.T) {
	var entries []changelog.Entry
	para := strings.Repeat("word ", 199) + "end."
	for i := range 30 {
		mod := func(e *changelog.Entry) { e.Body = para }
		switch {
		case i%5 == 0:
			mod = func(e *changelog.Entry) {
				e.Body = "Short.\n\n![a](/a.png)\n![b](/b.png)\n![c](/c.png)"
			}
		case i%7 == 0:
			mod = func(e *changelog.Entry) { e.Body = strings.Repeat(para+"\n\n", 5) }
		}
		entries = append(entries, entry(fmt.Sprintf("e%02d", i), mod))
	}
	msgs := ReleaseMessages(testSite, "1.2.0", entries)
	if len(msgs) < 2 {
		t.Fatalf("%d messages, want the cards spread over several", len(msgs))
	}
	var seen []string
	for i, p := range msgs {
		checkMessage(t, fmt.Sprintf("message %d", i+1), p)
		if (i == 0) != (p.Content != "") {
			t.Errorf("message %d: content %q; want the header on the first message only", i+1, p.Content)
		}
		for j, e := range p.Embeds {
			if e.Title != "" {
				seen = append(seen, strings.TrimPrefix(e.URL, "https://gitstack.sh/changelog#"))
			} else if j == 0 {
				t.Errorf("message %d starts with a gallery image: a card was split", i+1)
			}
		}
	}
	if got, want := strings.Join(seen, " "), slugs(entries); got != want {
		t.Errorf("cards in order %s, want %s", got, want)
	}
	// As few messages as fit: no two neighbours could have been one.
	for i := 1; i < len(msgs); i++ {
		a, b := msgs[i-1], msgs[i]
		first := cardLen(b.Embeds)
		if len(a.Embeds)+len(first) <= maxEmbeds && embedChars(a.Embeds)+embedChars(first) <= maxEmbedChars {
			t.Errorf("message %d's first card would have fit in message %d", i+1, i)
		}
	}
}

// cardLen is the first card of embeds: its embed and its gallery.
func cardLen(embeds []Embed) []Embed {
	n := 1
	for n < len(embeds) && embeds[n].Title == "" {
		n++
	}
	return embeds[:n]
}

func embedChars(embeds []Embed) int {
	n := 0
	for _, e := range embeds {
		n += e.chars()
	}
	return n
}

// Every gs release in the real changelog, and a few deploys, build
// messages Discord takes, with every image an absolute URL and every
// video a link.
func TestRealChangelogFitsDiscord(t *testing.T) {
	all := changelog.All()
	versions := map[string]bool{}
	for _, e := range all {
		if e.CLI() {
			versions[e.GSVersion] = true
		}
	}
	if len(versions) == 0 {
		t.Fatal("the changelog names no gs release")
	}
	check := func(name string, entries []changelog.Entry, msgs []Payload) {
		t.Helper()
		cards := 0
		for i, p := range msgs {
			checkMessage(t, fmt.Sprintf("%s message %d", name, i+1), p)
			for _, e := range p.Embeds {
				if e.Title != "" {
					cards++
				}
			}
		}
		if cards != len(entries) {
			t.Errorf("%s: %d cards for %d entries", name, cards, len(entries))
		}
	}
	for v := range versions {
		entries := ReleaseEntries(all, v)
		check("gs "+v, entries, ReleaseMessages(testSite, v, entries))
	}
	webEntries := WebOnly(all)
	byDay := map[string][]changelog.Entry{}
	for _, e := range webEntries {
		byDay[e.DateString()] = append(byDay[e.DateString()], e)
	}
	for day, entries := range byDay {
		check("deploy of "+day, entries, DeployMessages(testSite, entries))
	}
	// Everything at once: the most messages one deploy could post.
	check("deploy of every web entry", webEntries, DeployMessages(testSite, webEntries))

	videos := 0
	for _, e := range all {
		for _, m := range imageRe.FindAllStringSubmatch(e.Body, -1) {
			if isVideo(m[2]) {
				videos++
				if !strings.Contains(Card(testSite, e)[0].Description, "[Watch the video]("+testSite.entryURL(e)+")") {
					t.Errorf("%s: video %s is not a link to the entry", e.Slug, m[2])
				}
			}
		}
	}
	if videos == 0 {
		t.Log("no video in the changelog to check")
	}
}

// The real bodies use nothing Discord would show as raw markup. When one
// does, teach ConvertBody to convert it.
func TestRealBodiesConvert(t *testing.T) {
	html := mustRe(`</?[a-zA-Z][a-zA-Z0-9]*(\s[^>]*)?>`)
	for _, e := range changelog.All() {
		body := ConvertBody(e.Body, testSite, testSite.entryURL(e))
		text := strings.Join(body.Blocks, "\n\n")
		outside := stripCode(text)
		for what, bad := range map[string]bool{
			"an image left in the text":  strings.Contains(outside, "!["),
			"a site-relative link":       strings.Contains(outside, "](/"),
			"raw HTML":                   html.MatchString(outside),
			"a footnote":                 strings.Contains(outside, "[^"),
			"a reference-style link":     mustRe(`(?m)^\[[^\]]+\]:\s`).MatchString(outside),
			"a heading Discord may skip": mustRe(`(?m)^#{1,6}\s`).MatchString(outside),
		} {
			if bad {
				t.Errorf("%s: %s in the Discord text:\n%s", e.Slug, what, text)
			}
		}
		for _, img := range body.Images {
			if !strings.HasPrefix(img, "https://gitstack.sh/") || isVideo(img) {
				t.Errorf("%s: image %q is not an absolute gitstack.sh image URL", e.Slug, img)
			}
		}
	}
}

func checkMessage(t *testing.T, name string, p Payload) {
	t.Helper()
	if length(p.Content) > maxContent {
		t.Errorf("%s: content is %d long", name, length(p.Content))
	}
	if len(p.Embeds) > maxEmbeds {
		t.Errorf("%s: %d embeds", name, len(p.Embeds))
	}
	if n := embedChars(p.Embeds); n > maxEmbedChars {
		t.Errorf("%s: embeds total %d characters", name, n)
	}
	for _, e := range p.Embeds {
		if length(e.Title) > maxTitle || length(e.Description) > maxDescription {
			t.Errorf("%s: %q has title %d, description %d", name, e.Title, length(e.Title), length(e.Description))
		}
		if e.Title != "" && e.Description == "" {
			t.Errorf("%s: %q has no description", name, e.Title)
		}
		if e.Image != nil && !strings.HasPrefix(e.Image.URL, "https://") {
			t.Errorf("%s: image URL %q is not absolute", name, e.Image.URL)
		}
	}
	if len(p.Embeds) == 0 && p.Content == "" {
		t.Errorf("%s: empty message", name)
	}
}

func slugs(entries []changelog.Entry) string {
	s := make([]string, len(entries))
	for i, e := range entries {
		s[i] = e.Slug
	}
	return strings.Join(s, " ")
}

func tail(s string) string {
	if len(s) > 120 {
		return s[len(s)-120:]
	}
	return s
}
