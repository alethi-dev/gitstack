package local

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
)

// SubprocessTimeout bounds every smart-HTTP git subprocess (advertise,
// upload-pack, receive-pack). After it the context cancels and git is
// killed, which also bounds how long a receive-pack can own a quarantine
// directory.
const SubprocessTimeout = 10 * time.Minute

// Transport serves git's smart-HTTP protocol for the repos under one root:
// it runs upload-pack and receive-pack as subprocesses, with GitStack's
// pre- and post-receive hooks enabled for receive-pack and pointed at the
// hook server's socket.
type Transport struct {
	repos      *Server
	hookSocket string
}

var _ gitserver.Transport = (*Transport)(nil)

// NewTransport returns a Transport for the repos under root whose
// receive-pack hooks reach the hook server listening on hookSocket. opts
// configure its Server; WithPublisher is where pushes report repo sizes.
func NewTransport(root, hookSocket string, opts ...Option) *Transport {
	return &Transport{repos: New(root, opts...), hookSocket: hookSocket}
}

// AdvertiseRefs writes the "# service=" pkt-line, a flush, and git's ref
// advertisement for req.Service.
func (t *Transport) AdvertiseRefs(ctx context.Context, req gitserver.TransportRequest, w io.Writer) error {
	switch req.Service {
	case "git-receive-pack":
		return t.advertiseReceivePackUnderCore(ctx, req, w)
	case "git-upload-pack":
		return t.advertiseUploadPackCore(ctx, req, w)
	}
	return fmt.Errorf("unknown git service %q", req.Service)
}

// rpc runs one stateless-rpc exchange of service against repoPath.
// maxPack > 0 sets receive.maxInputSize, which makes git itself abort the
// transfer at the cap and clean up its quarantine, so no partial pack is
// left on disk.
func (t *Transport) rpc(ctx context.Context, service, repoPath string, env []string, maxPack int64, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, SubprocessTimeout)
	defer cancel()

	opts := leaseHooks(ctx, smartHTTPOpts(service, repoPath, t.hookSocket, env))
	if maxPack > 0 {
		opts.Config = append(opts.Config, "-c", fmt.Sprintf("receive.maxInputSize=%d", maxPack))
	}
	cmd := gitcmd.Command(ctx, opts, strings.TrimPrefix(service, "git-"), "--stateless-rpc", repoPath)
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// requestEnv returns the trusted, request-scoped variables the runner
// appends to its sanitized base environment for a smart-HTTP git
// subprocess: the negotiated wire protocol version, the repo being served
// (socket.RepoEnv, so the hooks know it without reading their path) and
// the authenticated pusher's ULID (so the pre-receive hook can attribute
// resolves ops to them) and, for an agent's token, socket.PusherAgentEnv,
// and for a scoped token, socket.PusherTokenEnv. ReceivePack adds the
// per-push token. The ambient process
// environment is deliberately NOT inherited: gitcmd.BaseEnv provides the
// sanitized base.
func requestEnv(req gitserver.TransportRequest) []string {
	var env []string
	if req.Protocol != "" {
		env = append(env, "GIT_PROTOCOL="+req.Protocol)
	}
	env = append(env, socket.RepoEnv(req.Repo)...)
	if req.ActorULID != "" {
		env = append(env, socket.PusherULIDEnv+"="+req.ActorULID)
		if req.ActorAgent {
			env = append(env, socket.PusherAgentEnv+"=1")
		}
		if req.ActorToken != "" {
			env = append(env, socket.PusherTokenEnv+"="+req.ActorToken)
		}
	}
	return env
}

// smartHTTPOpts builds the runner options for a smart-HTTP subprocess.
// Hooks stay disabled for every service except receive-pack, whose GitStack
// pre-/post-receive hooks are the mechanism the push path relies on. When
// they are enabled, the hooks directory is selected explicitly
// (<repo>/hooks) rather than left to git's ambient discovery, and hookSocket
// (the path the hook listener is bound to) is handed to the hooks, which
// call that listener with curl (or the gitstack-server binary).
//
// receive-pack also verifies every pushed object (receive.fsckObjects, with
// gitcmd's historical downgrades). The check protects the clients that later
// clone or fetch from this server, not the server itself: a malformed object
// such as a .gitmodules symlink is refused before any ref moves, instead of
// being stored and re-served to every client. Passed as -c here rather than
// written into each bare repo's config so there is one place to read and
// nothing to backfill on existing repos.
//
// receive-pack leaves the patchset pins out of its ref advertisement
// (receivePackHideConfig), on the advertise and the exchange alike: git
// reads hideRefs in both, and the exchange is where it refuses a push into
// the hidden namespace.
//
// upload-pack serves partial clones (uploadPackFilterConfig), on the
// advertise as well as the exchange, since the advertise is where the
// client learns the server takes filters.
func smartHTTPOpts(service, repoPath, hookSocket string, env []string) gitcmd.Options {
	opts := gitcmd.Options{Env: env}
	if service == "git-upload-pack" {
		opts.Config = append(opts.Config, uploadPackFilterConfig()...)
	}
	if service == "git-receive-pack" {
		opts.Hooks = gitcmd.HooksEnabled
		opts.HooksDir = filepath.Join(repoPath, "hooks")
		opts.Config = append(opts.Config, gitcmd.ReceiveFsckConfig()...)
		opts.Config = append(opts.Config, receivePackHideConfig()...)
		// Request-scoped vars (env) last so they win over any collision.
		opts.Env = append(hookConfigEnv(hookSocket), env...)
	}
	return opts
}

