//go:build mage

package main

import (
	"path/filepath"
	"testing"
)

func TestResolveProfileSandbox(t *testing.T) {
	root := "/repo"
	p, err := resolveProfile("sandbox", root)
	if err != nil {
		t.Fatalf("resolveProfile: %v", err)
	}
	if p.Name != "sandbox" {
		t.Errorf("Name = %q; want sandbox", p.Name)
	}
	// Port is resolved by the caller (baked env / sandboxPort), not by resolveProfile.
	if p.Port != 0 {
		t.Errorf("Port = %d; want 0 (resolved at up)", p.Port)
	}
	if want := filepath.Join(root, "dev", "sandbox"); p.Root != want {
		t.Errorf("Root = %q; want %q", p.Root, want)
	}
	if want := filepath.Join(root, "dev", "bin"); p.BinDir != want {
		t.Errorf("BinDir = %q; want %q", p.BinDir, want)
	}
	if want := filepath.Join(p.ServerDir, "sandbox.env"); p.EnvFile != want {
		t.Errorf("EnvFile = %q; want %q", p.EnvFile, want)
	}
	if !p.IsSandbox {
		t.Error("IsSandbox = false; want true")
	}
}

func TestResolveProfileDev(t *testing.T) {
	root := "/repo"
	p, err := resolveProfile("dev", root)
	if err != nil {
		t.Fatalf("resolveProfile: %v", err)
	}
	if p.IsSandbox {
		t.Error("IsSandbox = true; want false")
	}
	if want := filepath.Join(root, ".env.local.github"); p.EnvFile != want {
		t.Errorf("EnvFile = %q; want %q", p.EnvFile, want)
	}
	if want := filepath.Join(root, "dev", "devenv"); p.Root != want {
		t.Errorf("Root = %q; want %q", p.Root, want)
	}
}

func TestResolveProfileUnknown(t *testing.T) {
	if _, err := resolveProfile("bogus", "/repo"); err == nil {
		t.Fatal("expected error for unknown profile")
	}
}
