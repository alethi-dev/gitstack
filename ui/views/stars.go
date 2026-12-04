package views

import "strconv"

// starCountLabel shortens a GitHub star count the way GitHub does: 999,
// 1.2k, 12.3k, 123k, 1.2m. It rounds down, so a label never claims more
// stars than the repo has.
func starCountLabel(n int) string {
	switch {
	case n < 1000:
		return strconv.Itoa(n)
	case n < 100_000:
		return tenthsLabel(n/100) + "k"
	case n < 1_000_000:
		return strconv.Itoa(n/1000) + "k"
	default:
		return tenthsLabel(n/100_000) + "m"
	}
}

// starStage buckets a star count by order of magnitude for its glow
// (stars.css): 1 under 100, 2 under 1k, 3 under 10k, 4 from 10k.
func starStage(n int) int {
	switch {
	case n < 100:
		return 1
	case n < 1000:
		return 2
	case n < 10_000:
		return 3
	default:
		return 4
	}
}

// tenthsLabel renders t tenths as a one-decimal number, dropping ".0".
func tenthsLabel(t int) string {
	if t%10 == 0 {
		return strconv.Itoa(t / 10)
	}
	return strconv.Itoa(t/10) + "." + strconv.Itoa(t%10)
}

// starCountText is the exact count in words: "1 star", "1,234 stars".
func starCountText(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if n == 1 {
		return s + " star"
	}
	return s + " stars"
}

// githubLinkTitle is a GitHub link's tooltip: base, then the exact star
// count when there is one to show.
func githubLinkTitle(base string, stars int) string {
	if stars <= 0 {
		return base
	}
	return base + " - " + starCountText(stars)
}

// githubLinkLabel is a GitHub link's accessible name: "site on GitHub",
// with the exact star count when there is one to show.
func githubLinkLabel(name string, stars int) string {
	if stars <= 0 {
		return name + " on GitHub"
	}
	return name + " on GitHub, " + starCountText(stars)
}
