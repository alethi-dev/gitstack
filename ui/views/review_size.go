package views

import "strings"

// A diff's size reads the same everywhere it appears: the file count, then
// the code lines as "+a ~m -r" with zero parts left out, then the lines the
// code count leaves out stated in words. "plus" marks those as extra to the
// code count, not part of it:
//
//	9 files · +43 · plus 21 lines in generated files
//
// The review page renders these parts with color under the title; the stack
// rail uses reviewSizeText as a row's size tooltip.

// noiseKindOrder fixes the order kinds are named in, and maps each noise
// classification to the adjective that reads before "files".
var noiseKindOrder = []struct{ kind, adjective string }{
	{"generated", "generated"},
	{"lock file", "lock"},
	{"dependency manifest", "dependency"},
	{"state file", "state"},
}

// noiseTipMaxFiles caps how many left-out files the hover lists.
const noiseTipMaxFiles = 12

// reviewSizeText is a diff's size as one plain line.
func reviewSizeText(files int, code ReviewLineSummary, noise []ReviewNoiseFile) string {
	parts := []string{pluralFiles(files)}
	if delta := reviewDeltaText(code); delta != "" {
		parts = append(parts, delta)
	} else {
		parts = append(parts, reviewNoCodeLabel(noise))
	}
	if label := reviewNoisePart(code, noise); label != "" {
		parts = append(parts, label)
	}
	return strings.Join(parts, " · ")
}

// reviewNoisePart is the left-out lines as they read after the code count:
// "plus 21 lines in generated files", or without "plus" when there is no
// code count to add to.
func reviewNoisePart(code ReviewLineSummary, noise []ReviewNoiseFile) string {
	label := reviewNoiseLabel(noise)
	if label == "" || !reviewHasLines(code) {
		return label
	}
	return "plus " + label
}

func pluralFiles(n int) string {
	if n == 1 {
		return "1 file"
	}
	return itoa(n) + " files"
}

func pluralLines(n int) string {
	if n == 1 {
		return "1 line"
	}
	return itoa(n) + " lines"
}

// reviewHasLines reports whether a summary counts any changed line.
func reviewHasLines(sum ReviewLineSummary) bool {
	return sum.Added+sum.Modified+sum.Removed > 0
}

// reviewDeltaText is "+a ~m -r" with zero parts left out; "" when nothing
// changed.
func reviewDeltaText(sum ReviewLineSummary) string {
	var parts []string
	if sum.Added > 0 {
		parts = append(parts, "+"+itoa(sum.Added))
	}
	if sum.Modified > 0 {
		parts = append(parts, "~"+itoa(sum.Modified))
	}
	if sum.Removed > 0 {
		parts = append(parts, "-"+itoa(sum.Removed))
	}
	return strings.Join(parts, " ")
}

// reviewDeltaTitle spells out the code count's symbols for its hover:
// "Lines of code: 43 added, 21 modified".
func reviewDeltaTitle(sum ReviewLineSummary, noise []ReviewNoiseFile) string {
	var parts []string
	if sum.Added > 0 {
		parts = append(parts, itoa(sum.Added)+" added")
	}
	if sum.Modified > 0 {
		parts = append(parts, itoa(sum.Modified)+" modified")
	}
	if sum.Removed > 0 {
		parts = append(parts, itoa(sum.Removed)+" removed")
	}
	prefix := "Changed lines: "
	if noiseLines(noise) > 0 {
		prefix = "Lines of code: "
	}
	return prefix + strings.Join(parts, ", ")
}

// reviewNoCodeLabel stands in for an empty code count.
func reviewNoCodeLabel(noise []ReviewNoiseFile) string {
	if noiseLines(noise) > 0 {
		return "no code changes"
	}
	return "no line changes"
}

func noiseLines(noise []ReviewNoiseFile) int {
	total := 0
	for _, f := range noise {
		total += f.Lines
	}
	return total
}

// reviewNoiseLabel states the left-out lines in words, naming the mix of
// file kinds: "21 lines in generated files", "9 lines in a lock file",
// "30 lines in generated and lock files". "" when no line is left out.
func reviewNoiseLabel(noise []ReviewNoiseFile) string {
	lines := noiseLines(noise)
	if lines == 0 {
		return ""
	}
	present := map[string]bool{}
	for _, f := range noise {
		if f.Lines > 0 {
			present[f.Kind] = true
		}
	}
	var adjectives []string
	for _, k := range noiseKindOrder {
		if present[k.kind] {
			adjectives = append(adjectives, k.adjective)
			delete(present, k.kind)
		}
	}
	if len(present) > 0 {
		adjectives = append(adjectives, "other")
	}
	if countNoiseWithLines(noise) == 1 {
		return pluralLines(lines) + " in a " + adjectives[0] + " file"
	}
	return pluralLines(lines) + " in " + joinAnd(adjectives) + " files"
}

// reviewNoiseTipFiles are the rows the hover over the left-out lines lists:
// files with changed lines, capped at noiseTipMaxFiles.
func reviewNoiseTipFiles(noise []ReviewNoiseFile) []ReviewNoiseFile {
	var out []ReviewNoiseFile
	for _, f := range noise {
		if f.Lines == 0 {
			continue
		}
		if len(out) == noiseTipMaxFiles {
			break
		}
		out = append(out, f)
	}
	return out
}

// reviewNoiseTipMore is how many files the hover leaves off after the cap.
func reviewNoiseTipMore(noise []ReviewNoiseFile) int {
	return countNoiseWithLines(noise) - len(reviewNoiseTipFiles(noise))
}

func countNoiseWithLines(noise []ReviewNoiseFile) int {
	n := 0
	for _, f := range noise {
		if f.Lines > 0 {
			n++
		}
	}
	return n
}

// joinAnd joins words as "a", "a and b", or "a, b and c".
func joinAnd(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}
