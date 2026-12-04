// Package searchmatch is the global search's text matcher. It ignores case,
// treats separators (space, - _ / . ) as one, and accepts a query's words in
// any order, so "sse demo" finds sse-demo, "nav search" finds nav_search.go,
// and "billing proration" finds "proration: billing". For paths it also
// matches the query's letters in order (fuzzy), the way an editor's file
// finder does. It reports the byte ranges of a text to mark.
package searchmatch

import (
	"sort"
	"strconv"
	"strings"
)

// Kind is how well a text matched; a higher Kind is a better match.
type Kind int

const (
	// None is no match.
	None Kind = iota
	// Fuzzy: the query's letters appear in order (paths only).
	Fuzzy
	// Words: every word of the query appears, in any order.
	Words
	// Phrase: the whole query appears as one run.
	Phrase
)

// fuzzyMin is the shortest query, in bytes without separators, that
// matches fuzzily; shorter ones would match nearly every path.
const fuzzyMin = 3

// Query is a parsed search query.
type Query struct {
	// phrase is the query folded (see Fold), with separator runs
	// collapsed to one space and trimmed.
	phrase string
	words  []string
	// letters is phrase without its spaces, what a fuzzy match looks for.
	letters string
}

// New parses q. A query of separators alone is empty and matches nothing.
func New(q string) Query {
	phrase := strings.Join(strings.Fields(Fold(q)), " ")
	return Query{
		phrase:  phrase,
		words:   strings.Fields(phrase),
		letters: strings.ReplaceAll(phrase, " ", ""),
	}
}

// Empty reports whether the query has nothing to match.
func (q Query) Empty() bool { return q.phrase == "" }

// isSep reports whether c separates words.
func isSep(c byte) bool {
	switch c {
	case ' ', '\t', '-', '_', '/', '.':
		return true
	}
	return false
}

// Fold lowercases s and turns each separator into a space. Separators are
// ASCII, so when lowercasing keeps s's byte length (always, for ASCII) the
// folded text's offsets are s's own.
func Fold(s string) string {
	b := []byte(strings.ToLower(s))
	for i, c := range b {
		if isSep(c) {
			b[i] = ' '
		}
	}
	return string(b)
}

// Equal reports whether folded (a Fold result) is the query, separators
// aside: "sse demo" equals "SSE-demo".
func (q Query) Equal(folded string) bool {
	return strings.Join(strings.Fields(folded), " ") == q.phrase
}

// HasPrefix reports whether folded starts with the query.
func (q Query) HasPrefix(folded string) bool { return strings.HasPrefix(folded, q.phrase) }

// Match reports how folded (a Fold result) matches: Phrase, then Words,
// then, when fuzzy is set, Fuzzy.
func (q Query) Match(folded string, fuzzy bool) Kind {
	switch {
	case q.phrase == "":
		return None
	case strings.Contains(folded, q.phrase):
		return Phrase
	case len(q.words) > 1 && q.allWords(folded):
		return Words
	case fuzzy && len(q.letters) >= fuzzyMin && q.hasLetters(folded):
		return Fuzzy
	}
	return None
}

// Find returns where in folded the query first matches and how long the
// match is: the whole query, else the earliest of its words; at is -1
// when nothing does.
func (q Query) Find(folded string) (at, n int) {
	if q.phrase == "" {
		return -1, 0
	}
	if at := strings.Index(folded, q.phrase); at >= 0 {
		return at, len(q.phrase)
	}
	at = -1
	for _, w := range q.words {
		if i := strings.Index(folded, w); i >= 0 && (at < 0 || i < at) {
			at, n = i, len(w)
		}
	}
	return at, n
}

func (q Query) allWords(folded string) bool {
	for _, w := range q.words {
		if !strings.Contains(folded, w) {
			return false
		}
	}
	return true
}

// hasLetters reports whether the query's letters all appear in folded, in
// order. It allocates nothing, since every path that matches no better is
// checked on each keystroke.
func (q Query) hasLetters(folded string) bool {
	j := 0
	for i := 0; i < len(q.letters); i++ {
		k := strings.IndexByte(folded[j:], q.letters[i])
		if k < 0 {
			return false
		}
		j += k + 1
	}
	return len(q.letters) > 0
}

