package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// minisignPublicKey is a public key file as minisign -G writes it.
func minisignPublicKey(t *testing.T) (file, line string) {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	line = base64.StdEncoding.EncodeToString(append(append([]byte("Ed"), id...), pub...))
	return fmt.Sprintf("untrusted comment: minisign public key %X\n%s\n", id, line), line
}

func TestPublicKey(t *testing.T) {
	file, line := minisignPublicKey(t)
	if got, err := PublicKey(file); err != nil || got != line {
		t.Fatalf("PublicKey = %q, %v; want %q", got, err, line)
	}
	if got, err := PublicKey(strings.ReplaceAll(file, "\n", "\r\n")); err != nil || got != line {
		t.Fatalf("PublicKey(CRLF) = %q, %v; want %q", got, err, line)
	}
	raw, _ := base64.StdEncoding.DecodeString(line)
	for name, bad := range map[string]string{
		"no comment":     line + "\n",
		"short key":      "untrusted comment: k\n" + base64.StdEncoding.EncodeToString(raw[:41]) + "\n",
		"not Ed25519":    "untrusted comment: k\n" + base64.StdEncoding.EncodeToString(append([]byte("ED"), raw[2:]...)) + "\n",
		"not base64":     "untrusted comment: k\n" + line[:20] + "!" + line[21:] + "\n",
		"extra line":     file + "trailing\n",
		"empty":          "",
		"secret key-ish": "untrusted comment: minisign encrypted secret key\nRWRTY0Iy" + line + "\n",
	} {
		if _, err := PublicKey(bad); err == nil {
			t.Errorf("PublicKey(%s) = nil; want a refusal", name)
		}
	}
}

// The committed key file is checked like any other: while it is the
// placeholder, pubkey refuses, so the release workflow stops before it
// tags. Once the real key replaces it, pubkey prints the key line.
func TestRunPubkey(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"pubkey"}, nil, &stdout, &stderr)
	if _, err := PublicKey(signingKey); err != nil {
		if code != 1 || !strings.Contains(stderr.String(), "internal/buildinfo/minisign.pub holds no release signing key") {
			t.Fatalf("pubkey with the placeholder = %d, stderr %q; want a refusal", code, stderr.String())
		}
	} else if code != 0 {
		t.Fatalf("pubkey with the committed key = %d, stderr %q; want 0", code, stderr.String())
	}

	old := signingKey
	t.Cleanup(func() { signingKey = old })
	file, line := minisignPublicKey(t)
	signingKey = file
	stdout.Reset()
	if code := run([]string{"pubkey"}, nil, &stdout, &stderr); code != 0 || stdout.String() != line+"\n" {
		t.Fatalf("pubkey = %d, %q; want 0, %q", code, stdout.String(), line)
	}
}
