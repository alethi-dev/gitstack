package httpapi

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// gzipped compresses a request body the way git's remote-curl does for any
// body over 1 KiB.
func gzipped(t *testing.T, body string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

// rpc posts a smart-HTTP RPC body with the given headers and returns the
// status and body.
func rpc(t *testing.T, url, token, service string, body io.Reader, headers map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", url+"/"+service, body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/x-"+service+"-request")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

// TestUploadPackDecodesGzippedLsRefs is issue #270's shape: a protocol v2
// ls-refs with enough ref-prefixes to cross git's 1 KiB gzip threshold. Before
// the fix the gzip bytes reached upload-pack as pkt-lines, it died with exit
// 128, and the client got an empty 200.
func TestUploadPackDecodesGzippedLsRefs(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServer(t)

	var body strings.Builder
	body.WriteString(pktLine("command=ls-refs\n"))
	body.WriteString("0001") // delimiter: command arguments follow
	body.WriteString(pktLine("peel\n"))
	for i := 0; i < 30; i++ {
		body.WriteString(pktLine(fmt.Sprintf("ref-prefix refs/heads/feature-branch-number-%02d\n", i)))
	}
	body.WriteString(pktLine("ref-prefix refs/heads/main\n"))
	body.WriteString("0000")
	if body.Len() <= 1024 {
		t.Fatalf("test body is %d bytes; it must exceed git's 1 KiB gzip threshold", body.Len())
	}

	status, out := rpc(t, ts.URL+"/tester/demo.git", "test-token", "git-upload-pack", gzipped(t, body.String()),
		map[string]string{"Content-Encoding": "gzip", "Git-Protocol": "version=2"})
	if status != http.StatusOK {
		t.Fatalf("status = %d; want 200. body=%q", status, out)
	}
	if !strings.Contains(out, "refs/heads/main") {
		t.Fatalf("ls-refs answer lacks refs/heads/main; upload-pack did not read the decoded body:\n%q", out)
	}

	// Control: the same body sent plain gives the same answer.
	status, plain := rpc(t, ts.URL+"/tester/demo.git", "test-token", "git-upload-pack", strings.NewReader(body.String()),
		map[string]string{"Git-Protocol": "version=2"})
	if status != http.StatusOK || plain != out {
		t.Errorf("plain ls-refs = %d %q; want the same answer as the gzipped request", status, plain)
	}
}

// TestReceivePackSizeCapsApplyToDecodedBytes: the caps must measure what git
// receives, not the compressed length. A repository at its size cap admits
// only a deletion-only command section under the allowance: a gzipped one is
// recognised as such (it was refused as garbage before the decode), and a
// gzipped body whose decoded length overruns the allowance is refused even
// though its compressed length is a few hundred bytes.
func TestReceivePackSizeCapsApplyToDecodedBytes(t *testing.T) {
	t.Parallel()
	_, ts := newSizeCapGitTestServer(t, config.LimitsConfig{MaxRepoBytes: 1})
	deleteCmd := pktLine(strings.Repeat("a", 40)+" "+strings.Repeat("0", 40)+" refs/heads/gone\x00report-status\n") + "0000"

	status, out := rpc(t, ts.URL+"/alice/demo.git", aliceToken, "git-receive-pack", gzipped(t, deleteCmd),
		map[string]string{"Content-Encoding": "gzip"})
	if status == http.StatusRequestEntityTooLarge {
		t.Fatalf("gzipped deletion-only push refused as a content push: %d %q; the cap read the compressed bytes", status, out)
	}
	if status != http.StatusOK {
		t.Fatalf("gzipped deletion-only push = %d %q; want 200 (git's own report)", status, out)
	}

	// Decoded 200 KiB after the command section, compressed to a few hundred
	// bytes: over the deletion allowance once decoded.
	padded := deleteCmd + strings.Repeat("\x00", 200<<10)
	zbody := gzipped(t, padded)
	if zbody.Len() > 4096 {
		t.Fatalf("compressed body is %d bytes; the test needs it small", zbody.Len())
	}
	status, out = rpc(t, ts.URL+"/alice/demo.git", aliceToken, "git-receive-pack", zbody,
		map[string]string{"Content-Encoding": "gzip"})
	if status != http.StatusRequestEntityTooLarge {
		t.Fatalf("gzipped over-allowance push = %d %q; want 413 from the cap on the decoded bytes", status, out)
	}
	if !strings.Contains(out, "GITSTACK_MAX_REPO_BYTES") {
		t.Errorf("413 body = %q; want the operator knob named", out)
	}
}

// TestRPCRefusesUnknownContentEncoding: an encoding this transport cannot
// decode is refused with 415 instead of being piped into git undecoded.
func TestRPCRefusesUnknownContentEncoding(t *testing.T) {
	t.Parallel()
	ts, _ := newGitTestServer(t)
	status, out := rpc(t, ts.URL+"/tester/demo.git", "test-token", "git-upload-pack", strings.NewReader("0000"),
		map[string]string{"Content-Encoding": "br"})
	if status != http.StatusUnsupportedMediaType {
		t.Fatalf("status = %d %q; want 415", status, out)
	}
	if !strings.Contains(out, "br") {
		t.Errorf("415 body %q should name the encoding", out)
	}
	status, out = rpc(t, ts.URL+"/tester/demo.git", "test-token", "git-upload-pack", strings.NewReader("not gzip at all"),
		map[string]string{"Content-Encoding": "gzip"})
	if status != http.StatusBadRequest {
		t.Fatalf("invalid gzip = %d %q; want 400", status, out)
	}
}

// TestFullCloneOfManyRefRepoSucceeds is the end-to-end form of #270: a real
// git clone of a repository advertising enough refs that the want list
// exceeds 1 KiB, so remote-curl gzips the request. Full clones of
// alethi-dev/gitstack failed this way until the decode landed.
func TestFullCloneOfManyRefRepoSucceeds(t *testing.T) {
	t.Parallel()
	ts, root := newGitTestServer(t)
	bare := repotest.Path(root, "tester", "demo")
	main := bareRef(t, bare, "refs/heads/main")
	if main == "" {
		t.Fatal("seeded repo has no main")
	}
	// Distinct commits per ref so every one is a separate want. Branch i is
	// i+1 commits on main, each keeping main's tree; one fast-import writes
	// all 465.
	var commits []gittest.Commit
	for i := 0; i < 30; i++ {
		ref := fmt.Sprintf("refs/heads/feature-branch-number-%02d", i)
		parent := main
		for j := 0; j <= i; j++ {
			commits = append(commits, gittest.Commit{Ref: ref, Parent: parent, Message: fmt.Sprintf("branch %d step %d", i, j)})
			parent = gittest.Mark(len(commits))
		}
	}
	gittest.WriteCommits(t, bare, commits...)

	dest := filepath.Join(t.TempDir(), "clone")
	url := strings.Replace(ts.URL, "http://", "http://gs:test-token@", 1) + "/tester/demo.git"
	cmd := exec.Command("git", "-c", "credential.helper=", "-c", "protocol.version=2", "clone", "-q", url, dest)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("full clone failed: %v\n%s", err, out)
	}
	out, err := exec.Command("git", "-C", dest, "branch", "-r").Output()
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "feature-branch-number-"); n != 30 {
		t.Errorf("clone has %d of the 30 feature branches:\n%s", n, out)
	}
}
