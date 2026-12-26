package stubs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
)

// TestMain doubles the test binary as gitstack-server's hook command:
// the receive stubs InstallBareStubs writes start the binary that wrote
// them (this one, with GITSTACK_SERVER_BIN unset) as "<binary> hook
// pre-receive" when they do not make the curl call.
func TestMain(m *testing.M) {
	os.Unsetenv("GITSTACK_SERVER_BIN")
	if len(os.Args) >= 3 && os.Args[1] == "hook" {
		os.Exit(hookcli.Run(context.Background(), hookcli.WithKind(os.Args[2])))
	}
	os.Exit(m.Run())
}

// hookCall is one call of a receive stub as the hook server decoded it.
type hookCall struct {
	route string // "json" (the binary) or "raw" (curl)
	kind  string
	req   socket.Request
}

// hookServer serves the hook socket's two front ends at a socket in a
// folder whose name holds a quote and a space: the binary's JSON route,
// decoded as socket's handlers decode it, and the curl stubs' raw route
// (socket.RequestOf), answered as serveRaw answers. h, when not nil,
// replaces the raw route's handler. It returns the socket's path.
func hookServer(t *testing.T, answer socket.Response, h http.HandlerFunc) (string, chan hookCall) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "gs' rx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockDir) })
	sock := filepath.Join(sockDir, "h.sock")
	calls := make(chan hookCall, 8)
	mux := http.NewServeMux()
	for _, kind := range []string{"pre-receive", "post-receive"} {
		mux.HandleFunc("POST /hooks/"+kind, func(w http.ResponseWriter, r *http.Request) {
			var req socket.Request
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, "bad json", 400)
				return
			}
			calls <- hookCall{"json", kind, req}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(answer)
		})
		mux.HandleFunc("POST "+hookcli.CurlPath(kind), func(w http.ResponseWriter, r *http.Request) {
			if h != nil {
				h(w, r)
				return
			}
			req, err := socket.RequestOf(r)
			if err != nil {
				http.Error(w, "remote: error: bad hook request: "+err.Error(), http.StatusBadRequest)
				return
			}
			calls <- hookCall{"raw", kind, req}
			status := http.StatusOK
			if answer.ExitCode != 0 {
				status = hookcli.CurlRefusedStatus
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, answer.Stdout+answer.Stderr)
		})
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { srv.Close() })
	return sock, calls
}

// receiveStubs installs the receive stubs in a new bare-like git dir and
// returns it.
func receiveStubs(t *testing.T) string {
	t.Helper()
	gitDir := filepath.Join(t.TempDir(), "repo.git")
	if err := InstallBareStubs(gitDir); err != nil {
		t.Fatal(err)
	}
	return gitDir
}

// runReceiveStub runs gitDir's kind stub as receive-pack runs it: from
// the git dir with GIT_DIR ".", the lines on stdin, a bare environment
// plus env. It returns the exit code and stdout and stderr together, in
// the order the hook wrote them, which is what receive-pack sends the
// client.
func runReceiveStub(t *testing.T, gitDir, kind, lines string, env ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(filepath.Join(gitDir, "hooks", kind))
	cmd.Dir = gitDir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "GIT_DIR=."}, env...)
	cmd.Stdin = strings.NewReader(lines)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	default:
		t.Fatal(err)
		return -1, ""
	}
}

// pushEnv is a push's hook environment with bytes a shell would mangle
// if it built anything from them: quotes, $, backslashes, spaces, a tab
// and non-ASCII. Leading or trailing spaces would not survive (an HTTP
// header value is trimmed), and no forwarded variable has them: git and
// the server write them all.
func pushEnv(sock string) []string {
	return []string{
		hookcli.SocketEnv + "=" + sock,
		`GIT_QUARANTINE_PATH=/data/it's "q" ünï/objects/tmp_objdir-incoming-$HOME`,
		`GIT_OBJECT_DIRECTORY=/data/it's "q"/objects/tmp_objdir-incoming-\x`,
		`GIT_ALTERNATE_OBJECT_DIRECTORIES="/data/it's \"q\":x/objects"`,
		"GIT_PUSH_OPTION_COUNT=2",
		`GIT_PUSH_OPTION_0=gs-resolves=01H3 'x' "y" $(id)`,
		"GIT_PUSH_OPTION_1=ünï`cöde`",
		"GITSTACK_PUSHER_ULID=01PUSHER",
		"GITSTACK_PUSHER_AGENT=1",
		"GITSTACK_PUSHER_TOKEN=01TOKEN",
		"GITSTACK_PUSH_TOKEN=01PUSH",
		"GITSTACK_REPO_ID=01REPO",
		"GITSTACK_REPO_NAME=acme/it's\tünï`x`",
		"GITSTACK_TRACEPARENT=00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
		"GITSTACK_LEASE_TOKEN=lease-tok",
	}
}

