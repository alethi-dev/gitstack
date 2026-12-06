// Package ulid owns shared ULID generation and validation.
package ulid

import (
	"crypto/rand"
	"regexp"
	"sync"
	"time"

	okulid "github.com/oklog/ulid/v2"
)

var ulidRe = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)

var (
	ulidMu   sync.Mutex
	ulidMono = okulid.Monotonic(rand.Reader, 0)
)

// New returns a fresh ULID string in canonical (uppercase) form.
func New() (string, error) {
	ulidMu.Lock()
	defer ulidMu.Unlock()
	u, err := okulid.New(okulid.Timestamp(time.Now()), ulidMono)
	if err != nil {
		return "", err
	}
	return u.String(), nil
}

// Valid returns true iff s is the canonical 26-char Crockford-base32 form.
func Valid(s string) bool {
	return ulidRe.MatchString(s)
}

// Time is the moment the ULID s was made, false when s is no ULID.
func Time(s string) (time.Time, bool) {
	if !Valid(s) {
		return time.Time{}, false
	}
	u, err := okulid.ParseStrict(s)
	if err != nil {
		return time.Time{}, false
	}
	return okulid.Time(u.Time()), true
}
