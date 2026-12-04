package ops

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Review data refuses text that Postgres cannot store
// (docs/design/2026-10-20-review-data-in-postgres.md, step 5): a NUL
// character, which neither jsonb nor a text column can hold, and anything
// that is not valid UTF-8 (raw invalid bytes, or a \u escape of a lone
// surrogate, which has no UTF-8 encoding). The review store refuses all
// three in what it is handed. At the API only a NUL is ever refused, with a plain 400:
// encoding/json turns invalid UTF-8 and lone surrogate escapes into U+FFFD
// as it decodes a request, so those arrive as U+FFFD and are stored so.

// ErrInvalidText is the refusal of text review data cannot store; the
// wrapped message names the field.
var ErrInvalidText = errors.New("invalid text")

// ErrCodeInvalidText is the API code for ErrInvalidText.
const ErrCodeInvalidText = "invalid_text"

// TextRefusal is the sentence of an ErrInvalidText refusal that names the
// field and what is wrong with it ("body cannot contain a NUL
// character"), without the prefixes callers wrapped it in, for a message a
// user reads.
func TextRefusal(err error) string {
	msg := err.Error()
	prefix := ErrInvalidText.Error() + ": "
	if i := strings.LastIndex(msg, prefix); i >= 0 {
		return msg[i+len(prefix):]
	}
	return msg
}

// ScrubString returns s with every NUL character and every byte that is not
// valid UTF-8 replaced by U+FFFD, for text review data takes from outside
// that it should keep rather than refuse (a GitHub pull request's title).
func ScrubString(s string) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	return strings.ReplaceAll(s, "\x00", "\uFFFD")
}

// CheckString refuses s, the value of field, when it holds a NUL character
// or is not valid UTF-8.
func CheckString(field, s string) error {
	if strings.IndexByte(s, 0) >= 0 {
		return fmt.Errorf("%w: %s cannot contain a NUL character", ErrInvalidText, field)
	}
	if !utf8.ValidString(s) {
		return fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidText, field)
	}
	return nil
}

// MaxTitleBytes caps a review title: a long subject line is well under it,
// and a title is printed on one line in every stack and list. Comments and
// stack descriptions are capped at 64 KiB (MaxBodyBytes and
// store.MaxDescriptionBytes).
const MaxTitleBytes = 500

// CheckTitle refuses a review title CheckString refuses, one with a line
// break (a title is one line: a newline in it would print as a row of its
// own in a stack or list), or one longer than MaxTitleBytes. Only the
// writes that set a title from a user check it (create, retitle, split,
// fold); a stored record with such a title still loads and saves, and the
// writes that take a title from elsewhere use ClampTitle.
func CheckTitle(title string) error {
	if err := CheckString("title", title); err != nil {
		return err
	}
	if strings.ContainsAny(title, "\r\n") {
		return fmt.Errorf("%w: title cannot contain a line break", ErrInvalidText)
	}
	if len(title) > MaxTitleBytes {
		return fmt.Errorf("%w: title is %d bytes long; a review title can be at most %d", ErrInvalidText, len(title), MaxTitleBytes)
	}
	return nil
}

// ClampTitle makes title one a review can store without refusing it, for
// the writes that take a title from elsewhere and must not fail on it (a
// GitHub pull request's, a revert's built from the reverted review's):
// NULs and invalid UTF-8 scrubbed (ScrubString), each line break made a
// space, and cut to MaxTitleBytes on a character boundary.
func ClampTitle(title string) string {
	title = ScrubString(title)
	title = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(title)
	if len(title) <= MaxTitleBytes {
		return title
	}
	cut := MaxTitleBytes
	for cut > 0 && !utf8.RuneStart(title[cut]) {
		cut--
	}
	return title[:cut]
}

// CheckOpText refuses an op, as the JSON document it is stored as, when a
// string in it (a key or a value) holds a NUL character or is not valid
// UTF-8. The error names the field, as a path from the op's top level
// ("body", "anchor.path").
func CheckOpText(op []byte) error {
	if !utf8.Valid(op) {
		return fmt.Errorf("%w: the op is not valid UTF-8", ErrInvalidText)
	}
	if !bytes.Contains(op, []byte(`\u`)) {
		// No escape: a NUL or a surrogate can only be written as one, and
		// a raw control character is not JSON.
		return nil
	}
	if path, bad := badEscape(op); bad != "" {
		if path == "" {
			path = "the op"
		}
		return fmt.Errorf("%w: %s %s", ErrInvalidText, path, bad)
	}
	return nil
}

