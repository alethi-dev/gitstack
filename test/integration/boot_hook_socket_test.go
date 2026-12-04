//go:build integration

package integration_test

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// The boot work behind the ready gate runs git whose
// reference-transaction hook calls the server's hook socket: under the
// storage core, every ref change of a fresh server's demo seed goes to the
// commit step there. When the socket was served only once the gate opened,
// each of those calls (then the shadow's hook log) waited out the hook's
// timeout and the boot ran into the 2-minute readyWait; the commit step's
// hook fails closed, so the seed would fail outright. The socket is served
// before the gate: a fresh server seeds its demo and opens in seconds.
func TestBootWorkReachesTheHookSocketBeforeReady(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "data")
	port, err := freePort()
	if err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	env := append(os.Environ(),
		"HOME="+home,
		"GITSTACK_ENV_FILE=",
		"GITSTACK_PUBLIC_URL="+base,
		"GITSTACK_LISTEN=127.0.0.1:"+fmt.Sprint(port),
		"GITSTACK_SOCKET="+filepath.Join(data, "server.sock"),
		"GITSTACK_SECRET_KEY=hooklog-boot-secret-key",
		"GITSTACK_DEV_AUTH=true",
		"GITSTACK_SEED_DEMO=true",
		"GITSTACK_GH_APP_MODE=local",
		"GITSTACK_GH_APP_LOCAL_REPO_ROOT="+filepath.Join(data, "github"),
		"GITSTACK_DATABASE_URL="+pgtest.Standalone(t),
	)
	env = append(env, storageEnv(data)...)
	start := time.Now()
	proc, err := startServerProc(env)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proc.stop)

	// Health answers before the gate opens; the login page waits for it.
	const budget = 30 * time.Second
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		res, err := client.Get(base + "/login")
		if err == nil {
			res.Body.Close()
			if res.StatusCode != http.StatusServiceUnavailable {
				break
			}
		}
		select {
		case <-proc.exited:
			t.Fatalf("server exited: %v\n%s", proc.waitErr, proc.tail())
		default:
		}
		if time.Since(start) > budget {
			t.Fatalf("the ready gate was not open %s after start; server output:\n%s", budget, proc.tail())
		}
		time.Sleep(100 * time.Millisecond)
	}
	opened := time.Since(start)
	logged := func() string {
		proc.log.mu.Lock()
		defer proc.log.mu.Unlock()
		return proc.log.buf.String()
	}
	if !strings.Contains(logged(), "seeded demo repo") {
		t.Fatalf("the gate opened without the demo seed; server output:\n%s", proc.tail())
	}
	t.Logf("a fresh server on the storage core seeded its demo and opened the gate in %s", opened.Round(time.Millisecond))
}
