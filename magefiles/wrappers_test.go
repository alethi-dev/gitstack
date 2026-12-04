//go:build mage

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteWrappers(t *testing.T) {
	root := t.TempDir()
	p, _ := resolveProfile("sandbox", root)
	p.Port = 18485
	if err := os.MkdirAll(p.Root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeWrappers(p); err != nil {
		t.Fatal(err)
	}
	gs := filepath.Join(p.Root, "gs")
	info, err := os.Stat(gs)
	if err != nil {
		t.Fatalf("gs wrapper: %v", err)
	}
	if info.Mode()&0o100 == 0 {
		t.Error("gs wrapper not executable")
	}
	body, _ := os.ReadFile(gs)
	if !strings.Contains(string(body), `GS_PROFILE="sandbox-18485-dev"`) {
		t.Errorf("gs wrapper missing default-user profile:\n%s", body)
	}
	if strings.Contains(string(body), "HOME=") {
		t.Errorf("gs wrapper still redirects HOME:\n%s", body)
	}
	if !strings.Contains(string(body), filepath.Join(p.BinDir, "gs")) {
		t.Errorf("gs wrapper missing binary path:\n%s", body)
	}
	asBody, _ := os.ReadFile(filepath.Join(p.Root, "gs-as"))
	if !strings.Contains(string(asBody), `profile="sandbox-18485-$1"`) {
		t.Errorf("gs-as wrapper should select a profile by handle:\n%s", asBody)
	}
	if strings.Contains(string(asBody), "HOME=") {
		t.Errorf("gs-as wrapper still redirects HOME:\n%s", asBody)
	}
	// The sandbox gs is a worktree build; it must never refresh the
	// developer's installed agent skill.
	for name, b := range map[string][]byte{"gs": body, "gs-as": asBody} {
		if !strings.Contains(string(b), "GS_SKILL_REFRESH=off") {
			t.Errorf("%s wrapper does not turn the skill refresh off:\n%s", name, b)
		}
	}
}

func TestWriteUserArtifacts(t *testing.T) {
	root := t.TempDir()
	p, _ := resolveProfile("sandbox", root)
	if err := writeUserArtifacts(p, "bob", "tok-bob"); err != nil {
		t.Fatal(err)
	}
	tokPath := filepath.Join(p.UsersDir, "bob", "token")
	b, err := os.ReadFile(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(b)) != "tok-bob" {
		t.Errorf("token = %q; want tok-bob", b)
	}
	info, _ := os.Stat(tokPath)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("token perm = %v; want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(p.UsersDir, "bob", "home")); !os.IsNotExist(err) {
		t.Errorf("per-user home dir should no longer be created (identity lives in auth profiles)")
	}
}
