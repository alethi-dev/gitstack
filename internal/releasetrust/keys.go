// Package releasetrust decides which GitStack releases to trust. gs update
// and the server's update check both go through it
// (docs/design/2026-11-01-releases.md, "Root key and the key list"):
//
//  1. The root public key and the key list current at build time are
//     compiled in (package release).
//  2. Key lists published with releases are read, and the one with the
//     highest version whose signature verifies against the root key is
//     kept. A list older than the compiled-in one, or than the highest the
//     caller has seen, is refused, so an old list cannot be brought back.
//  3. A release is trusted only when its checksums file carries a
//     signature from a key on that list.
//
// A root key or key list that does not verify refuses every release.
package releasetrust

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"aead.dev/minisign"

	"github.com/alethi-dev/gitstack/release"
)

// KeyList is a verified key list: the minisign public keys that sign
// release checksums, under a version that only goes up.
type KeyList struct {
	Version int
	keys    []minisign.PublicKey
}

// Keys returns the list's public keys as minisign key lines.
func (l KeyList) Keys() []string {
	out := make([]string, len(l.keys))
	for i, k := range l.keys {
		out[i] = k.String()
	}
	return out
}

// keyListFile is keys.json. Fields it does not know are ignored, so a
// later list can add some without old gs refusing it.
type keyListFile struct {
	Version     int      `json:"version"`
	SigningKeys []string `json:"signing_keys"`
}

// ParseKeyList reads a keys.json body. It does not check a signature; Trust
// does. A list must have a version of at least 1 and at least one key, so
// the placeholder (version 0, no keys) is refused.
func ParseKeyList(body []byte) (KeyList, error) {
	var f keyListFile
	if err := json.Unmarshal(body, &f); err != nil {
		return KeyList{}, fmt.Errorf("key list: %w", err)
	}
	if f.Version < 1 {
		return KeyList{}, fmt.Errorf("key list: version %d, want 1 or more", f.Version)
	}
	if len(f.SigningKeys) == 0 {
		return KeyList{}, errors.New("key list: no signing keys")
	}
	l := KeyList{Version: f.Version}
	for _, line := range f.SigningKeys {
		k, err := ParsePublicKey(line)
		if err != nil {
			return KeyList{}, fmt.Errorf("key list: %w", err)
		}
		l.keys = append(l.keys, k)
	}
	return l, nil
}

// ParsePublicKey reads a minisign public key: the key line alone, or a
// minisign.pub file (an "untrusted comment:" line, then the key line).
func ParsePublicKey(s string) (minisign.PublicKey, error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")), "\n")
	switch {
	case len(lines) == 2 && strings.HasPrefix(lines[0], "untrusted comment:"):
		s = lines[1]
	case len(lines) == 1:
		s = lines[0]
	default:
		return minisign.PublicKey{}, errors.New("not a minisign public key")
	}
	var k minisign.PublicKey
	if err := k.UnmarshalText([]byte(strings.TrimSpace(s))); err != nil {
		return minisign.PublicKey{}, fmt.Errorf("not a minisign public key: %w", err)
	}
	return k, nil
}

// Verify checks that sig is a minisign signature over msg by one of the
// list's keys.
func (l KeyList) Verify(msg, sig []byte) error {
	for _, k := range l.keys {
		if minisign.Verify(k, msg, sig) {
			return nil
		}
	}
	return fmt.Errorf("the signature is not from a key on release key list %d", l.Version)
}

// SignedList is a key list as published: keys.json and keys.json.minisig.
type SignedList struct {
	Body []byte
	Sig  []byte
}

// Trust is the compiled-in trust: the root key and the floor key list.
type Trust struct {
	root  minisign.PublicKey
	floor KeyList
	// signed is the floor as signed, for callers that store the list they
	// use.
	signed SignedList
	// err says why nothing is trusted (the placeholder root key or list).
	err error
}

// NewTrust is the trust a root public key file and a signed floor list
// give. A root key that does not parse, or a floor list it did not sign,
// gives a Trust that refuses everything.
func NewTrust(rootFile string, floor SignedList) Trust {
	root, err := ParsePublicKey(rootFile)
	if err != nil {
		return Trust{err: fmt.Errorf("this build has no release root key (%v), so it trusts no release", err)}
	}
	t := Trust{root: root}
	l, err := t.Open(floor)
	if err != nil {
		return Trust{err: fmt.Errorf("this build's own release key list does not verify (%v), so it trusts no release", err)}
	}
	t.floor, t.signed = l, floor
	return t
}

var compiled = sync.OnceValue(func() Trust {
	return NewTrust(release.RootKey, SignedList{Body: release.KeyList, Sig: release.KeyListSig})
})

// Compiled is the trust compiled into this binary (package release).
func Compiled() Trust { return compiled() }

// errNoTrust is the zero Trust's refusal.
var errNoTrust = errors.New("no release trust was set up, so no release is trusted")

// Err is non-nil when the trust refuses every release, saying why. The
// zero Trust refuses too.
func (t Trust) Err() error {
	if t.err == nil && t.floor.Version == 0 {
		return errNoTrust
	}
	return t.err
}

// Floor is the compiled-in key list.
func (t Trust) Floor() KeyList { return t.floor }

// Open verifies a published key list against the root key and parses it.
// It does not compare versions; Newest does.
func (t Trust) Open(s SignedList) (KeyList, error) {
	if !minisign.Verify(t.root, s.Body, s.Sig) {
		return KeyList{}, errors.New("key list: the signature is not the root key's")
	}
	return ParseKeyList(s.Body)
}

// Newest picks the key list to trust releases with: the highest version
// among the compiled-in list and the candidates whose signature verifies
// against the root key. Candidates that do not verify are skipped. It
// refuses when that version is below seen, the highest version the caller
// has trusted before: someone holding the release repo cannot make a gs go
// back to an older list by hiding the newer one.
//
// It returns the list and its signed form, which a caller stores to
// remember the version it has seen.
func (t Trust) Newest(seen int, candidates ...SignedList) (KeyList, SignedList, error) {
	if err := t.Err(); err != nil {
		return KeyList{}, SignedList{}, err
	}
	best, bestSigned := t.floor, t.signed
	for _, c := range candidates {
		l, err := t.Open(c)
		if err != nil || l.Version <= best.Version {
			continue
		}
		best, bestSigned = l, c
	}
	if best.Version < seen {
		return KeyList{}, SignedList{}, fmt.Errorf("the newest release key list found is version %d, "+
			"but this gs has trusted version %d before; refusing an older list", best.Version, seen)
	}
	return best, bestSigned, nil
}
