package clihandshake

import (
	"crypto/rand"
	"crypto/subtle"
	"strings"
)

// userCodeAlphabet is RFC 8628's suggested user code alphabet: consonants
// only, so a code never spells a word, and none of the letters people
// confuse with digits (no vowels, so no O or I; no Y).
const userCodeAlphabet = "BCDFGHJKLMNPQRSTVWXZ"

// UserCodeLen is the number of characters in a user code: 20^8, about 34
// bits, against MaxWrongCodes guesses per login.
const UserCodeLen = 8

// MaxWrongCodes is how many wrong codes the confirm page takes for one
// login; the last of them locks it.
const MaxWrongCodes = 5

// newUserCode mints a random user code, shown as XXXX-XXXX.
func newUserCode() (string, error) {
	// 240 is the largest multiple of 20 a byte holds; bytes at or above
	// it are dropped so every letter is equally likely.
	const limit = 256 - 256%len(userCodeAlphabet)
	out := make([]byte, 0, UserCodeLen+1)
	buf := make([]byte, 16)
	for len(out) < UserCodeLen+1 {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if int(b) >= limit || len(out) == UserCodeLen+1 {
				continue
			}
			if len(out) == UserCodeLen/2 {
				out = append(out, '-')
			}
			out = append(out, userCodeAlphabet[int(b)%len(userCodeAlphabet)])
		}
	}
	return string(out), nil
}

// normalizeUserCode is a typed code as the store compares it: upper case,
// without the hyphen and spaces people type or paste around it.
func normalizeUserCode(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == ' ' || r == '\t':
			return -1
		case r >= 'a' && r <= 'z':
			return r - 'a' + 'A'
		}
		return r
	}, s)
}

// codeMatches reports whether typed is the code want, in constant time. A
// login without a code matches nothing.
func codeMatches(want, typed string) bool {
	w := normalizeUserCode(want)
	if w == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(w), []byte(normalizeUserCode(typed))) == 1
}
