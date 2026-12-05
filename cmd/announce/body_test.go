package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

func mustRe(s string) *regexp.Regexp { return regexp.MustCompile(s) }

// stripCode drops code blocks and inline code, so a check of the text
// around them does not trip on what they quote.
func stripCode(s string) string {
	s = mustRe("(?s)```.*?```").ReplaceAllString(s, "")
	return mustRe("`[^`]*`").ReplaceAllString(s, "")
}

func TestConvertBody(t *testing.T) {
	src := strings.Join([]string{
		"The bar at the bottom of a review now has two controls on the right: a",
		"status button and the one action that comes next. See",
		"[the docs](/docs/reviews#bar) or [Vouch](https://github.com/mitchellh/vouch).",
		"",
		"## What changed",
		"",
		"- **Land N reviews** when every gate is met, for anyone who can",
		"  land it.",
		"- **Auto-merge** when what is left clears on its own.",
		"  - nested item that",
		"    wraps",
		"1. first",
		"2. second",
		"",
		"![The status button open.](/assets/changelog/status.png)",
		"",
		"```toml",
		"[approvals]",
		"",
		"min_lgtms = 1",
		"```",
		"",
		"| Flag | Does |",
		"|---|---|",
		"| `-x` | thing |",
		"",
		"Inline `code with ](/not/a/link)` stays, and a picture ![inline](/assets/changelog/in.png) goes.",
		"",
		"![A clip.](/assets/changelog/clip.webm)",
	}, "\n")
	got := ConvertBody(src, testSite, "https://gitstack.sh/changelog#e")
	want := []string{
		"The bar at the bottom of a review now has two controls on the right: a status button and the one action that comes next. See [the docs](https://gitstack.sh/docs/reviews#bar) or [Vouch](https://github.com/mitchellh/vouch).",
		"**What changed**",
		"- **Land N reviews** when every gate is met, for anyone who can land it.\n- **Auto-merge** when what is left clears on its own.\n  - nested item that wraps\n1. first\n2. second",
		"```toml\n[approvals]\n\nmin_lgtms = 1\n```",
		"```\n| Flag | Does |\n|---|---|\n| `-x` | thing |\n```",
		"Inline `code with ](/not/a/link)` stays, and a picture goes.",
		"[Watch the video](https://gitstack.sh/changelog#e)",
	}
	if !slices.Equal(got.Blocks, want) {
		t.Errorf("blocks:\n%q\nwant:\n%q", got.Blocks, want)
	}
	if wantImg := []string{"https://gitstack.sh/assets/changelog/status.png", "https://gitstack.sh/assets/changelog/in.png"}; !slices.Equal(got.Images, wantImg) {
		t.Errorf("images %q, want %q", got.Images, wantImg)
	}
}

func TestConvertBodyUnclosedFence(t *testing.T) {
	got := ConvertBody("Text.\n\n```\ncode", testSite, "u")
	if want := []string{"Text.", "```\ncode\n```"}; !slices.Equal(got.Blocks, want) {
		t.Errorf("blocks %q, want %q", got.Blocks, want)
	}
}
