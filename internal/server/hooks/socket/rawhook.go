package socket

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"

	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
)

// hookFunc is one hook's work on a decoded request: pre-receive's
// decision or post-receive's record.
type hookFunc func(r *http.Request, req Request) Response

// serveJSON serves a hook the binary sends (`gitstack-server hook
// <kind>`, hookcli.Run): a JSON Request in, a JSON Response out, always
// 200 once it decodes.
func serveJSON(w http.ResponseWriter, r *http.Request, h hookFunc) {
	var req Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", 400)
		return
	}
	writeJSON(w, h(r, req))
}

// handleRawPreReceive and handleRawPostReceive serve the curl stubs
// (hookcli.CurlPath): the same hooks as handlePreReceive and
// handlePostReceive, on the request RequestOf builds.
func (s *server) handleRawPreReceive(w http.ResponseWriter, r *http.Request) {
	serveRaw(w, r, s.preReceive)
}

func (s *server) handleRawPostReceive(w http.ResponseWriter, r *http.Request) {
	serveRaw(w, r, s.postReceiveHook)
}

// serveRaw serves a hook a curl stub sends. The answer is the hook's
// output as the body, stdout then stderr, which the stub copies to its
// stderr: receive-pack sends a hook's stdout and stderr down the one
// stream to the client, so the client reads the bytes the binary prints.
// The status is the exit code's: 200 for 0, hookcli.CurlRefusedStatus for
// any other, which the stub's `curl --fail-with-body` turns into a
// non-zero exit after printing the body. A request RequestOf refuses is a
// 400, which refuses a pre-receive too.
func serveRaw(w http.ResponseWriter, r *http.Request, h hookFunc) {
	req, err := RequestOf(r)
	if err != nil {
		http.Error(w, "remote: error: bad hook request: "+err.Error(), http.StatusBadRequest)
		return
	}
	res := h(r, req)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if res.ExitCode == 0 {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(hookcli.CurlRefusedStatus)
	}
	_, _ = io.WriteString(w, res.Stdout+res.Stderr)
}

// maxRawHookBody caps a curl stub's ref lines. A body past it is refused,
// never cut: cut at a line's end it would parse, and pre-receive would
// judge only the refs before the cut while git moves them all.
var maxRawHookBody int64 = 64 << 20

// RequestOf builds the Request of a curl stub's call, the one the binary
// would have sent from the same hook run (hookcli.Run): git's lines from
// the raw body, parsed as the binary parses its stdin; the git dir from
// hookcli.GitDirHeader, which the stub made absolute against its working
// directory as the binary does; and each hookcli.ForwardedEnv variable
// from its hookcli.EnvHeader header, kept only when it is not empty, as
// the binary keeps only the set ones.
func RequestOf(r *http.Request) (Request, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxRawHookBody+1))
	if err != nil {
		return Request{}, err
	}
	if int64(len(body)) > maxRawHookBody {
		return Request{}, fmt.Errorf("the hook's ref lines are over %d bytes", maxRawHookBody)
	}
	updates, err := hookcli.ParseUpdates(bytes.NewReader(body))
	if err != nil {
		return Request{}, err
	}
	dir := r.Header.Get(hookcli.GitDirHeader)
	if !filepath.IsAbs(dir) {
		return Request{}, fmt.Errorf("git dir %q is not absolute", dir)
	}
	req := Request{RepoPath: filepath.Clean(dir), Updates: updates, GitEnv: map[string]string{}}
	for _, k := range hookcli.ForwardedEnv {
		if v := r.Header.Get(hookcli.EnvHeader + k); v != "" {
			req.GitEnv[k] = v
		}
	}
	return req, nil
}