// fuzzyBest places the query's letters in path (its Fold is folded) where
// they score best, and returns the offsets; nil when they do not all
// appear. A letter scores its bonus, plus 2 for following the letter
// before it, so "nsh" lands on nav_search_handler's n, s, and h rather
// than the first h it meets.
func (q Query) fuzzyBest(path, folded string) []int {
	m, n := len(q.letters), len(folded)
	if !q.hasLetters(folded) {
		return nil
	}
	bonus := q.bonus(path, folded)
	const none = -1 << 30
	score := make([][]int, m)
	from := make([][]int, m)
	for i := range m {
		score[i] = make([]int, n)
		from[i] = make([]int, n)
		// best is the best score[i-1][k] over k < j-1, at bestAt.
		best, bestAt := none, -1
		for j := range n {
			score[i][j] = none
			if i > 0 && j >= 2 && score[i-1][j-2] > best {
				best, bestAt = score[i-1][j-2], j-2
			}
			if folded[j] != q.letters[i] {
				continue
			}
			if i == 0 {
				score[i][j], from[i][j] = bonus(j), -1
				continue
			}
			prev, at := best, bestAt
			if j >= 1 && score[i-1][j-1] != none && score[i-1][j-1]+2 > prev {
				prev, at = score[i-1][j-1]+2, j-1
			}
			if prev == none {
				continue
			}
			score[i][j], from[i][j] = prev+bonus(j), at
		}
	}
	end := -1
	for j := range n {
		if score[m-1][j] != none && (end < 0 || score[m-1][j] > score[m-1][end]) {
			end = j
		}
	}
	if end < 0 {
		return nil
	}
	at := make([]int, m)
	for i, j := m-1, end; i >= 0; i-- {
		at[i] = j
		j = from[i][j]
	}
	return at
}

// FuzzyScore rates a fuzzy match of path (its Fold is folded); higher is
// better. It only orders Fuzzy matches. It scores as fuzzyBest does but
// keeps two rows of the table, since ranking scores every fuzzy hit.
func (q Query) FuzzyScore(path, folded string) int {
	m, n := len(q.letters), len(folded)
	if m == 0 {
		return 0
	}
	bonus := q.bonus(path, folded)
	const none = -1 << 30
	prev, cur := make([]int, n), make([]int, n)
	for i := range m {
		best := none
		for j := range n {
			cur[j] = none
			if i > 0 && j >= 2 {
				best = max(best, prev[j-2])
			}
			if folded[j] != q.letters[i] {
				continue
			}
			if i == 0 {
				cur[j] = bonus(j)
				continue
			}
			p := best
			if j >= 1 && prev[j-1] != none {
				p = max(p, prev[j-1]+2)
			}
			if p != none {
				cur[j] = p + bonus(j)
			}
		}
		prev, cur = cur, prev
	}
	out := 0
	for _, v := range prev {
		out = max(out, v)
	}
	return out
}

// bonus returns what a letter of a fuzzy match scores at each offset of
// path (its Fold is folded): 3 for starting a word (after a separator or
// at a camel-case hump), 1 for sitting in the file name.
func (q Query) bonus(path, folded string) func(j int) int {
	base := strings.LastIndexByte(path, '/') + 1
	sameLen := len(path) == len(folded)
	return func(j int) int {
		b := 0
		if j == 0 || folded[j-1] == ' ' || (sameLen && isUpper(path[j]) && !isUpper(path[j-1])) {
			b += 3
		}
		if j >= base {
			b++
		}
		return b
	}
}

func isUpper(c byte) bool { return 'A' <= c && c <= 'Z' }

// Ranges returns the byte ranges [start, end) where text matches the
// query, merged and in order: the
// whole query, else each word found, else (for a path) the fuzzy letters.
// A path marks its last occurrence, the one in the file name. It returns
// nil when lowercasing changed text's byte length (some non-ASCII), since
// folded offsets would not map onto text.
func (q Query) Ranges(text string, path bool) [][2]int {
	folded := Fold(text)
	if q.phrase == "" || len(folded) != len(text) {
		return nil
	}
	find := strings.Index
	if path {
		find = strings.LastIndex
	}
	if at := find(folded, q.phrase); at >= 0 {
		return [][2]int{{at, at + len(q.phrase)}}
	}
	var out [][2]int
	for _, w := range q.words {
		if at := find(folded, w); at >= 0 {
			out = append(out, [2]int{at, at + len(w)})
		}
	}
	if len(out) == 0 && path && len(q.letters) >= fuzzyMin {
		for _, p := range q.fuzzyBest(text, folded) {
			out = append(out, [2]int{p, p + 1})
		}
	}
	return merge(out)
}

func merge(rs [][2]int) [][2]int {
	if len(rs) < 2 {
		return rs
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i][0] < rs[j][0] })
	out := rs[:1]
	for _, r := range rs[1:] {
		last := &out[len(out)-1]
		if r[0] <= last[1] {
			last[1] = max(last[1], r[1])
			continue
		}
		out = append(out, r)
	}
	return out
}

// SplitLine splits a "path:line" query into the path and its line, a
// positive number; any other query comes back whole with line 0.
func SplitLine(q string) (string, int) {
	i := strings.LastIndexByte(q, ':')
	if i <= 0 {
		return q, 0
	}
	digits := q[i+1:]
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return q, 0
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return q, 0
	}
	return q[:i], n
}
