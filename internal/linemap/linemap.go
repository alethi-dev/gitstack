// Package linemap follows a range of lines from one version of a file to
// another, for code browser links (#L10-L14@<commit>) whose lines have
// moved since the link was made.
//
// A range follows only when its lines are unchanged. The two versions are
// diffed line by line: lines the diff keeps map to their new positions, and
// a range whose every line was kept, still adjacent, has moved. A range the
// diff does not keep (it was cut and pasted elsewhere) is found by an exact
// copy of its lines that appears exactly once in the new version. Anything
// else (an edited, deleted or duplicated range) does not follow; Locate
// then says where the range's code is now and which of those lines are
// new, so the page can show what changed.
package linemap

import (
	"bytes"
	"time"

	"github.com/sergi/go-diff/diffmatchpatch"
)

// Range is an inclusive range of 1-based line numbers.
type Range struct {
	Start, End int
}

// diffTimeout bounds the diff. Past it the diff gives up on a minimal
// answer and reports the rest as changed, which can only make a range
// fall back to the unique-copy search or not follow.
const diffTimeout = 500 * time.Millisecond

// Map returns where the lines r of old are in new, and whether they were
// found there unchanged.
func Map(old, new []byte, r Range) (Range, bool) {
	a, b := splitLines(old), splitLines(new)
	if r.Start < 1 || r.End < r.Start || r.End > len(a) {
		return Range{}, false
	}
	if got, ok := byDiff(a, b, r); ok {
		return got, true
	}
	return uniqueCopy(a, b, r)
}

