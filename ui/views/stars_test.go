package views

import "testing"

func TestStarCountLabel(t *testing.T) {
	for n, want := range map[int]string{
		0: "0", 7: "7", 999: "999",
		1000: "1k", 1049: "1k", 1250: "1.2k", 12_345: "12.3k", 99_999: "99.9k",
		100_000: "100k", 123_456: "123k", 999_999: "999k",
		1_000_000: "1m", 1_250_000: "1.2m", 12_340_000: "12.3m",
	} {
		if got := starCountLabel(n); got != want {
			t.Errorf("starCountLabel(%d) = %q; want %q", n, got, want)
		}
	}
}

func TestStarStage(t *testing.T) {
	for n, want := range map[int]int{
		1: 1, 99: 1, 100: 2, 999: 2, 1000: 3, 9999: 3, 10_000: 4, 2_000_000: 4,
	} {
		if got := starStage(n); got != want {
			t.Errorf("starStage(%d) = %d; want %d", n, got, want)
		}
	}
}

func TestStarCountText(t *testing.T) {
	for n, want := range map[int]string{
		1: "1 star", 2: "2 stars", 999: "999 stars",
		1234: "1,234 stars", 1_234_567: "1,234,567 stars",
	} {
		if got := starCountText(n); got != want {
			t.Errorf("starCountText(%d) = %q; want %q", n, got, want)
		}
	}
}

func TestGitHubLinkLabels(t *testing.T) {
	if got := githubLinkTitle("Synced with GitHub", 0); got != "Synced with GitHub" {
		t.Errorf("title without stars = %q", got)
	}
	if got := githubLinkTitle("Synced with GitHub", 1234); got != "Synced with GitHub - 1,234 stars" {
		t.Errorf("title with stars = %q", got)
	}
	if got := githubLinkLabel("site", 0); got != "site on GitHub" {
		t.Errorf("label without stars = %q", got)
	}
	if got := githubLinkLabel("site", 1); got != "site on GitHub, 1 star" {
		t.Errorf("label with stars = %q", got)
	}
}
