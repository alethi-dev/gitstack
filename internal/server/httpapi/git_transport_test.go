package httpapi

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestInfoRefsFraming pins the smart-HTTP advertisement bytes and headers
// for both services: the "# service=" pkt-line and flush the git client
// expects first, then git's own advertisement.
func TestInfoRefsFraming(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServer(t)
	for _, svc := range []string{"git-upload-pack", "git-receive-pack"} {
		req, _ := http.NewRequest("GET", ts.URL+"/tester/demo.git/info/refs?service="+svc, nil)
		req.SetBasicAuth("gs", "test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s: status %d: %s", svc, res.StatusCode, body)
		}
		for h, want := range map[string]string{
			"Content-Type":  "application/x-" + svc + "-advertisement",
			"Cache-Control": cachePrivate,
			"Pragma":        "no-cache",
		} {
			if got := res.Header.Get(h); got != want {
				t.Errorf("%s: %s = %q; want %q", svc, h, got, want)
			}
		}
		line := "# service=" + svc + "\n"
		prefix := fmt.Sprintf("%04x", len(line)+4) + line + "0000"
		if !strings.HasPrefix(string(body), prefix) {
			t.Errorf("%s: body starts %q; want prefix %q", svc, string(body[:min(len(body), 60)]), prefix)
		}
		if !strings.Contains(string(body), "refs/heads/main") {
			t.Errorf("%s: advertisement lacks refs/heads/main: %q", svc, body)
		}
	}
}

// TestGitEndpointsMissingRepoDir: a registered repo whose directory is gone
// answers 404 at both the advertise and the RPC, before any git runs.
func TestGitEndpointsMissingRepoDir(t *testing.T) {
	t.Parallel()
	ts, root := newGitTestServer(t)
	if err := os.RemoveAll(repotest.Path(root, "tester", "demo")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/tester/demo.git/info/refs?service=git-upload-pack"},
		{"GET", "/tester/demo.git/info/refs?service=git-receive-pack"},
		{"POST", "/tester/demo.git/git-upload-pack"},
		{"POST", "/tester/demo.git/git-receive-pack"},
	} {
		req, _ := http.NewRequest(c.method, ts.URL+c.path, strings.NewReader("0000"))
		req.SetBasicAuth("gs", "test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusNotFound {
			t.Errorf("%s %s: status %d; want 404", c.method, c.path, res.StatusCode)
		}
	}
}

// TestRPCResultHeaders pins the RPC response headers git's client keys on.
func TestRPCResultHeaders(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServer(t)
	for _, svc := range []string{"git-upload-pack", "git-receive-pack"} {
		req, _ := http.NewRequest("POST", ts.URL+"/tester/demo.git/"+svc, strings.NewReader("0000"))
		req.SetBasicAuth("gs", "test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s: status %d", svc, res.StatusCode)
		}
		if got, want := res.Header.Get("Content-Type"), "application/x-"+svc+"-result"; got != want {
			t.Errorf("%s: Content-Type = %q; want %q", svc, got, want)
		}
		if got := res.Header.Get("Cache-Control"); got != cachePrivate {
			t.Errorf("%s: Cache-Control = %q; want %q", svc, got, cachePrivate)
		}
	}
}
