package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/releasetrust"
	"github.com/alethi-dev/gitstack/internal/releasetrust/releasetest"
)

func TestKeys(t *testing.T) {
	root, signer, other := releasetest.NewKey(t), releasetest.NewKey(t), releasetest.NewKey(t)
	trust := releasetest.Trust(t, root, releasetest.List(t, root, 2, other, signer))
	if l, err := Keys(trust, signer.File()); err != nil || l.Version != 2 {
		t.Fatalf("Keys = %d, %v; want list 2", l.Version, err)
	}
	only := releasetest.Trust(t, root, releasetest.List(t, root, 3, other))
	for name, c := range map[string]struct {
		trust releasetrust.Trust
		key   string
	}{
		"list without the signing key": {only, signer.File()},
		"no signing key":               {trust, "untrusted comment: PLACEHOLDER\nPLACEHOLDER\n"},
		"no trust":                     {releasetrust.Trust{}, signer.File()},
		"wrong root":                   {releasetrust.NewTrust(other.File(), releasetest.List(t, root, 2, signer)), signer.File()},
	} {
		if _, err := Keys(c.trust, c.key); err == nil {
			t.Errorf("Keys(%s) = nil; want a refusal", name)
		}
	}
}

// The committed key list is checked like any other: while release/ holds
// the placeholders, keys refuses, so the release workflow stops before it
// tags.
func TestRunKeys(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"keys"}, nil, &stdout, &stderr)
	if _, err := Keys(releasetrust.Compiled(), signingKey); err != nil {
		if code != 1 || !strings.Contains(stderr.String(), "refusing to release") {
			t.Fatalf("keys with the placeholders = %d, stderr %q; want a refusal", code, stderr.String())
		}
	} else if code != 0 {
		t.Fatalf("keys = %d, stderr %q", code, stderr.String())
	}
}