// Lines whose ref names hold every byte a ref name may: quotes, $, a
// backtick, a backslash-free run of punctuation and non-ASCII.
const receiveLines = "0000000000000000000000000000000000000000 1111111111111111111111111111111111111111 refs/heads/it's\"q\"$HOME`id`\n" +
	"1111111111111111111111111111111111111111 2222222222222222222222222222222222222222 refs/heads/ünï/cöde-%41!&|;<>(){}\n" +
	"2222222222222222222222222222222222222222 0000000000000000000000000000000000000000 refs/gitstack/branches/x/manifest\n"

// The curl stub sends the hook server the request the binary sends from
// the same hook run, and prints what the binary prints for the same
// answer: the request of each kind decodes to the same socket.Request,
// and the output and exit code match for an accepted push with output on
// both streams and for a refused one.
func TestReceiveStubsSendWhatTheBinarySends(t *testing.T) {
	for _, answer := range []socket.Response{
		{Stdout: "gs-patchset R1 1 created\n", Stderr: "remote: R1 \"it's\" $x\n", ExitCode: 0},
		{Stderr: "remote: error: the push is refused: it's \"q\"\n", ExitCode: 1},
	} {
		sock, calls := hookServer(t, answer, nil)
		gitDir := receiveStubs(t)
		for _, kind := range []string{"pre-receive", "post-receive"} {
			binCode, binOut := runReceiveStub(t, gitDir, kind, receiveLines, pushEnv(sock)...)
			bin := <-calls
			curlCode, curlOut := runReceiveStub(t, gitDir, kind, receiveLines, append(pushEnv(sock), hookcli.CurlEnv+"=1")...)
			viaCurl := <-calls
			if bin.route != "json" || viaCurl.route != "raw" || bin.kind != kind || viaCurl.kind != kind {
				t.Fatalf("%s: routes %s %s and %s %s", kind, bin.route, bin.kind, viaCurl.route, viaCurl.kind)
			}
			if !reflect.DeepEqual(bin.req, viaCurl.req) {
				t.Errorf("%s: requests differ:\nbinary %+v\ncurl   %+v", kind, bin.req, viaCurl.req)
			}
			if len(viaCurl.req.Updates) != 3 || viaCurl.req.Updates[0].Ref != "refs/heads/it's\"q\"$HOME`id`" ||
				viaCurl.req.GitEnv["GITSTACK_REPO_NAME"] != "acme/it's\tünï`x`" || len(viaCurl.req.GitEnv) != len(hookcli.ForwardedEnv) {
				t.Errorf("%s: curl request %+v", kind, viaCurl.req)
			}
			if a, err := filepath.EvalSymlinks(viaCurl.req.RepoPath); err != nil || a != mustEval(t, gitDir) {
				t.Errorf("%s: repo path %q, want %s", kind, viaCurl.req.RepoPath, gitDir)
			}
			if binCode != curlCode || (binCode == 0) != (answer.ExitCode == 0) || binOut != curlOut {
				t.Errorf("%s: binary exit %d %q, curl exit %d %q", kind, binCode, binOut, curlCode, curlOut)
			}
		}
	}
}

// A variable receive-pack did not set is left out of the request, by
// both stubs: the server tells "unset" from "set" by the key alone.
func TestReceiveStubsLeaveUnsetVariablesOut(t *testing.T) {
	sock, calls := hookServer(t, socket.Response{}, nil)
	gitDir := receiveStubs(t)
	env := []string{hookcli.SocketEnv + "=" + sock, "GITSTACK_REPO_ID=01REPO"}
	if code, out := runReceiveStub(t, gitDir, "pre-receive", "", env...); code != 0 {
		t.Fatalf("binary: exit %d %q", code, out)
	}
	bin := <-calls
	if code, out := runReceiveStub(t, gitDir, "pre-receive", "", append(env, hookcli.CurlEnv+"=1")...); code != 0 {
		t.Fatalf("curl: exit %d %q", code, out)
	}
	viaCurl := <-calls
	want := map[string]string{"GITSTACK_REPO_ID": "01REPO"}
	if !reflect.DeepEqual(bin.req.GitEnv, want) || !reflect.DeepEqual(viaCurl.req.GitEnv, want) ||
		len(bin.req.Updates) != 0 || len(viaCurl.req.Updates) != 0 {
		t.Fatalf("binary %+v, curl %+v", bin.req, viaCurl.req)
	}
}

