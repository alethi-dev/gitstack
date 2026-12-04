package socket

import (
	"bytes"
	"regexp"
)

// normalizeSliceDiff rewrites raw `git diff` output into a rebase-stable form
// so that byte equality is a rebase-stable NECESSARY signal for content
// equality; it is not sufficient (identical hunk bodies at different offsets
// normalize equal), so Classify confirms equality via
// TreeOracle.ReplayedTreeMatches before reporting a rebase. Raw diff bytes
// embed two
// artifacts of the underlying commits that change under a clean rebase even
// when the patch content is identical:
//
//   - "index <old>..<new> [<mode>]" header lines carry blob SHAs resolved
//     against the base tree
//   - "@@ -198,6 +198,7 @@ <section>" hunk headers carry absolute start line
//     numbers, plus a section heading resolved against the base tree
//
// Normalization drops exactly those and nothing else:
//
//   - Hunk headers keep the line counts but lose the start offsets and the
//     trailing section text. Counts are kept so hunk partitioning still
//     distinguishes genuinely different patches. An omitted count means 1
//     and is normalized to an explicit 1.
//   - index lines are stripped for text diffs. For binary diffs (the section
//     body is a "Binary files ... differ" line; SliceDiff does not pass
//     --binary, so no payload follows) the blob pair is the only content
//     signal, so the index line is kept: a real binary revision must not
//     compare equal. The conservative flip side is that a binary whose base
//     blob was rewritten by a lower review compares unequal even if this
//     slice's change to it is content-identical.
//   - Content lines (context, +, -), "diff --git" lines, mode lines, and
//     "\ No newline at end of file" markers pass through byte-exact.
//     Whitespace stays significant.
//
// Rename and copy headers cannot appear because SliceDiff passes --no-renames.
func normalizeSliceDiff(raw []byte) []byte {
	lines := splitLinesKeepNL(raw)
	var out bytes.Buffer
	out.Grow(len(raw))
	for i, line := range lines {
		trimmed := bytes.TrimSuffix(line, []byte("\n"))
		if m := hunkHeaderRe.FindSubmatch(trimmed); m != nil {
			oldCount, newCount := []byte("1"), []byte("1")
			if m[1] != nil {
				oldCount = m[1]
			}
			if m[2] != nil {
				newCount = m[2]
			}
			out.WriteString("@@ -,")
			out.Write(oldCount)
			out.WriteString(" +,")
			out.Write(newCount)
			out.WriteString(" @@\n")
			continue
		}
		if indexLineRe.Match(trimmed) {
			// Keep the index line only when the file section is a binary
			// diff, i.e. the next line is the "Binary files ... differ"
			// marker. Text diffs continue with ---/+++ headers instead.
			if i+1 < len(lines) && bytes.HasPrefix(lines[i+1], []byte("Binary files ")) {
				out.Write(line)
			}
			continue
		}
		out.Write(line)
	}
	return out.Bytes()
}

var (
	// Hunk body lines always start with ' ', '+', '-', or '\', so a line
	// matching either pattern below at column 0 can only be a header line.
	hunkHeaderRe = regexp.MustCompile(`^@@ -(?:\d+)(?:,(\d+))? \+(?:\d+)(?:,(\d+))? @@`)
	indexLineRe  = regexp.MustCompile(`^index [0-9a-f]+\.\.[0-9a-f]+( [0-7]{6})?$`)
)

// splitLinesKeepNL splits b into lines, each retaining its trailing newline
// if present. A final line without a newline is returned as-is.
func splitLinesKeepNL(b []byte) [][]byte {
	var lines [][]byte
	for len(b) > 0 {
		i := bytes.IndexByte(b, '\n')
		if i < 0 {
			lines = append(lines, b)
			break
		}
		lines = append(lines, b[:i+1])
		b = b[i+1:]
	}
	return lines
}