// uploadPackFilterConfig lets clients make partial clones
// (`git clone --filter=blob:none`): the clone leaves out file contents it
// does not check out, and git fetches each one from the server the first
// time a command reads it. Only the blob filters are allowed. A treeless
// clone (tree:0) would make every history command fetch trees one by one,
// and the other kinds (sparse:oid, object:type, combine) have no use here.
// The filter keys live under uploadpackfilter.*, not uploadpack.filter.*.
//
// Those later fetches ask for a file by its object id, which no ref
// advertises. Protocol v2 accepts that as is; v0 refuses it unless
// allowReachableSHA1InWant is set, and a v0 partial clone then fails at its
// own checkout. The setting serves objects reachable from any ref, which
// here is no wider than what the advertise already shows: upload-pack
// hides no refs (no transfer.hideRefs or uploadpack.hideRefs; only
// receive-pack hides the pins), so every ref a reader can reach is one
// they are shown.
func uploadPackFilterConfig() []string {
	return []string{
		"-c", "uploadpack.allowFilter=true",
		"-c", "uploadpackfilter.allow=false",
		"-c", "uploadpackfilter.blob:none.allow=true",
		"-c", "uploadpackfilter.blob:limit.allow=true",
		"-c", "uploadpack.allowReachableSHA1InWant=true",
	}
}

// receivePackHideConfig hides the patchset pins
// (refs/gitstack/reviews/<R>/patchsets/<N>) from a push. They are most of
// a busy repo's refs (9,805 of 10,940 on the gitstack repo, 2026-11-29,
// 89% of the advertisement's bytes), and a pushing client has no use for
// them: gs pushes branches, manifests and lane refs, and only the server
// writes pins, with update-ref. Fetches still see them; gs sync fetches
// pins by name.
//
// On git 2.39 hiding does not take the pins out of receive-pack's
// connectivity check, so a dangling pin still refuses every push and the
// push advertise keeps its look for one (advertiseReceivePackUnderCore).
// The gitbehavior probe TestReceivePackHiddenRefs pins all of this.
func receivePackHideConfig() []string {
	return []string{"-c", "receive.hideRefs=refs/gitstack/reviews/"}
}

// hookConfigEnv returns the server-side variables the pre-/post-receive hooks
// (stubs.InstallBareStubs) receive on top of gitcmd.BaseEnv. It is an
// explicit allowlist, never a copy of the process's GITSTACK_* set: that set
// carries the signing key, GitHub App credentials, Stripe and PostHog secrets,
// and the admin bootstrap handles. The hooks directory is server-written today,
// so nothing user-influenced runs with this environment; the allowlist keeps
// the secrets out of reach if that invariant ever breaks.
//
// Forwarded:
//   - GITSTACK_HOOK_SOCKET (hookcli.SocketEnv): the unix socket the hook
//     listener is bound to, passed through from the config the listener was
//     started with rather than re-derived. Dialing it is the only thing a hook
//     needs, and with it set the hook skips the runtime config loader entirely.
//   - GITSTACK_HOOK_CURL (hookcli.CurlEnv): this server serves the curl
//     stubs' route (hookcli.CurlPath), so the stubs make one curl call
//     instead of starting the server binary. A stub run by an older server,
//     which does not set it, starts the binary as before.
//
// Deliberately not forwarded:
//   - GITSTACK_STORAGE_SCRATCH, GITSTACK_SOCKET, GITSTACK_ENV_FILE, GITSTACK_SECRET_KEY:
//     only the runtime config loader reads them, and the hook no longer runs it
//     once GITSTACK_HOOK_SOCKET is present.
//   - GITSTACK_SERVER_BIN: consulted when the stub is written
//     (stubs.InstallBareStubs bakes the absolute binary path into the script),
//     not when it runs.
//   - GITSTACK_PUSHER_ULID, GITSTACK_PUSHER_AGENT and GITSTACK_PUSHER_TOKEN
//     are request-scoped and arrive via requestEnv.
func hookConfigEnv(hookSocket string) []string {
	return []string{hookcli.SocketEnv + "=" + hookSocket, hookcli.CurlEnv + "=1"}
}