// The stub starts the server binary, as before, when the server running
// receive-pack did not say it takes the curl call (an older server during
// a deploy or a rollback), when it named no socket, or when curl is not
// on PATH: the binary sends the JSON request every server serves.
func TestReceiveStubsFallBackToTheBinary(t *testing.T) {
	sock, calls := hookServer(t, socket.Response{Stderr: "ok\n"}, nil)
	gitDir := receiveStubs(t)
	line := "1111111111111111111111111111111111111111 2222222222222222222222222222222222222222 refs/heads/main\n"
	t.Run("no curl variable", func(t *testing.T) {
		if code, out := runReceiveStub(t, gitDir, "pre-receive", line, hookcli.SocketEnv+"="+sock); code != 0 || out != "ok\n" {
			t.Fatalf("exit %d %q", code, out)
		}
		if c := <-calls; c.route != "json" {
			t.Fatalf("route %s", c.route)
		}
	})
	t.Run("no curl", func(t *testing.T) {
		cmd := exec.Command(filepath.Join(gitDir, "hooks", "pre-receive"))
		cmd.Dir = gitDir
		cmd.Env = []string{"PATH=" + t.TempDir(), "GIT_DIR=.", hookcli.SocketEnv + "=" + sock, hookcli.CurlEnv + "=1"}
		cmd.Stdin = strings.NewReader(line)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%v %q", err, out)
		}
		if c := <-calls; c.route != "json" {
			t.Fatalf("route %s", c.route)
		}
	})
	t.Run("no socket variable", func(t *testing.T) {
		// The binary then has no socket to dial (the server's binary would
		// read its runtime config for one; this test's refuses at once),
		// as before the curl stub.
		if code, out := runReceiveStub(t, gitDir, "pre-receive", line, hookcli.CurlEnv+"=1"); code == 0 {
			t.Fatalf("exit 0 %q", out)
		}
		if len(calls) != 0 {
			t.Fatal("the server was called")
		}
	})
}

// The curl pre-receive fails closed: no server on the socket, no answer
// in time, and any answer but 2xx exit non-zero, which refuses the push.
// A refusal prints the server's reason exactly; a failure to reach the
// server says so.
func TestReceiveStubsFailClosed(t *testing.T) {
	prev := receiveHookTimeout
	receiveHookTimeout = time.Second
	t.Cleanup(func() { receiveHookTimeout = prev })
	line := "1111111111111111111111111111111111111111 2222222222222222222222222222222222222222 refs/heads/main\n"
	run := func(t *testing.T, sock string) (int, string) {
		return runReceiveStub(t, receiveStubs(t), "pre-receive", line, hookcli.SocketEnv+"="+sock, hookcli.CurlEnv+"=1")
	}

	t.Run("no socket", func(t *testing.T) {
		code, out := run(t, filepath.Join(t.TempDir(), "none.sock"))
		if code == 0 || out != "gitstack: pre-receive: cannot reach the server on its socket (curl exit 7); the push is refused\n" {
			t.Fatalf("exit %d %q", code, out)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		sock, _ := hookServer(t, socket.Response{}, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
		})
		start := time.Now()
		code, out := run(t, sock)
		if code == 0 || time.Since(start) > 5*time.Second || out != "gitstack: pre-receive: no answer from the server within 1 seconds (curl exit 28); the push is refused\n" {
			t.Fatalf("exit %d after %s, %q", code, time.Since(start), out)
		}
	})
	t.Run("refused", func(t *testing.T) {
		msg := "remote: error: another push to this branch is still being recorded\n"
		sock, _ := hookServer(t, socket.Response{Stderr: msg, ExitCode: 1}, nil)
		if code, out := run(t, sock); code == 0 || out != msg {
			t.Fatalf("exit %d %q", code, out)
		}
	})
	for _, status := range []int{http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			sock, _ := hookServer(t, socket.Response{}, func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "remote: the server is starting; try again shortly", status)
			})
			if code, out := run(t, sock); code == 0 || out != "remote: the server is starting; try again shortly\n" {
				t.Fatalf("exit %d %q", code, out)
			}
		})
	}
	t.Run("a redirect", func(t *testing.T) {
		// Not a yes: curl's --fail-with-body passes a 3xx, so the stub
		// makes it an error (--max-redirs 0).
		sock, _ := hookServer(t, socket.Response{}, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		})
		if code, out := run(t, sock); code == 0 || !strings.Contains(out, "(curl exit 47); the push is refused") {
			t.Fatalf("exit %d %q", code, out)
		}
	})
	t.Run("a 204 accepts", func(t *testing.T) {
		// Any 2xx is the server's yes: it answers 2xx only for exit 0
		// (serveRaw).
		sock, _ := hookServer(t, socket.Response{}, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
		if code, out := run(t, sock); code != 0 || out != "" {
			t.Fatalf("exit %d %q", code, out)
		}
	})
}

