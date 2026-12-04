package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/grindlemire/graft"

	"github.com/alethi-dev/gitstack/internal/gs/push"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/protocol"
)

// hostile is server text carrying terminal control sequences: a screen
// clear, an OSC window title, a concealed span and a C1 CSI.
const hostile = "\u001b[2J\u001b]0;pwned\u0007\u001b[8mhidden\u001b[0m\u009b31m\r"

// escapeTestServer signs in to a fake server (version "dev") that answers
// routes (path -> JSON or raw body) and the health check.
func escapeTestServer(t *testing.T, routes map[string]string) {
	t.Helper()
	home := setupFreezeTest(t)
	graft.ResetDefaultCache()
	serverChecks.Clear()
	t.Cleanup(func() {
		graft.ResetDefaultCache()
		serverChecks.Clear()
	})
	if _, ok := routes["GET /api/v1/me"]; !ok {
		routes["GET /api/v1/me"] = `{"ulid":"01J00000000000000000000000","handle":"joel"}`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(protocol.HeaderServer, "dev")
		if body, ok := routes[r.Method+" "+r.URL.Path]; ok {
			_, _ = io.WriteString(w, body)
			return
		}
		if r.URL.Path != "/api/v1/health" {
			t.Logf("unrouted %s %s", r.Method, r.URL.String())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	dir := filepath.Join(home, ".config", "gs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("server = \""+srv.URL+"\"\ntoken = \"t\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// runCapturingStdout runs gs args with os.Stdout sent to a pipe.
func runCapturingStdout(t *testing.T, args ...string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	done := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		done <- string(b)
	}()
	runErr := newCommand().Run(context.Background(), append([]string{"gs"}, args...))
	w.Close()
	os.Stdout = orig
	return <-done, runErr
}

func assertNoControls(t *testing.T, what, out string) {
	t.Helper()
	for _, c := range []string{"\x1b", "\x07", "\u009b", "\r"} {
		if strings.Contains(out, c) {
			t.Errorf("%s printed a raw %q:\n%q", what, c, out)
		}
	}
}

// gs issue show prints every server field with terminal controls escaped;
// --json passes the text through as JSON encodes it.
func TestIssueShowEscapesServerText(t *testing.T) {
	esc := strings.NewReplacer("\u001b", `\u001b`, "\u0007", `\u0007`, "\u009b", `\u009b`, "\r", `\r`).Replace(hostile)
	detail := `{"issue":{"ref":"I1` + esc + `","tracker":"gitstack","source":"gitstack` + esc + `","title":"T` + esc + `",` +
		`"state":"open","labels":[{"name":"L` + esc + `"}],"assignees":["A` + esc + `"],"author":"W` + esc + `",` +
		`"body":"B` + esc + `\nline two","url":"https://x/I1` + esc + `"},` +
		`"comments":[{"id":"C` + esc + `","author":"CA` + esc + `","body":"CB` + esc + `"}],` +
		`"stacks":[{"branch":"b","state":"open` + esc + `","review_id":"R1","title":"ST` + esc + `"}]}`
	escapeTestServer(t, map[string]string{"GET /api/v1/repos/acme/web/issues/I1": detail})

	out, err := runCapturingStdout(t, "issue", "show", "I1", "--repo", "acme/web")
	if err != nil {
		t.Fatalf("gs issue show: %v", err)
	}
	assertNoControls(t, "gs issue show", out)
	if !strings.Contains(out, `\x1b[8mhidden`) || !strings.Contains(out, "line two") {
		t.Errorf("gs issue show lost text or the visible escape:\n%s", out)
	}

	jsonOut, err := runCapturingStdout(t, "issue", "show", "I1", "--repo", "acme/web", "--json")
	if err != nil {
		t.Fatalf("gs issue show --json: %v", err)
	}
	if !strings.Contains(jsonOut, `"title": "T\u001b[2J`) {
		t.Errorf("--json does not carry the title as JSON encodes it:\n%s", jsonOut)
	}
}

// The CLA text a user agrees to "as printed above" cannot hide part of
// itself with terminal controls.
func TestCLAAgreeEscapesTheText(t *testing.T) {
	escapeTestServer(t, map[string]string{
		"GET /api/v1/repos/acme/web/cla":              `{"cla":"CLA.md","base":"main","blob":"` + strings.Repeat("a", 40) + `","url":"/acme/web/blob/main/CLA.md","agreed":false}`,
		"GET /api/v1/repos/acme/web/blob/main/CLA.md": "You agree to the terms." + hostile + " Also you assign us everything.\n",
		"POST /api/v1/repos/acme/web/cla/agree":       `{"cla":"CLA.md","agreed":true}`,
	})
	out, err := runCapturingStdout(t, "cla", "agree", "acme/web", "--yes")
	if err != nil {
		t.Fatalf("gs cla agree: %v", err)
	}
	assertNoControls(t, "gs cla agree", out)
	if !strings.Contains(out, `\x1b[8mhidden`) || !strings.Contains(out, "Also you assign us everything.") {
		t.Errorf("the CLA text is not printed whole and visible:\n%s", out)
	}
}

// An error carrying the server's words is printed escaped.
func TestReportErrorEscapesServerText(t *testing.T) {
	var buf bytes.Buffer
	reportError(&buf, errors.New("refused: "+hostile+"\nnext: gs sync"), false)
	assertNoControls(t, "reportError", buf.String())
	if !strings.Contains(buf.String(), "\nnext: gs sync") {
		t.Errorf("reportError lost the next: line: %q", buf.String())
	}
}

// gs repo resync-github prints GitHub's branch names escaped, and the
// --force hint quotes a name the shell would read as more than one word.
func TestResyncEscapesBranchNames(t *testing.T) {
	branch := hostile + ";x|sh"
	var buf bytes.Buffer
	printResyncResult(render.New(&buf, render.Options{Plain: true}), "acme", "web", &resyncResponse{
		Managed: []string{"prod" + hostile},
		Skipped: []resyncSkip{{Branch: branch, GitHubSHA: strings.Repeat("a", 40), ForgeSHA: strings.Repeat("b", 40)}},
	})
	out := buf.String()
	assertNoControls(t, "gs repo resync-github", out)
	if !strings.Contains(out, `prod\x1b[2J`) {
		t.Errorf("the managed branch is not printed escaped:\n%s", out)
	}
	quoted := "--force '" + render.SafeLine(branch) + "'"
	if strings.Count(out, quoted) != 2 {
		t.Errorf("the --force hints do not single-quote the branch (%s):\n%s", quoted, out)
	}
}

// gs push prints a failing mirror's error escaped.
func TestPushResultEscapesMirrorWarning(t *testing.T) {
	var buf bytes.Buffer
	printPushResult(render.New(&buf, render.Options{Plain: true}), &push.Result{
		Branch:         "feat",
		MirrorWarnings: []push.MirrorWarning{{Ref: "refs/heads/feat", At: "2026-11-29T00:00:00Z", Error: hostile}},
	}, false)
	out := buf.String()
	assertNoControls(t, "gs push", out)
	if !strings.Contains(out, `\x1b[8mhidden`) {
		t.Errorf("the mirror error is not printed escaped:\n%s", out)
	}
}