// badEscape scans the JSON document doc for a string whose escapes Postgres
// refuses: \u0000, or a surrogate escape not paired high then low. It
// returns the field path of the first such string and what is wrong with
// it ("cannot contain a NUL character", "is not valid UTF-8"); bad is ""
// when there is none. doc must be valid UTF-8; a document that is not JSON
// is left to the parsers.
func badEscape(doc []byte) (path, bad string) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	var stack []frame
	for {
		start := dec.InputOffset()
		tok, err := dec.Token()
		if err != nil {
			return "", ""
		}
		end := dec.InputOffset()
		switch t := tok.(type) {
		case json.Delim:
			switch t {
			case '{':
				stack = append(stack, frame{object: true, expectKey: true})
			case '[':
				stack = append(stack, frame{})
			default:
				stack = stack[:len(stack)-1]
				valueDone(stack)
			}
			continue
		case string:
			raw := doc[start:end]
			// The token's bytes may carry the separator before it.
			if i := bytes.IndexByte(raw, '"'); i >= 0 {
				raw = raw[i:]
			}
			isKey := len(stack) > 0 && stack[len(stack)-1].object && stack[len(stack)-1].expectKey
			if isKey {
				stack[len(stack)-1].key = t
				stack[len(stack)-1].expectKey = false
			}
			if b := escapeProblem(raw); b != "" {
				return fieldPath(stack, isKey), b
			}
			if !isKey {
				valueDone(stack)
			}
		default:
			valueDone(stack)
		}
	}
}

// frame is one open object or array while badEscape walks a document.
type frame struct {
	object    bool
	expectKey bool
	key       string // the object's current key
	index     int    // the array's current index
}

// valueDone moves the innermost container past the value just read.
func valueDone(stack []frame) {
	if len(stack) == 0 {
		return
	}
	f := &stack[len(stack)-1]
	if f.object {
		f.expectKey = true
	} else {
		f.index++
	}
}

// fieldPath names the string just read: its key path, dotted, with array
// indexes in brackets. A bad key is named as a field name in its object.
func fieldPath(stack []frame, isKey bool) string {
	var b strings.Builder
	for i, f := range stack {
		if isKey && i == len(stack)-1 {
			break
		}
		if !f.object {
			b.WriteString("[" + strconv.Itoa(f.index) + "]")
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(f.key)
	}
	switch {
	case !isKey:
		return b.String()
	case b.Len() == 0:
		return "a field name"
	default:
		return "a field name in " + b.String()
	}
}

// escapeProblem checks the \u escapes of one JSON string literal, quotes
// included.
func escapeProblem(lit []byte) string {
	for i := 0; i < len(lit); i++ {
		if lit[i] != '\\' {
			continue
		}
		i++
		if i >= len(lit) || lit[i] != 'u' {
			continue
		}
		r, ok := hex4(lit[i+1:])
		if !ok {
			return ""
		}
		i += 4
		switch {
		case r == 0:
			return "cannot contain a NUL character"
		case r >= 0xDC00 && r <= 0xDFFF:
			return "is not valid UTF-8"
		case r >= 0xD800 && r <= 0xDBFF:
			if i+6 < len(lit) && lit[i+1] == '\\' && lit[i+2] == 'u' {
				if lo, ok := hex4(lit[i+3:]); ok && lo >= 0xDC00 && lo <= 0xDFFF {
					i += 6
					continue
				}
			}
			return "is not valid UTF-8"
		}
	}
	return ""
}

// hex4 reads four hex digits.
func hex4(b []byte) (rune, bool) {
	if len(b) < 4 {
		return 0, false
	}
	n, err := strconv.ParseUint(string(b[:4]), 16, 32)
	if err != nil {
		return 0, false
	}
	return rune(n), true
}
