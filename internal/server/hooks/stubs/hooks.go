// Package stubs owns the embedded pre/post-receive shell stubs and the
// installer that puts them into a bare repo's hooks dir.
package stubs

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

//go:embed embed/receive.sh embed/reference-transaction.sh
var fs embed.FS

// InstallBareStubs writes pre-receive and post-receive into <gitDir>/hooks/.
// gitDir is the bare repo's GIT_DIR (e.g. /.../repos/foo.git).
func InstallBareStubs(gitDir string) error {
	return writeReceiveStubs(filepath.Join(gitDir, "hooks"))
}

// receiveHookTimeout is how long a curl stub waits for the server's
// answer: 10 minutes, local.SubprocessTimeout, the most the receive-pack
// running the hook lives. The binary it replaces set no timeout of its
// own, so receive-pack's end was its bound too; a test there keeps the
// two in step. A var so tests can shorten it.
var receiveHookTimeout = 10 * time.Minute

// ReceiveHookTimeout is receiveHookTimeout, for that test.
func ReceiveHookTimeout() time.Duration { return receiveHookTimeout }

// writeReceiveStubs writes pre-receive and post-receive into hooksDir:
// embed/receive.sh for each kind. Each is one curl call to the hook
// socket's hookcli.CurlPath(kind) when the serving process set
// hookcli.CurlEnv and curl is on PATH, and runs the server binary
// otherwise (an older server, or a host without curl). Both fail closed.
func writeReceiveStubs(hooksDir string) error {
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		return fmt.Errorf("hooks dir: %w", err)
	}
	body, err := fs.ReadFile("embed/receive.sh")
	if err != nil {
		return fmt.Errorf("read receive embed: %w", err)
	}
	for _, kind := range []string{"pre-receive", "post-receive"} {
		failed := "the push is refused"
		if kind == "post-receive" {
			failed = "the push is in, but the server did not record it"
		}
		script := strings.NewReplacer(
			"@GITSTACK_SERVER_BIN@", shellQuote(serverBinary()),
			"@KIND@", kind,
			"@URL@", shellQuote("http://hook"+hookcli.CurlPath(kind)),
			"@TIMEOUT@", strconv.FormatFloat(receiveHookTimeout.Seconds(), 'f', -1, 64),
			"@FAILED@", shellQuote(failed),
		).Replace(string(body))
		if err := writeExecutable(filepath.Join(hooksDir, kind), []byte(script)); err != nil {
			return err
		}
	}
	return nil
}

// leaseHookTimeout is how long the lease's reference-transaction hook
// waits for the commit step's answer: 5 minutes, since a prepared call
// can upload a pack. A var so tests can shorten it.
var leaseHookTimeout = 5 * time.Minute

// InstallLeaseStubs writes the hooks folder of the cloud storage core
// (repocache.Options.HooksDir) at dir: the folder every git command under
// a write lease runs. It holds the reference-transaction hook, which hands
// each ref transaction that names a stored ref (repocache.Stored, whose
// rule the hook is built from) to the commit step on the unix socket at
// socket (route repocache.HookPath) with one curl call, and answers the rest
// itself as the commit step would, with exit 0 and no call: a transaction
// of unstored names only (a rebase's HEAD moves), and any state but
// prepared, committed and aborted. It also holds receive-pack's
// pre-receive and post-receive, the same stubs InstallBareStubs writes,
// since a push under the core runs receive-pack in the repo's cache with
// this folder as its hooks. The commit step decides what git may write,
// so the hook fails closed (rule 6): for a stored ref, without curl on
// PATH, a socket that does not answer, no answer within leaseHookTimeout
// or any answer but 2xx, git aborts the transaction. Each file is
// replaced whole, so a git command running meanwhile sees the old stub or
// the new one.
func InstallLeaseStubs(dir, socket string) error {
	if err := writeReceiveStubs(dir); err != nil {
		return err
	}
	body, err := fs.ReadFile("embed/reference-transaction.sh")
	if err != nil {
		return fmt.Errorf("read reference-transaction embed: %w", err)
	}
	sockDir, sockBase := filepath.Split(socket)
	if sockDir == "" {
		sockDir = "."
	}
	stored, unstored := repocache.StoredNamespaces()
	script := strings.NewReplacer(
		"@SOCKET_DIR@", shellQuote(sockDir),
		"@SOCKET_BASE@", shellQuote("./"+sockBase),
		"@URL@", shellQuote("http://hook"+repocache.HookPath),
		"@TIMEOUT@", strconv.FormatFloat(leaseHookTimeout.Seconds(), 'f', -1, 64),
		"@STORED@", prefixPattern(stored),
		"@UNSTORED@", prefixPattern(unstored...),
	).Replace(string(body))
	return writeExecutable(filepath.Join(dir, "reference-transaction"), []byte(script))
}

// prefixPattern is a sh case pattern matching any word that starts with
// one of prefixes, each quoted so it matches only itself.
func prefixPattern(prefixes ...string) string {
	pats := make([]string, len(prefixes))
	for i, p := range prefixes {
		pats[i] = shellQuote(p) + "*"
	}
	return strings.Join(pats, " | ")
}

// writeExecutable replaces path with body, mode 0755, through a rename.
func writeExecutable(path string, body []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, body, 0o755); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(path), err)
	}
	return nil
}

func serverBinary() string {
	if p := os.Getenv("GITSTACK_SERVER_BIN"); p != "" {
		return p
	}
	if p, err := os.Executable(); err == nil && p != "" {
		if abs, aerr := filepath.Abs(p); aerr == nil {
			return abs
		}
		return p
	}
	return "gitstack-server"
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}
