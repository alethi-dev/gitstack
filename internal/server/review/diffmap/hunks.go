package diffmap

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strconv"
)

// Hunk is one @@ block from git diff output.
type Hunk struct {
	OldStart int
	OldCount int
	NewStart int
	NewCount int
}

// hunkHeaderRe matches "@@ -X[,Y] +A[,B] @@" lines exactly. Counts default to
// 1 when omitted.
var hunkHeaderRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ParseHunks parses git diff --unified=0 output into a slice of Hunks. Lines
// that aren't @@ headers are ignored, including diff metadata ("diff --git",
// "index", "--- a/...", "+++ b/...") and the +/-/' '-prefixed content lines.
func ParseHunks(diff []byte) ([]Hunk, error) {
	var out []Hunk
	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.HasPrefix(line, []byte("@@")) {
			continue
		}
		m := hunkHeaderRe.FindSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("malformed hunk header: %q", line)
		}
		h := Hunk{OldCount: 1, NewCount: 1}
		h.OldStart, _ = strconv.Atoi(string(m[1]))
		if len(m[2]) > 0 {
			h.OldCount, _ = strconv.Atoi(string(m[2]))
		}
		h.NewStart, _ = strconv.Atoi(string(m[3]))
		if len(m[4]) > 0 {
			h.NewCount, _ = strconv.Atoi(string(m[4]))
		}
		out = append(out, h)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan diff: %w", err)
	}
	return out, nil
}
