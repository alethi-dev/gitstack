// Package hookcli implements `gitstack-server hook <kind>`. It reads
// receive-pack ref-update lines from stdin, POSTs them as JSON to the unix
// socket, prints the response's stderr/stdout, and returns the exit code.
package hookcli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/hooks/unixsock"
)

// SocketEnv names the variable the serving process sets on receive-pack so
// the hook stubs it runs learn the unix socket its hook listener is bound to.
// It is the only GitStack setting a hook needs, which lets the hook skip the
// runtime config loader (and every secret that loader insists on).
const SocketEnv = "GITSTACK_HOOK_SOCKET"

// SocketFromEnv returns the socket path the serving process handed over via
// SocketEnv, or "" when the variable is unset (a stub run by hand).
func SocketFromEnv() string { return os.Getenv(SocketEnv) }

// The curl stubs' side of the hook socket (stubs.InstallBareStubs). A
// pre-receive or post-receive stub runs one curl call when the serving
// process set CurlEnv: git's lines go as the raw body to CurlPath(kind),
// the git dir as GitDirHeader and each ForwardedEnv variable as
// EnvHeader+name, so no JSON is built in sh (a ref name can hold a
// quote). The server builds the same Request the binary's JSON carries
// (socket.RequestOf) and answers with the hook's output as the body:
// 2xx for exit 0, CurlRefusedStatus for any other exit.
//
// CurlEnv is how a stub knows the server it reaches serves that route.
// A stub that reaches an older server, which never sets it, runs the
// binary as before, so new stubs and old servers mix during a deploy or
// a rollback.
const (
	CurlEnv           = "GITSTACK_HOOK_CURL"
	GitDirHeader      = "X-Gitstack-Git-Dir"
	EnvHeader         = "X-Gitstack-Env-"
	CurlRefusedStatus = 403
)

// CurlPath is the hook socket's route for a curl stub of kind
// ("pre-receive" or "post-receive").
func CurlPath(kind string) string { return "/hooks/raw/" + kind }

type config struct {
	kind   string
	socket string
	gitDir string
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

type Option func(*config)

func WithKind(s string) Option      { return func(c *config) { c.kind = s } }
func WithSocket(s string) Option    { return func(c *config) { c.socket = s } }
func WithGitDir(s string) Option    { return func(c *config) { c.gitDir = s } }
func WithStdin(r io.Reader) Option  { return func(c *config) { c.stdin = r } }
func WithStdout(w io.Writer) Option { return func(c *config) { c.stdout = w } }
func WithStderr(w io.Writer) Option { return func(c *config) { c.stderr = w } }

// Update is one receive-pack line, as the hook server's socket.Update.
type Update struct {
	Old string `json:"old"`
	New string `json:"new"`
	Ref string `json:"ref"`
}

type response struct {
	Stderr   string `json:"stderr"`
	Stdout   string `json:"stdout"`
	ExitCode int    `json:"exit_code"`
}

// Run returns the exit code to pass to os.Exit. 0 = success, 1 = handler
// rejected, 2 = client error.
func Run(ctx context.Context, opts ...Option) int {
	c := config{stdin: os.Stdin, stdout: os.Stdout, stderr: os.Stderr}
	for _, o := range opts {
		o(&c)
	}
	if c.socket == "" {
		c.socket = SocketFromEnv()
	}
	if c.socket == "" {
		fmt.Fprintf(c.stderr, "gitstack-server hook: no socket configured (%s is unset)\n", SocketEnv)
		return 2
	}
	if c.gitDir == "" {
		c.gitDir = os.Getenv("GIT_DIR")
	}
	if !filepath.IsAbs(c.gitDir) {
		wd, _ := os.Getwd()
		c.gitDir = filepath.Join(wd, c.gitDir)
	}

	updates, err := ParseUpdates(c.stdin)
	if err != nil {
		fmt.Fprintf(c.stderr, "gitstack-server hook: parse stdin: %v\n", err)
		return 2
	}
	body, _ := json.Marshal(map[string]any{
		"repo_path": c.gitDir,
		"updates":   updates,
		"git_env":   captureGitEnv(),
	})

	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return unixsock.Dial(ctx, c.socket)
	}}
	client := &http.Client{Transport: tr}

	req, _ := http.NewRequestWithContext(ctx, "POST",
		"http://unix/hooks/"+c.kind, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(c.stderr, "gitstack-server hook: socket: %v\n", err)
		return 2
	}
	defer res.Body.Close()

	var out response
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		fmt.Fprintf(c.stderr, "gitstack-server hook: decode: %v\n", err)
		return 2
	}
	if out.Stdout != "" {
		fmt.Fprint(c.stdout, out.Stdout)
	}
	if out.Stderr != "" {
		fmt.Fprint(c.stderr, out.Stderr)
	}
	return out.ExitCode
}

