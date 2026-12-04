package githubapp

import (
	"encoding/base64"
	"testing"
)

// goldenSecret is SealSecret("golden-key", "ghu_golden") as stored tokens
// hold it, so a change to the construction that strands stored values fails
// here.
const goldenSecret = "v1:4UhHtGURk3BfO63om5LQVSDSMk1RkvIZXWRQqAog_yti_3n9b8I"

func TestOpenSecretGolden(t *testing.T) {
	got, err := OpenSecret("golden-key", goldenSecret)
	if err != nil || got != "ghu_golden" {
		t.Fatalf("OpenSecret(golden) = %q, %v; want ghu_golden", got, err)
	}
}

func TestSecretRoundTrip(t *testing.T) {
	box, err := SealSecret("k", "ghu_token")
	if err != nil {
		t.Fatal(err)
	}
	got, err := OpenSecret("k", box)
	if err != nil || got != "ghu_token" {
		t.Fatalf("OpenSecret = %q, %v; want ghu_token", got, err)
	}
}

func TestSecretEmpty(t *testing.T) {
	if got, err := SealSecret("k", ""); err != nil || got != "" {
		t.Fatalf("SealSecret(empty) = %q, %v; want empty", got, err)
	}
	if got, err := OpenSecret("k", ""); err != nil || got != "" {
		t.Fatalf("OpenSecret(empty) = %q, %v; want empty", got, err)
	}
}

func TestSecretRefusals(t *testing.T) {
	if _, err := SealSecret("", "ghu_token"); err == nil {
		t.Error("SealSecret with no key material succeeded")
	}
	if _, err := OpenSecret("", goldenSecret); err == nil {
		t.Error("OpenSecret with no key material succeeded")
	}
	if _, err := OpenSecret("golden-key", goldenSecret[len(secretPrefix):]); err == nil {
		t.Error("OpenSecret without the v1: prefix succeeded")
	}
	if _, err := OpenSecret("another-key", goldenSecret); err == nil {
		t.Error("OpenSecret under the wrong key succeeded")
	}
	truncated := secretPrefix + base64.RawURLEncoding.EncodeToString([]byte{1, 2, 3, 4, 5})
	if _, err := OpenSecret("golden-key", truncated); err == nil {
		t.Error("OpenSecret of a truncated value succeeded")
	}
}
