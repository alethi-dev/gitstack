//go:build mage

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The review data lines own the database URL: writing them puts it under
// the review data marker, and rewriting the storage lines keeps it, once.
func TestReviewDataLinesOwnTheDatabaseURL(t *testing.T) {
	p := Profile{EnvFile: filepath.Join(t.TempDir(), "sandbox.env"), Port: 18481}
	if err := os.WriteFile(p.EnvFile, []byte("GITSTACK_LISTEN=\"127.0.0.1:18481\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if sandboxReviewDataOn(p) || sandboxReviewDataCurrent(p) {
		t.Fatal("review data reads as on before its lines exist")
	}
	if err := setEnvBlock(p.EnvFile, reviewDataEnvMarker, reviewDataEnvKeys, sandboxReviewDataEnv(p)); err != nil {
		t.Fatal(err)
	}
	if !sandboxReviewDataOn(p) || !sandboxReviewDataCurrent(p) {
		t.Fatalf("after writing the review data lines: on %v, current %v", sandboxReviewDataOn(p), sandboxReviewDataCurrent(p))
	}
	body := read(t, p.EnvFile)
	if strings.Count(body, "GITSTACK_DATABASE_URL=") != 1 || strings.Index(body, "GITSTACK_DATABASE_URL=") < strings.Index(body, reviewDataEnvMarker) {
		t.Fatalf("the database URL is not once, under the review data marker:\n%s", body)
	}
	// Writing the storage lines leaves the review data lines whole and
	// adds no second URL.
	if err := setEnvLines(p.EnvFile, sandboxStorageEnv(p)); err != nil {
		t.Fatal(err)
	}
	if body := read(t, p.EnvFile); strings.Count(body, "GITSTACK_DATABASE_URL=") != 1 || !sandboxReviewDataCurrent(p) || !sandboxStorageLinesCurrent(p) {
		t.Fatalf("after writing the storage lines:\n%s", body)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