// ForwardedEnv names the variables of receive-pack's environment both
// hooks hand the server (Request.GitEnv), each only when it is set: the
// binary's captureGitEnv and the curl stub's X-Gitstack-Env-* headers
// (stubs.InstallBareStubs) send the same ones.
//
// GIT_QUARANTINE_PATH, GIT_OBJECT_DIRECTORY and
// GIT_ALTERNATE_OBJECT_DIRECTORIES let the server-side handler read the
// newly pushed objects in receive-pack's quarantine dir. Only
// GIT_PUSH_OPTION_COUNT of the push options goes; the server reads no
// option itself. GITSTACK_PUSHER_ULID and GITSTACK_PUSH_TOKEN are added
// by the upstream HTTP server's git.go: the first from the authenticated
// session so the hook knows who pushed (and GITSTACK_PUSHER_AGENT whether
// with an agent's token, GITSTACK_PUSHER_TOKEN which scoped token), the
// second a per-receive-pack
// token so the hook server can match a pre-receive's in-flight record to
// the receive-pack that exits. GITSTACK_REPO_ID and GITSTACK_REPO_NAME
// name the repo being pushed to (socket.RepoEnv), so the hook server
// never derives it from GIT_DIR. GITSTACK_TRACEPARENT puts the hook's
// spans in the push's trace. GITSTACK_LEASE_TOKEN (gitcmd.LeaseTokenEnv)
// names the write a receive-pack started under a lease runs inside, which
// the hooks rejoin instead of taking the lock again: every push under the
// storage core (storagecore.Install) carries one.
var ForwardedEnv = []string{
	"GIT_QUARANTINE_PATH",
	"GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_PUSH_OPTION_COUNT",
	"GITSTACK_PUSHER_ULID",
	"GITSTACK_PUSHER_AGENT",
	"GITSTACK_PUSHER_TOKEN",
	"GITSTACK_PUSH_TOKEN",
	"GITSTACK_REPO_ID",
	"GITSTACK_REPO_NAME",
	"GITSTACK_TRACEPARENT",
	"GITSTACK_LEASE_TOKEN",
}

// captureGitEnv is the ForwardedEnv variables that are set.
func captureGitEnv() map[string]string {
	out := map[string]string{}
	for _, k := range ForwardedEnv {
		if v := os.Getenv(k); v != "" {
			out[k] = v
		}
	}
	return out
}

// ParseUpdates reads receive-pack's "<old> <new> <ref>" lines, as the
// binary hook reads its stdin and the hook server reads the curl stub's
// body. A ref name holds no ASCII space (git check-ref-format), so any
// line that is not three fields is refused. strings.Fields also splits
// at Unicode spaces, so a ref name holding one (U+00A0) is refused too,
// by both stubs alike.
func ParseUpdates(r io.Reader) ([]Update, error) {
	var out []Update
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 3 {
			return nil, fmt.Errorf("bad receive-pack line: %q", sc.Text())
		}
		out = append(out, Update{Old: fields[0], New: fields[1], Ref: fields[2]})
	}
	return out, sc.Err()
}
