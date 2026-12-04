package githubapp

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/sealed"
)

const secretPrefix = "v1:"

func SealSecret(keyMaterial, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	if keyMaterial == "" {
		return "", fmt.Errorf("secret key material is empty")
	}
	key := sha256.Sum256([]byte(keyMaterial))
	box, err := sealed.Seal(key, []byte(plaintext), nil)
	if err != nil {
		return "", err
	}
	return secretPrefix + base64.RawURLEncoding.EncodeToString(box), nil
}

func OpenSecret(keyMaterial, ciphertext string) (string, error) {
	if ciphertext == "" {
		return "", nil
	}
	if keyMaterial == "" {
		return "", fmt.Errorf("secret key material is empty")
	}
	if !strings.HasPrefix(ciphertext, secretPrefix) {
		return "", fmt.Errorf("unsupported secret encoding")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(ciphertext, secretPrefix))
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(keyMaterial))
	opened, err := sealed.Open(key, raw, nil)
	if err != nil {
		return "", err
	}
	return string(opened), nil
}
