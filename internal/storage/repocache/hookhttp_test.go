package repocache

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/hooks/unixsock"
)

// The commit step's hook reaches a hook socket whose path is past the
// platform's limit, which the server binds by basename from its folder
// (macOS allows 103 bytes; a test's temp folder there is longer than
// that). It dialed the full path and failed with EINVAL, refusing every
// ref change under the core.
func TestRunHookDialsALongSocketPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), strings.Repeat("d", 100))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "server.sock")
	if unixsock.Fits(sock) {
		t.Fatalf("%s fits; the test needs a path past %d bytes", sock, unixsock.MaxPath)
	}
	t.Chdir(dir)
	ln, err := net.Listen("unix", "server.sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	var stderr bytes.Buffer
	getenv := func(string) string { return "" }
	if code := RunHook(context.Background(), sock, StateAborted, strings.NewReader(""), getenv, &stderr); code != 0 {
		t.Fatalf("RunHook = %d, stderr %q", code, stderr.String())
	}
}

// A hook body past the cap is refused, not cut at the cap: cut at a
// line's end, it would parse and commit only the refs before the cut.
func TestHookRequestOfRefusesABodyPastTheCap(t *testing.T) {
	defer func(n int64) { maxHookBody = n }(maxHookBody)
	line := strings.Repeat("0", 40) + " " + strings.Repeat("1", 40) + " refs/heads/a\n"
	maxHookBody = int64(len(line))

	req, _ := http.NewRequest(http.MethodPost, "http://hook/", strings.NewReader(line))
	if got, err := HookRequestOf(req); err != nil || got.Lines != line {
		t.Fatalf("a body at the cap = %q, %v; want it whole", got.Lines, err)
	}
	req, _ = http.NewRequest(http.MethodPost, "http://hook/", strings.NewReader(line+line))
	if got, err := HookRequestOf(req); err == nil {
		t.Fatalf("a body past the cap = %q; want a refusal", got.Lines)
	}
}
