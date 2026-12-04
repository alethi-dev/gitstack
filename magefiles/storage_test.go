//go:build mage

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A sandbox.env without the core's lines, or with a stale one, is not
// current; the write puts the core's lines under the storage marker and
// leaves every other line alone, and a second write changes nothing.
func TestSandboxStorageLinesWritten(t *testing.T) {
	for _, env := range []string{
		"GITSTACK_LISTEN=\"127.0.0.1:20001\"\n",
		"GITSTACK_LISTEN=\"127.0.0.1:20001\"\n" + storageEnvMarker + "\nGITSTACK_OBJSTORE=\"s3://gitstack-sandbox/sandbox-1/\"\n",
	} {
		p := Profile{EnvFile: filepath.Join(t.TempDir(), "sandbox.env"), ServerDir: t.TempDir(), Port: 20001}
		if err := os.WriteFile(p.EnvFile, []byte(env), 0o600); err != nil {
			t.Fatal(err)
		}
		if sandboxStorageLinesCurrent(p) {
			t.Fatalf("lines read as current:\n%s", env)
		}
		if err := writeSandboxStorageLines(p); err != nil {
			t.Fatal(err)
		}
		body := read(t, p.EnvFile)
		if !strings.Contains(body, "GITSTACK_LISTEN=") || strings.Count(body, storageEnvMarker) != 1 || !sandboxStorageLinesCurrent(p) {
			t.Errorf("written lines:\n%s", body)
		}
		if v, _ := readEnvValue(p.EnvFile, "GITSTACK_OBJSTORE"); v != "s3://gitstack-sandbox/sandbox-20001/" {
			t.Errorf("GITSTACK_OBJSTORE = %q", v)
		}
		// Current lines are left as they are.
		before := body
		if err := writeSandboxStorageLines(p); err != nil || read(t, p.EnvFile) != before {
			t.Fatalf("a second write changed the lines (%v):\n%s", err, read(t, p.EnvFile))
		}
	}
}

// The dev environment gets a folder store and scratch of its own, but
// never over what its env file sets.
func TestDevStorage(t *testing.T) {
	dir := t.TempDir()
	p := Profile{EnvFile: filepath.Join(dir, ".env.local.github"), ServerDir: filepath.Join(dir, "server")}
	t.Setenv("GITSTACK_OBJSTORE", "")
	os.Unsetenv("GITSTACK_OBJSTORE")
	t.Setenv("GITSTACK_STORAGE_SCRATCH", "")
	os.Unsetenv("GITSTACK_STORAGE_SCRATCH")
	if err := os.WriteFile(p.EnvFile, []byte("GITSTACK_LISTEN=\"127.0.0.1:8080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(devStorage(p).ServerEnv, " ")
	want := "GITSTACK_OBJSTORE=file://" + filepath.Join(p.ServerDir, "storage-objects") +
		" GITSTACK_STORAGE_SCRATCH=" + filepath.Join(p.ServerDir, "storage-scratch")
	if got != want {
		t.Fatalf("dev storage env = %s, want %s", got, want)
	}
	if err := os.WriteFile(p.EnvFile, []byte("GITSTACK_OBJSTORE=\"s3://mine/\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(devStorage(p).ServerEnv, " "); strings.Contains(got, "GITSTACK_OBJSTORE") {
		t.Fatalf("dev storage env overrides the env file's store: %s", got)
	}
}
