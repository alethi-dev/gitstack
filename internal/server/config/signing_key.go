package config

import (
	"fmt"
	"os"
	"strings"
)

// resolveSigningKey lets GITSTACK_SIGNING_KEY hold either a git user.signingkey
// value (a path, key id, or literal public key — passed through unchanged) OR
// raw private-key material (an SSH/PEM/PGP "-----BEGIN ...-----" blob). Raw
// material is written to a private 0600 temp file and its path returned, so git
// (which reads user.signingkey as a path) can point at a key file.
//
// This mirrors GITSTACK_GH_APP_PRIVATE_KEY and lets platforms that only expose
// environment variables (e.g. Railway) provide the signing key inline instead
// of having to drop a file into the container.
func resolveSigningKey(key string) (string, error) {
	if !strings.HasPrefix(strings.TrimSpace(key), "-----BEGIN") {
		return key, nil // a path, key id, or literal public key
	}
	material := strings.TrimSpace(normalizeKeyMaterial(key))
	f, err := os.CreateTemp("", "gitstack-signing-*.key")
	if err != nil {
		return "", fmt.Errorf("materialize signing key: %w", err)
	}
	defer f.Close()
	// os.CreateTemp already creates the file 0600; be explicit since ssh-keygen
	// refuses to sign with a group/world-readable private key.
	if err := f.Chmod(0o600); err != nil {
		return "", fmt.Errorf("secure signing key %s: %w", f.Name(), err)
	}
	if _, err := f.WriteString(material + "\n"); err != nil {
		return "", fmt.Errorf("materialize signing key: %w", err)
	}
	return f.Name(), nil
}

// normalizeKeyMaterial repairs newlines in raw key material pasted into an
// environment variable. Some env-var UIs deliver a multi-line key as a single
// line with the newlines escaped as the literal two characters "\n" (or
// "\r\n"). A base64/PEM key body never legitimately contains a backslash, so
// any such sequence is an escaping artifact and is turned back into a real
// newline. Real CRLF endings are also collapsed to LF so ssh-keygen and
// pem.Decode see clean Unix newlines.
//
// Only ever called on detected "-----BEGIN" material — never on a path or key
// id, where a backslash (e.g. a Windows path) is legitimate and must survive.
func normalizeKeyMaterial(key string) string {
	key = strings.ReplaceAll(key, `\r\n`, "\n") // escaped CRLF
	key = strings.ReplaceAll(key, `\n`, "\n")   // escaped LF
	key = strings.ReplaceAll(key, `\r`, "\n")   // escaped CR
	key = strings.ReplaceAll(key, "\r\n", "\n") // real CRLF
	key = strings.ReplaceAll(key, "\r", "\n")   // stray real CR
	return key
}