// splitLines splits a file into lines the way the code browser numbers
// them: a final newline ends the last line rather than starting another.
func splitLines(data []byte) [][]byte {
	if len(data) == 0 {
		return nil
	}
	lines := bytes.Split(data, []byte("\n"))
	if len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// lineDiff diffs a and b line by line, or reports false when they hold
// more distinct lines than the diff can tell apart.
func lineDiff(a, b [][]byte) ([]diffmatchpatch.Diff, bool) {
	ra, rb, ok := encode(a, b)
	if !ok {
		return nil, false
	}
	dmp := diffmatchpatch.New()
	dmp.DiffTimeout = diffTimeout
	return dmp.DiffMainRunes(ra, rb, false), true
}

// byDiff maps r through a line diff of a and b.
func byDiff(a, b [][]byte, r Range) (Range, bool) {
	diffs, ok := lineDiff(a, b)
	if !ok {
		return Range{}, false
	}
	// newAt[i] is the new line (0-based) the diff keeps old line i as, or
	// -1 where it deletes it.
	newAt := make([]int, len(a))
	i, j := 0, 0
	for _, d := range diffs {
		n := len([]rune(d.Text))
		switch d.Type {
		case diffmatchpatch.DiffEqual:
			for k := range n {
				newAt[i+k] = j + k
			}
			i += n
			j += n
		case diffmatchpatch.DiffDelete:
			for k := range n {
				newAt[i+k] = -1
			}
			i += n
		case diffmatchpatch.DiffInsert:
			j += n
		}
	}
	first := newAt[r.Start-1]
	if first < 0 {
		return Range{}, false
	}
	for k := r.Start; k < r.End; k++ {
		if newAt[k] != first+(k-r.Start+1) {
			return Range{}, false
		}
	}
	return Range{Start: first + 1, End: first + 1 + r.End - r.Start}, true
}

// encode gives each distinct line one rune, the same in both files, so the
// diff compares whole lines. Runes skip the UTF-16 surrogate block, which
// is not valid in a string and would collapse to one replacement rune
// when the diff turns runes into text and back. ok is false when the
// files hold more distinct lines than there are runes.
func encode(a, b [][]byte) (ra, rb []rune, ok bool) {
	ids := make(map[string]rune, len(a)+len(b))
	next := rune(0)
	runeOf := func(line []byte) rune {
		if id, ok := ids[string(line)]; ok {
			return id
		}
		id := next
		next++
		if next == 0xD800 {
			next = 0xE000
		}
		ids[string(line)] = id
		return id
	}
	ra = make([]rune, len(a))
	for k, l := range a {
		ra[k] = runeOf(l)
	}
	rb = make([]rune, len(b))
	for k, l := range b {
		rb[k] = runeOf(l)
	}
	return ra, rb, next <= 0x10FFFF+1
}

// uniqueCopy finds r's lines, unchanged and in order, at exactly one place
// in b. Blank ranges never follow this way: they say nothing about where
// they went.
func uniqueCopy(a, b [][]byte, r Range) (Range, bool) {
	want := a[r.Start-1 : r.End]
	blank := true
	for _, l := range want {
		if len(bytes.TrimSpace(l)) > 0 {
			blank = false
			break
		}
	}
	if blank {
		return Range{}, false
	}
	found := -1
	for at := 0; at+len(want) <= len(b); at++ {
		if !sameLines(b[at:at+len(want)], want) {
			continue
		}
		if found >= 0 {
			return Range{}, false
		}
		found = at
	}
	if found < 0 {
		return Range{}, false
	}
	return Range{Start: found + 1, End: found + len(want)}, true
}

func sameLines(x, y [][]byte) bool {
	for k := range x {
		if !bytes.Equal(x[k], y[k]) {
			return false
		}
	}
	return true
}

// Locate finds where the lines r of old went in new when they did not
// come through unchanged: the stretch of new that holds what is left of
// them and whatever replaced or was added among them, and the lines of
// that stretch that are not one of r's lines unchanged. ok is false when
// nothing of the range is left in new, and when the stretch grew too far
// past the range to say it is the same code.
func Locate(old, new []byte, r Range) (at Range, changed []int, ok bool) {
	a, b := splitLines(old), splitLines(new)
	if r.Start < 1 || r.End < r.Start || r.End > len(a) {
		return Range{}, nil, false
	}
	diffs, ok := lineDiff(a, b)
	if !ok {
		return Range{}, nil, false
	}
	s, e := r.Start-1, r.End-1 // the range, 0-based on old
	first, last := -1, -1      // the stretch, 0-based on new
	take := func(n int) {
		if first < 0 || n < first {
			first = n
		}
		if n > last {
			last = n
		}
	}
	i, j := 0, 0
	// A change block is a run of deletes and inserts between kept lines:
	// it replaced old lines i0..i-1 with new lines j0..j-1.
	i0, j0 := 0, 0
	inBlock := false
	closeBlock := func() {
		if !inBlock {
			return
		}
		inBlock = false
		// The block belongs to the range when it replaced some of the
		// range's lines, or added lines between two of them.
		touches := (i > i0 && i0 <= e && i-1 >= s) || (i == i0 && i0 > s && i0 <= e)
		if !touches {
			return
		}
		// Where the range starts or ends inside the block, its new lines
		// pair with the old ones in order: the range takes as many as it
		// had there, and lines added past that (code written after the
		// edited line, say) are not the linked code.
		lo, hi := j0, j-1
		if i0 < s {
			lo = j0 + (s - i0)
		}
		if i > i0 && i-1 >= e {
			hi = min(hi, j0+(e-i0))
		}
		for n := lo; n <= hi; n++ {
			take(n)
			changed = append(changed, n+1)
		}
	}
	for _, d := range diffs {
		n := len([]rune(d.Text))
		if d.Type == diffmatchpatch.DiffEqual {
			closeBlock()
			for k := range n {
				if i+k >= s && i+k <= e {
					take(j + k)
				}
			}
			i += n
			j += n
			continue
		}
		if !inBlock {
			inBlock, i0, j0 = true, i, j
		}
		if d.Type == diffmatchpatch.DiffDelete {
			i += n
		} else {
			j += n
		}
	}
	closeBlock()
	if first < 0 {
		return Range{}, nil, false
	}
	at = Range{Start: first + 1, End: last + 1}
	if size := r.End - r.Start + 1; at.End-at.Start+1 > maxGrowth*size+maxGrowthLines {
		return Range{}, nil, false
	}
	return at, changed, true
}

// A located stretch may be at most maxGrowth times the range's size plus
// maxGrowthLines: an edited function grows, but a stretch far past that is
// a rewrite (or a diff that gave up), not the linked code.
const (
	maxGrowth      = 4
	maxGrowthLines = 40
)
