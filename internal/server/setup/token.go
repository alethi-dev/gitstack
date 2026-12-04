// Package setup is the first-boot setup wizard's claim on a server with no
// users (docs/design/2026-11-11-setup-wizard.md): the setup token, which
// proves the person at /setup can read the server's log or set its env.
package setup

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"fmt"
	"strings"
)

// Token is the setup token: GITSTACK_SETUP_TOKEN when set, else one made
// at boot and printed to the log. It is kept in memory only, so a restart
// while the server has no users prints a new one.
type Token struct {
	digest [32]byte
	// FromEnv is true when GITSTACK_SETUP_TOKEN set it, so boot does not
	// print it.
	FromEnv bool
	// Value is the token, for boot to print; "" when FromEnv.
	Value string
	// Refused says why GITSTACK_SETUP_TOKEN cannot be the token (too short
	// to stand against guessing), "" when it can: the token then matches
	// nothing, so setup is refused until it is fixed, while the server
	// serves everything else. Boot logs it as an error only while the
	// server has no users; once one exists the token is never read.
	Refused string
}

// tokenEncoding is lowercase base32 without padding: no characters a
// person could misread when copying from a terminal, and none a URL or a
// form needs to escape.
var tokenEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// MinTokenLen is the shortest GITSTACK_SETUP_TOKEN the server takes. The
// token holds the whole claim on a new server (whoever enters it makes the
// first admin), so a short one could be guessed; the token the server
// makes is this long, 160 random bits, and `openssl rand -hex 32` makes 64
// characters.
const MinTokenLen = 32

// CheckEnvToken reports why env, GITSTACK_SETUP_TOKEN's value, cannot be
// the setup token: nil when it can or is unset. The error never quotes it.
func CheckEnvToken(env string) error {
	if env = strings.TrimSpace(env); env != "" && len(env) < MinTokenLen {
		return fmt.Errorf("GITSTACK_SETUP_TOKEN is shorter than %d characters, short enough to guess, and whoever enters it makes the first admin: set a longer one (openssl rand -hex 32) or unset it and the server makes one", MinTokenLen)
	}
	return nil
}

// NewToken is the server's setup token: env's when set, else a new random
// one. An env value CheckEnvToken refuses makes a Refused token, which
// matches nothing: the server starts, and its setup is refused.
func NewToken(env string) (*Token, error) {
	if err := CheckEnvToken(env); err != nil {
		return &Token{FromEnv: true, Refused: err.Error()}, nil
	}
	if env = strings.TrimSpace(env); env != "" {
		return &Token{digest: sha256.Sum256([]byte(env)), FromEnv: true}, nil
	}
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	v := strings.ToLower(tokenEncoding.EncodeToString(buf))
	return &Token{digest: sha256.Sum256([]byte(v)), Value: v}, nil
}

// Matches reports whether s is the token, in constant time. Surrounding
// space a paste carries is ignored.
func (t *Token) Matches(s string) bool {
	if t.Refused != "" {
		return false
	}
	d := sha256.Sum256([]byte(strings.TrimSpace(s)))
	return subtle.ConstantTimeCompare(d[:], t.digest[:]) == 1
}
