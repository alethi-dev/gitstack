package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := `server = "http://127.0.0.1:8473"` + "\n" + `token = "abc"` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server != "http://127.0.0.1:8473" || cfg.Token != "abc" {
		t.Errorf("got %+v", cfg)
	}
}

func TestLoadMissing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := Load(); err == nil {
		t.Error("expected error")
	}
}

func TestLoadUpdateSection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	body := "server = \"http://x\"\ntoken = \"t\"\n\n[update]\nnudge = \"168h\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Update == nil || cfg.Update.Nudge != "168h" {
		t.Errorf("update section = %+v, want nudge=168h", cfg.Update)
	}
}

func TestLoadFromMissingIsError(t *testing.T) {
	if _, err := LoadFrom(t.TempDir()); err == nil {
		t.Error("expected error for missing config")
	}
}