// A real push through receive-pack, with the stubs as its hooks: the
// client prints the same remote: lines and git's same verdict whichever
// stub ran, for an accepted push and a refused one.
func TestReceiveStubsThroughGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	git := func(t *testing.T, dir string, env []string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), append([]string{"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x"}, env...)...)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	for _, answer := range []socket.Response{
		{Stdout: "gs-patchset R7 1 created\n", Stderr: "remote: it's \"done\"\n"},
		{Stderr: "remote: error: refused for it's \"q\"\n", ExitCode: 1},
	} {
		sock, calls := hookServer(t, answer, nil)
		outs := map[string]string{}
		for _, mode := range []string{"binary", "curl"} {
			root := t.TempDir()
			bare := filepath.Join(root, "r.git")
			if out, err := git(t, root, nil, "init", "-q", "--bare", bare); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if out, err := git(t, bare, nil, "config", "receive.advertisePushOptions", "true"); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if err := InstallBareStubs(bare); err != nil {
				t.Fatal(err)
			}
			work := filepath.Join(root, "w")
			if out, err := git(t, root, nil, "init", "-q", "-b", "main", work); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			if out, err := git(t, work, nil, "commit", "-q", "--allow-empty", "-m", "c"); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			env := []string{hookcli.SocketEnv + "=" + sock}
			if mode == "curl" {
				env = append(env, hookcli.CurlEnv+"=1")
			}
			out, err := git(t, work, env, "push", "-q", "--push-option=it's", bare, "HEAD:refs/heads/it's\"q\"")
			if (err == nil) != (answer.ExitCode == 0) {
				t.Fatalf("%s: push err %v, answer %+v\n%s", mode, err, answer, out)
			}
			outs[mode] = strings.ReplaceAll(out, bare, "<bare>")
			want := map[string]string{"json": "binary", "raw": "curl"}
			n := 2
			if answer.ExitCode != 0 {
				n = 1 // no post-receive for a refused push
			}
			for range n {
				if c := <-calls; want[c.route] != mode {
					t.Fatalf("%s: a %s call", mode, c.route)
				}
			}
		}
		if outs["binary"] != outs["curl"] {
			t.Errorf("client output differs:\nbinary %q\ncurl   %q", outs["binary"], outs["curl"])
		}
		// git pads each remote: line with spaces, so the line is matched
		// without its newline.
		if !strings.Contains(outs["curl"], "remote: "+strings.TrimSuffix(answer.Stderr, "\n")) {
			t.Errorf("client output %q lacks %q", outs["curl"], answer.Stderr)
		}
	}
}

// The stub sends each variable the binary forwards (hookcli.ForwardedEnv)
// under the header the server reads, and posts to the route the server
// serves: a name that drifts apart would send a push's environment
// nowhere.
func TestReceiveStubNamesWhatTheServerReads(t *testing.T) {
	body, err := fs.ReadFile("embed/receive.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(body)
	for _, k := range hookcli.ForwardedEnv {
		if want := `-H "` + hookcli.EnvHeader + k + `: ${` + k + `:-}"`; !strings.Contains(script, want) {
			t.Errorf("the stub does not send %s", want)
		}
	}
	if n := strings.Count(script, `-H "`+hookcli.EnvHeader); n != len(hookcli.ForwardedEnv) {
		t.Errorf("the stub sends %d variables, the binary %d", n, len(hookcli.ForwardedEnv))
	}
	for _, want := range []string{`-H "` + hookcli.GitDirHeader + `: $dir"`, `${` + hookcli.CurlEnv + `:-}`, `${` + hookcli.SocketEnv + `:-}`} {
		if !strings.Contains(script, want) {
			t.Errorf("the stub lacks %s", want)
		}
	}
	gitDir := receiveStubs(t)
	for _, kind := range []string{"pre-receive", "post-receive"} {
		b, err := os.ReadFile(filepath.Join(gitDir, "hooks", kind))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "'http://hook"+hookcli.CurlPath(kind)+"'") {
			t.Errorf("%s does not post to %s", kind, hookcli.CurlPath(kind))
		}
		for _, p := range []string{"@KIND@", "@URL@", "@TIMEOUT@", "@FAILED@", "@GITSTACK_SERVER_BIN@"} {
			if strings.Contains(string(b), p) {
				t.Errorf("%s has %s left", kind, p)
			}
		}
	}
}
