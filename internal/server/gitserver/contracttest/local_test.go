package contracttest

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
)

// TestMain doubles this test binary as gitstack-server's hook command. The
// hook stubs CreateRepo installs exec the binary that wrote them (here,
// this one) as "<binary> hook pre-receive", and the hook dials the socket
// the transport names, which newLocalRoot serves in-process.
func TestMain(m *testing.M) {
	// The stubs must name this binary, not a server binary the
	// environment points at.
	os.Unsetenv("GITSTACK_SERVER_BIN")
	if len(os.Args) >= 3 && os.Args[1] == "hook" {
		os.Exit(hookcli.Run(context.Background(), hookcli.WithKind(os.Args[2])))
	}
	// Review data wired to a Postgres database of the package's own, as
	// the server's is wired (reviewdbtest).
	reviewdbtest.Main(m)
}

// newLocalRoot wires gitserver/local over a fresh root the way the serve
// node does, with the push hooks answered by an in-process hook socket
// server, and returns it with the repo root it serves and that socket.
// It needs unix sockets (run it outside the Claude Code sandbox).
func newLocalRoot(t *testing.T, cb gitserver.Callbacks) (Impl, string, string) {
	t.Helper()
	root := t.TempDir()
	// A unix socket path must stay short (104 bytes on macOS), so it lives
	// in its own short temp dir rather than under the test's.
	sockDir, err := os.MkdirTemp("", "gsct")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "hook.sock")
	ln, err := socket.Listen(sock)
	if err != nil {
		t.Fatalf("hook socket: %v", err)
	}
	mux := http.NewServeMux()
	// The storage core's commit step, for the tests that install it
	// (core_test.go); it answers 503 while none is installed.
	mux.HandleFunc("POST "+storagecore.HookPath, storagecore.ServeCommitStep)
	mux.Handle("/", socket.NewHandler(&config.Config{RepoRoot: root}, cb))
	srv := &http.Server{Handler: mux}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("hook socket: %v", err)
		}
	}()
	t.Cleanup(func() { srv.Close() })

	s := local.New(root, local.WithPublisher(cb))
	return Impl{
		Reads:     s,
		History:   s,
		Diffs:     s,
		Reviews:   s,
		Stacks:    local.NewStacks(root, local.StacksConfig{}, cb),
		Transport: local.NewTransport(root, sock, local.WithPublisher(cb)),
		Lifecycle: s,
	}, root, sock
}
