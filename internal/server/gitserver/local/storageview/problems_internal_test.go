package storageview

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// githubSlugs lists doc's headings as GitHub renders their anchors, in
// order, with the level and the section (the nearest level-2 heading's
// slug) each sits under. GitHub lowercases the text, drops every character
// that is not a letter, digit, space, hyphen or underscore, turns spaces
// into hyphens, and gives a repeated slug -1, -2, ... in order.
type heading struct {
	slug, section string
	level         int
}

func githubSlugs(doc string) []heading {
	var out []heading
	seen := map[string]int{}
	section := ""
	inFence := false
	for _, line := range strings.Split(doc, "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		m := regexp.MustCompile(`^(#{1,6}) (.+?)\s*$`).FindStringSubmatch(line)
		if inFence || m == nil {
			continue
		}
		var b strings.Builder
		for _, r := range strings.ToLower(m[2]) {
			switch {
			case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_':
				b.WriteRune(r)
			case r == ' ':
				b.WriteRune('-')
			}
		}
		slug := b.String()
		if n, ok := seen[slug]; ok {
			seen[slug] = n + 1
			slug += "-" + strconv.Itoa(n+1)
		} else {
			seen[slug] = 0
		}
		if len(m[1]) == 2 {
			section = slug
		}
		out = append(out, heading{slug: slug, section: section, level: len(m[1])})
	}
	return out
}

func TestGithubSlugs(t *testing.T) {
	got := githubSlugs("## 16. Debugging playbook\n### Hook missed\n```\n### not a heading\n```\n### Unverified (hook gap)\n### Hook missed\n## `code` & more")
	want := []string{"16-debugging-playbook", "hook-missed", "unverified-hook-gap", "hook-missed-1", "code--more"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, h := range got {
		if h.slug != want[i] {
			t.Errorf("heading %d slug %q; want %q", i, h.slug, want[i])
		}
	}
	if got[3].section != "16-debugging-playbook" {
		t.Errorf("section %q", got[3].section)
	}
}

// Every problem's guide link names a level-3 heading under the guide's
// Debugging playbook, so a renamed or moved playbook entry fails here
// instead of in an operator's hands.
func TestProblemGuideAnchorsExist(t *testing.T) {
	src, err := os.ReadFile("problems.go")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", guide))
	if err != nil {
		t.Fatal(err)
	}
	headings := map[string]heading{}
	for _, h := range githubSlugs(string(doc)) {
		headings[h.slug] = h
	}
	anchors := regexp.MustCompile(`"#([a-z0-9-]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(anchors) < 10 {
		t.Fatalf("found only %d anchors in problems.go", len(anchors))
	}
	for _, a := range anchors {
		h, ok := headings[a[1]]
		switch {
		case !ok:
			t.Errorf("problems.go links %s#%s, which has no such heading", guide, a[1])
		case h.section != "16-debugging-playbook" || h.level != 3:
			t.Errorf("problems.go links %s#%s, a level-%d heading under %q, not an entry of the Debugging playbook", guide, a[1], h.level, h.section)
		}
	}
}
