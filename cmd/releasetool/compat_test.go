package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewCompat(t *testing.T) {
	s := Source{Release: "0.12.0", MinClient: "0.11.0", MinServer: "0.10.0"}
	digest := "sha256:" + strings.Repeat("ab", 32)
	c, err := NewCompat("0.12.0", s, digest)
	if err != nil {
		t.Fatal(err)
	}
	want := Compat{Version: "0.12.0", MinServer: "0.10.0", MinClient: "0.11.0", ImageDigest: digest}
	if c != want {
		t.Fatalf("NewCompat = %+v; want %+v", c, want)
	}
	for _, tc := range []struct{ version, digest, want string }{
		{"0.12.1", "", `Release = "0.12.0"`},
		{"v0.12.0", "", "plain X.Y.Z"},
		{"0.12.0", "sha256:abc", "not sha256:<64 hex digits>"},
		{"0.12.0", strings.Repeat("ab", 32), "not sha256:<64 hex digits>"},
	} {
		if _, err := NewCompat(tc.version, s, tc.digest); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("NewCompat(%q, %q) = %v; want an error containing %q", tc.version, tc.digest, err, tc.want)
		}
	}
}

// compat writes the asset the floors are read back from, with the image
// digest left out until releases publish an image.
func TestRunCompatWritesTheAsset(t *testing.T) {
	old := source
	t.Cleanup(func() { source = old })
	source = Source{Release: "0.12.0", MinClient: "0.11.0", MinServer: "0.11.0"}
	out := filepath.Join(t.TempDir(), ".release", "compat.json")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"compat", "-version", "0.12.0", "-out", out}, nil, &stdout, &stderr); code != 0 {
		t.Fatalf("compat = %d, stderr %q", code, stderr.String())
	}
	body, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"version\": \"0.12.0\",\n  \"min_server\": \"0.11.0\",\n  \"min_client\": \"0.11.0\"\n}\n"
	if string(body) != want {
		t.Fatalf("compat.json = %q; want %q", body, want)
	}
	var f Floors
	if err := json.Unmarshal(body, &f); err != nil || f.MinClient != "0.11.0" || f.MinServer != "0.11.0" {
		t.Fatalf("floors read back = %+v, %v", f, err)
	}
	if code := run([]string{"compat", "-version", "0.12.1", "-out", out}, nil, &stdout, &stderr); code != 1 {
		t.Fatalf("compat for a version the source does not name = %d; want 1", code)
	}
	if code := run([]string{"compat", "-version", "0.12.0"}, nil, &stdout, &stderr); code != 2 {
		t.Fatalf("compat without -out = %d; want 2", code)
	}
}
