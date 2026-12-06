package checkagent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// The agent reads the repo with the git CLI, in a bare repo of its own: it
// fetches the commits it needs by id and reads trees and blobs. It never
// checks files out and never runs anything from the repo (no hooks, no
// filters, no diff drivers), and git reads no config but what is set here.

// repo is a bare repo in a temporary directory.
type repo struct {
	dir string
	env []string
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// validSHA reports whether s is a full commit id.
func validSHA(s string) bool { return shaRe.MatchString(s) }

// zeroSHA reports whether s is the all-zeros id a push of a new ref has as
// its old commit.
func zeroSHA(s string) bool { return s == "" || strings.Trim(s, "0") == "" }

// newRepo makes an empty bare repo under work that fetches with token.
// The token goes to git in its environment, never on a command line.
func newRepo(ctx context.Context, work, token string) (*repo, error) {
	dir, err := os.MkdirTemp(work, "check-agent-")
	if err != nil {
		return nil, err
	}
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	config := [][2]string{
		{"http.extraHeader", "Authorization: Bearer " + token},
		{"http.followRedirects", "false"},
		{"protocol.allow", "never"},
		{"protocol.https.allow", "always"},
		{"protocol.http.allow", "always"},
		{"core.hooksPath", os.DevNull},
		{"core.fsmonitor", "false"},
		{"credential.helper", ""},
		{"fetch.recurseSubmodules", "false"},
	}
	env := []string{
		"HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=",
		"GIT_ATTR_NOSYSTEM=1",
		"LC_ALL=C",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(config)),
	}
	for i, kv := range config {
		env = append(env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", i, kv[0]), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", i, kv[1]))
	}
	r := &repo{dir: filepath.Join(dir, "repo.git"), env: env}
	if _, err := r.git(ctx, 0, "init", "-q", "--bare", r.dir); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return r, nil
}

// remove deletes the repo.
func (r *repo) remove() { os.RemoveAll(filepath.Dir(r.dir)) }

// gitError is a git command that failed: its exit code and what it said.
type gitError struct {
	cmd, msg string
	code     int
}

func (e *gitError) Error() string { return fmt.Sprintf("git %s: %s", e.cmd, e.msg) }

// errTooLarge is git output over the cap a read set.
var errTooLarge = errors.New("git: output over the limit")

// git runs git in the repo and answers its stdout, at most limit bytes (0
// is no limit; past it, errTooLarge with what was read). Its error carries
// git's own message, which names no secret: the token is in the
// environment only.
func (r *repo) git(ctx context.Context, limit int64, args ...string) ([]byte, error) {
	full := append([]string{"--git-dir=" + r.dir}, args...)
	if args[0] == "init" {
		full = args
	}
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = r.env
	cmd.Dir = filepath.Dir(r.dir)
	var stderr bytes.Buffer
	cmd.Stderr = &limitedWriter{w: &stderr, n: 4 << 10}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	var readErr error
	if limit > 0 {
		var n int64
		n, readErr = io.Copy(&buf, io.LimitReader(out, limit+1))
		if readErr == nil && n > limit {
			readErr = errTooLarge
			buf.Truncate(int(limit))
			_ = cmd.Process.Kill()
		}
	} else {
		_, readErr = io.Copy(&buf, out)
	}
	_, _ = io.Copy(io.Discard, out)
	waitErr := cmd.Wait()
	if errors.Is(readErr, errTooLarge) {
		return buf.Bytes(), errTooLarge
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if waitErr != nil {
		ge := &gitError{cmd: args[0], msg: strings.TrimSpace(stderr.String())}
		var exit *exec.ExitError
		if errors.As(waitErr, &exit) {
			ge.code = exit.ExitCode()
		}
		return nil, ge
	}
	return buf.Bytes(), readErr
}

// fetchWithDefault fetches shas and the remote's default branch, with
// their whole history, and answers the default branch's tip.
func (r *repo) fetchWithDefault(ctx context.Context, cloneURL string, shas ...string) (string, error) {
	const ref = "refs/check-agent/default"
	args := append([]string{"fetch", "-q", "--no-tags", "--no-write-fetch-head", cloneURL}, shas...)
	if _, err := r.git(ctx, 0, append(args, "+HEAD:"+ref)...); err != nil {
		return "", err
	}
	out, err := r.git(ctx, 0, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// mergeBase is a and b's merge base; ok false when they share no history.
func (r *repo) mergeBase(ctx context.Context, a, b string) (string, bool, error) {
	out, err := r.git(ctx, 0, "merge-base", a, b)
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		// git merge-base exits 1, saying nothing, when there is none.
		var ge *gitError
		if errors.As(err, &ge) && ge.code == 1 && ge.msg == "" {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimSpace(string(out)), true, nil
}

// blob is the file at path in commit sha, at most limit bytes; ok false
// when there is none.
func (r *repo) blob(ctx context.Context, sha, path string, limit int64) ([]byte, bool, error) {
	if _, err := r.git(ctx, 0, "cat-file", "-e", sha+":"+path); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, nil
	}
	b, err := r.git(ctx, limit, "cat-file", "blob", sha+":"+path)
	return b, err == nil || errors.Is(err, errTooLarge), err
}

// parentOf is sha's first parent, "" when it has none here.
func (r *repo) parentOf(ctx context.Context, sha string) string {
	out, err := r.git(ctx, 0, "rev-parse", "--verify", "-q", sha+"^1")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// emptyTree is the id of the empty tree in the repo's hash.
func (r *repo) emptyTree(ctx context.Context) (string, error) {
	cmd := exec.CommandContext(ctx, "git", "--git-dir="+r.dir, "hash-object", "-t", "tree", "--stdin")
	cmd.Env = r.env
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// limitedWriter keeps the first n bytes written to it.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		_, _ = l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
