package checkagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// A finding's key is rule, path and a fingerprint of the flagged code
// (docs/design/2026-12-05-policy-star-checks.md, Findings): a dismissal
// applies to the key, so the same finding on a later push comes back
// dismissed, and a change to the flagged code makes a new finding. The
// line number is left out, so code moving down the file keeps its key.

// fileReader reads a file of the change's new version; ok false when
// there is none.
type fileReader func(ctx context.Context, path string) (content string, ok bool)

// maxFingerprintFile is the largest file read to place a finding.
const maxFingerprintFile = 1 << 20

// keyed is fs with keys, and each line checked against the file: a line
// past the file's end, or in a file the change does not have, is dropped
// to 0, and a line the flagged code is not on moves to where it is.
func keyed(ctx context.Context, fs []ModelFinding, read fileReader) []Finding {
	files := map[string][]string{}
	out := make([]Finding, 0, len(fs))
	for _, mf := range fs {
		f := Finding{Severity: mf.Severity, Path: strings.TrimSpace(mf.Path), Line: mf.Line,
			Message: mf.Message, Detail: mf.Detail}
		var lines []string
		if f.Path != "" {
			got, seen := files[f.Path]
			if !seen {
				if content, ok := read(ctx, f.Path); ok {
					got = strings.Split(content, "\n")
				}
				files[f.Path] = got
			}
			lines = got
		}
		code := normalize(mf.Code)
		fp := ""
		switch {
		case lines == nil:
			f.Line = 0
		case code != "" && strings.Contains(normalize(strings.Join(lines, "\n")), code):
			fp = code
			if at := lineOf(lines, mf.Code); at > 0 && (f.Line < 1 || f.Line > len(lines) ||
				!strings.Contains(normalize(lines[f.Line-1]), normalize(firstLine(mf.Code)))) {
				f.Line = at
			}
		case f.Line >= 1 && f.Line <= len(lines):
			fp = normalize(lines[f.Line-1])
		default:
			f.Line = 0
		}
		if fp == "" {
			fp = normalize(mf.Message)
		}
		f.Key = findingKey(mf.Rule, f.Path, fp)
		out = append(out, f)
	}
	return out
}

// findingKey is "<rule>:<path>:<fingerprint>", within MaxKeyBytes.
func findingKey(rule, path, code string) string {
	sum := sha256.Sum256([]byte(code))
	fp := hex.EncodeToString(sum[:6])
	rule = ruleName(rule)
	key := rule + ":" + path + ":" + fp
	if len(key) > MaxKeyBytes {
		p := sha256.Sum256([]byte(path))
		key = rule + ":" + hex.EncodeToString(p[:8]) + ":" + fp
	}
	return key
}

// ruleName is rule as a short lowercase name: letters, digits, '.', '_'
// and '-' only, at most 40 bytes, "finding" when nothing is left.
func ruleName(rule string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(rule)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 40 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "finding"
	}
	return out
}

// normalize is s with each run of whitespace one space, trimmed, so a
// reindent keeps the fingerprint.
func normalize(s string) string { return strings.Join(strings.Fields(s), " ") }

// firstLine is code's first line that is not blank.
func firstLine(code string) string {
	for _, l := range strings.Split(code, "\n") {
		if strings.TrimSpace(l) != "" {
			return l
		}
	}
	return ""
}

// lineOf is the 1-based line where code's first line is, 0 when none is.
func lineOf(lines []string, code string) int {
	first := normalize(firstLine(code))
	if first == "" {
		return 0
	}
	for i, l := range lines {
		if strings.Contains(normalize(l), first) {
			return i + 1
		}
	}
	return 0
}
