// Package sealed encrypts what the server stores under GITSTACK_SECRET_KEY:
// AES-256-GCM with a random nonce, under a key derived for one purpose, so
// no two uses of the secret key share a key. It is the construction the
// stored server settings have always used (settings.Store), shared so the
// short-lived state store (ttlstore.Shared) seals its values the same way.
package sealed

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// Key derives the 32-byte key for purpose from the server's secret key.
// Each purpose (a stable label, such as "gitstack server settings") gets
// its own key, so a value sealed for one never opens as another.
func Key(purpose, secretKey string) [32]byte {
	return sha256.Sum256([]byte(purpose + "\x00" + secretKey))
}

func aead(key [32]byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Seal encrypts plaintext under key, bound to ad (additional data: what the
// value is for, so it opens only there). The result is the nonce followed
// by the ciphertext.
func Seal(key [32]byte, plaintext, ad []byte) ([]byte, error) {
	g, err := aead(key)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return g.Seal(nonce, nonce, plaintext, ad), nil
}

// ErrOpen is a sealed value that does not open: truncated, tampered with,
// sealed under another key, or for other additional data.
var ErrOpen = errors.New("sealed: value does not open")

// Open decrypts what Seal wrote under the same key and ad.
func Open(key [32]byte, sealed, ad []byte) ([]byte, error) {
	g, err := aead(key)
	if err != nil {
		return nil, err
	}
	if len(sealed) < g.NonceSize() {
		return nil, ErrOpen
	}
	v, err := g.Open(nil, sealed[:g.NonceSize()], sealed[g.NonceSize():], ad)
	if err != nil {
		return nil, ErrOpen
	}
	return v, nil
}

// MAC is HMAC-SHA256 of msg under key: a stand-in for a secret the server
// must look up by but never store, such as a token used as a key.
func MAC(key [32]byte, msg []byte) []byte {
	m := hmac.New(sha256.New, key[:])
	m.Write(msg)
	return m.Sum(nil)
}
