package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
)

// signingKey is the minisign public key file this tool was built with,
// which in the release workflow is the one in the commit being released.
var signingKey = buildinfo.SigningKey

const signingKeyFile = "internal/buildinfo/minisign.pub"

// PublicKey checks a minisign public key file and returns its key line,
// the form minisign -P takes. The file is an "untrusted comment:" line and
// the key: base64 of "Ed" (Ed25519), an 8-byte key ID and the 32-byte
// public key. Anything else, the placeholder included, is refused, so a
// release cannot be tagged or published before the signing key exists.
func PublicKey(file string) (string, error) {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(file, "\r\n", "\n")), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "untrusted comment:") {
		return "", errors.New("it is not a minisign public key file: want an untrusted comment line and a key line")
	}
	line := strings.TrimSpace(lines[1])
	raw, err := base64.StdEncoding.DecodeString(line)
	if err != nil || len(raw) != 42 {
		return "", fmt.Errorf("its key line %q is not a minisign public key", line)
	}
	if !bytes.Equal(raw[:2], []byte("Ed")) {
		return "", fmt.Errorf("its key line %q is not an Ed25519 minisign key", line)
	}
	return line, nil
}

func runPubkey(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pubkey", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	key, err := PublicKey(signingKey)
	if err != nil {
		fmt.Fprintf(stderr, "refusing to release: %s holds no release signing key: %v. "+
			"Put the signing key's minisign.pub there in a review first (docs/operations/releasing.md)\n", signingKeyFile, err)
		return 1
	}
	fmt.Fprintln(stdout, key)
	return 0
}
