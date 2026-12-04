package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A writer creates a tag through the API or by pushing it, once.
func TestTagsCreateByAPIAndPush(t *testing.T) {
	t.Parallel()
	ts, demo, _ := newFetchTokenServer(t)
	work := t.TempDir()
	url := strings.Replace(ts.URL, "http://", "http://gs:test-token@", 1) + "/tester/demo.git"
	if out, err := exec.Command("git", "clone", "-q", url, filepath.Join(work, "c")).CombinedOutput(); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	dir := filepath.Join(work, "c")
	headOut, _ := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	head := strings.TrimSpace(string(headOut))

	post := func(token, body string) int {
		req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos/tester/demo/tags", bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	body, _ := json.Marshal(map[string]string{"tag": "v1.0.0", "sha": head})
	if got := post("test-token", string(body)); got != 201 {
		t.Fatalf("create = %d", got)
	}
	if got := post("test-token", string(body)); got != 409 {
		t.Fatalf("second create = %d, want 409", got)
	}
	if got := post("test-token", `{"tag":"v2","sha":"`+strings.Repeat("a", 40)+`"}`); got != 404 {
		t.Fatalf("unknown commit = %d, want 404", got)
	}
	if got := post(demo, string(body)); got != 403 {
		t.Fatalf("a fetch-only token = %d, want 403", got)
	}
	out, err := exec.Command("git", "ls-remote", "--tags", url).CombinedOutput()
	if err != nil || !strings.Contains(string(out), head+"\trefs/tags/v1.0.0") {
		t.Fatalf("ls-remote: %v\n%s", err, out)
	}

	// A pushed tag and its delete. (This server runs no pre-receive hook;
	// the move refusal is preprocess_test.go's and the integration suite's.)
	git := func(args ...string) (string, error) {
		out, err := exec.Command("git", append([]string{"-C", dir, "-c", "tag.gpgSign=false"}, args...)...).CombinedOutput()
		return string(out), err
	}
	if out, err := git("tag", "v1.1.0"); err != nil {
		t.Fatalf("tag: %v %s", err, out)
	}
	if out, err := git("push", "-q", "origin", "v1.1.0"); err != nil {
		t.Fatalf("push tag: %v\n%s", err, out)
	}
	if out, err := git("push", "-q", "origin", ":refs/tags/v1.1.0"); err != nil {
		t.Fatalf("delete tag: %v\n%s", err, out)
	}
}
