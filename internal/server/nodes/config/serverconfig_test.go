package serverconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRunLoadsConfigAndToken(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	base := filepath.Join(home, ".local", "share", "gs")
	if err := os.MkdirAll(base, 0o700); err != nil {
		t.Fatal(err)
	}
	const wantKey = "test-secret-key-for-serverconfig"
	body := "GITSTACK_STORAGE_SCRATCH=\"" + base + "\"\nGITSTACK_SECRET_KEY=" + wantKey + "\nGITSTACK_LISTEN=\"127.0.0.1:0\"\nGITSTACK_SOCKET=\"" + filepath.Join(base, "server.sock") + "\"\nGITSTACK_DEV_AUTH=true\n"
	envFile := filepath.Join(base, "server.env")
	if err := os.WriteFile(envFile, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITSTACK_ENV_FILE", envFile)

	out, err := run(context.Background())
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if out.Config == nil || out.Token != wantKey {
		t.Errorf("got %+v", out)
	}
}
