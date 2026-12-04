package repocache

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/hooks/unixsock"
)

// HookPath is the commit step's route on the hook socket.
const HookPath = "/reference-transaction"

// The hook's request is git's ref lines as the raw body, with everything
// else in these headers. The lease's reference-transaction stub
// (stubs.InstallLeaseStubs) is one curl call and builds no JSON in sh,
// since a ref name can hold a quote; the server builds the HookRequest.
const (
	HookTokenHeader       = "X-Gitstack-Lease-Token"
	HookStateHeader       = "X-Gitstack-State"
	HookGitDirHeader      = "X-Gitstack-Git-Dir"
	HookCommandHeader     = "X-Gitstack-Command"
	HookReceivePackHeader = "X-Gitstack-Receive-Pack"
	// HookEnvHeader prefixes one header per PushEnv variable:
	// X-Gitstack-Env-GITSTACK_PUSHER_ULID and the rest.
	HookEnvHeader = "X-Gitstack-Env-"
)

// ServeHTTP answers the hook's POST (HookRequestOf): 204 lets git go on,
// 409 refuses with the reason as the body.
func (cs *CommitStep) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST only", http.StatusMethodNotAllowed)
		return
	}
	req, err := HookRequestOf(r)
	if err != nil {
		http.Error(w, "gitstack: bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	if err := cs.Handle(r.Context(), req); err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrRefused) {
			status = http.StatusConflict
		}
		http.Error(w, "gitstack: "+err.Error(), status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxHookBody caps a hook call's ref lines.
var maxHookBody int64 = 64 << 20

// HookRequestOf builds the HookRequest of one hook call: the headers
// above, and git's lines as the body. A body past maxHookBody is refused,
// never cut: cut at a line's end it would parse, and the commit step
// would commit only the refs before the cut while git moves them all.
func HookRequestOf(r *http.Request) (HookRequest, error) {
	lines, err := io.ReadAll(io.LimitReader(r.Body, maxHookBody+1))
	if err != nil {
		return HookRequest{}, err
	}
	if int64(len(lines)) > maxHookBody {
		return HookRequest{}, fmt.Errorf("the hook's ref lines are over %d bytes", maxHookBody)
	}
	req := HookRequest{
		Token:       r.Header.Get(HookTokenHeader),
		State:       r.Header.Get(HookStateHeader),
		GitDir:      commonDir(r.Header.Get(HookGitDirHeader)),
		Command:     r.Header.Get(HookCommandHeader),
		Lines:       string(lines),
		ReceivePack: r.Header.Get(HookReceivePackHeader) != "",
	}
	if req.ReceivePack && req.State == StatePrepared {
		env := map[string]string{}
		for _, k := range PushEnv {
			env[k] = r.Header.Get(HookEnvHeader + k)
		}
		req.Push = pushEnv(env)
	}
	return req, nil
}

// commonDir is the absolute, symlink-free common git dir of the git dir
// a hook ran in: the bare repo itself, or the repo a linked worktree's
// admin dir (<repo>/worktrees/<name>) belongs to, read from its
// commondir file as `git rev-parse --git-common-dir` does. Without it a
// lease's worktree (the revert's) would name its admin dir, and every
// one of its transactions would be refused as the wrong repo. "" stays
// "", which the server refuses.
func commonDir(dir string) string {
	if dir == "" {
		return ""
	}
	dir = filepath.Clean(dir)
	if b, err := os.ReadFile(filepath.Join(dir, "commondir")); err == nil {
		c := strings.TrimSpace(string(b))
		if !filepath.IsAbs(c) {
			c = filepath.Join(dir, c)
		}
		dir = filepath.Clean(c)
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	return dir
}

// RunHook is a hook process's side in Go, for the test binaries that
// stand in for the stub: it sends what the stub sends, git's stdin with
// the state and the environment's lease token, to the commit step on the
// unix socket at sock, and returns the hook's exit status. Any failure to
// reach the server refuses (rule 6: the hook fails closed).
func RunHook(ctx context.Context, sock, state string, stdin io.Reader, getenv func(string) string, stderr io.Writer) int {
	lines, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "gitstack: reference-transaction: read stdin: %v\n", err)
		return 1
	}
	// git sets GIT_DIR for its hooks; receive-pack sets it to ".".
	dir := getenv("GIT_DIR")
	if dir != "" && !filepath.IsAbs(dir) {
		if wd, err := os.Getwd(); err == nil {
			dir = filepath.Join(wd, dir)
		}
	}
	// unixsock.Dial, as the push hooks' client: a socket path past the
	// platform's limit (macOS's is 103 bytes) is dialed by its basename
	// from its folder, the way the server binds it.
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return unixsock.Dial(ctx, sock)
		},
	}}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://hook"+HookPath, bytes.NewReader(lines))
	if err != nil {
		fmt.Fprintf(stderr, "gitstack: reference-transaction: %v\n", err)
		return 1
	}
	req.Header.Set(HookTokenHeader, getenv(gitcmd.LeaseTokenEnv))
	req.Header.Set(HookStateHeader, state)
	req.Header.Set(HookGitDirHeader, dir)
	req.Header.Set(HookCommandHeader, getenv(gitcmd.CommandIDEnv))
	if getenv(ReceivePackEnv) != "" {
		req.Header.Set(HookReceivePackHeader, "1")
		for _, k := range PushEnv {
			req.Header.Set(HookEnvHeader+k, getenv(k))
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(stderr, "gitstack: reference-transaction: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return 0
	}
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	fmt.Fprintf(stderr, "%s", msg)
	return 1
}
