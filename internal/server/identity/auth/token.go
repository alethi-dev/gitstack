package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

func NewToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

// HashToken returns the canonical sha256-prefixed hash for a plaintext token.
// Format: "sha256:<lowercase hex>".
func HashToken(plain string) string {
	sum := sha256.Sum256([]byte(plain))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ReservedPrefixes start the tokens the auth middleware sends elsewhere by
// their prefix: an integration's token (gsi_) and a scoped token (gst_).
// A device token must start with neither, or it would be read as one.
var ReservedPrefixes = []string{"gsi_", "gst_"}

// NewDeviceToken is NewToken for a device token: it draws again in the
// rare case the token starts with one of ReservedPrefixes (base64url
// includes "_").
func NewDeviceToken() (string, error) {
	for {
		tok, err := drawToken()
		if err != nil {
			return "", err
		}
		if !hasReservedPrefix(tok) {
			return tok, nil
		}
	}
}

// drawToken is NewDeviceToken's source, a test's to replace.
var drawToken = NewToken

func hasReservedPrefix(tok string) bool {
	for _, p := range ReservedPrefixes {
		if strings.HasPrefix(tok, p) {
			return true
		}
	}
	return false
}
