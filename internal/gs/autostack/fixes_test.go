package autostack

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/autostack/review"
)

func TestGateDelta(t *testing.T) {
	ctx := context.Background()
	dir, head := initRepoWithFile(t, "a.txt", "one\n")
	// Make a second commit = the "fixed" target.
	writeFileT(t, dir, "a.txt", "two\n")
	mustGit(t, dir, "add", ".")
	mustGit(t, dir, "commit", "-q", "-m", "fix")
	target := strings.TrimSpace(mustGit(t, dir, "rev-parse", "HEAD"))

	d, err := gateDelta(ctx, dir, head, target)
	if err != nil {
		t.Fatalf("gateDelta: %v", err)
	}
	if !strings.Contains(d, "-one") || !strings.Contains(d, "+two") {
		t.Fatalf("gate delta missing change:\n%s", d)
	}
}

func TestWriteFixSidecar(t *testing.T) {
	dir := t.TempDir()
	flags := []review.Finding{{Entry: 1, File: "b.go", Line: 3, Category: "intent", Message: "confirm 5/min?"}}
	if err := writeFixSidecar(dir, FixRecord{Flags: flags, GateDelta: "DIFF"}); err != nil {
		t.Fatalf("writeFixSidecar: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".gitstack", "autostack-fixes.json"))
	if err != nil {
		t.Fatalf("read sidecar: %v", err)
	}
	var got FixRecord
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.GateDelta != "DIFF" || len(got.Flags) != 1 || got.Flags[0].File != "b.go" {
		t.Fatalf("sidecar wrong: %+v", got)
	}
}

// A repo can commit autostack-fixes.json as a symlink; writing the record
// replaces the link and never truncates its target.
func TestWriteFixSidecarDoesNotFollowSymlink(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim")
	if err := os.WriteFile(victim, []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".gitstack"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, ".gitstack", "autostack-fixes.json")); err != nil {
		t.Fatal(err)
	}
	if err := writeFixSidecar(dir, FixRecord{GateDelta: "DIFF"}); err != nil {
		t.Fatalf("writeFixSidecar: %v", err)
	}
	if body, err := os.ReadFile(victim); err != nil || string(body) != "keep\n" {
		t.Errorf("symlink target = %q, %v; want it untouched", body, err)
	}
}
