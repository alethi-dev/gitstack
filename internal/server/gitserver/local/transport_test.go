package local

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	hookcli "github.com/alethi-dev/gitstack/internal/server/hooks/cli"
	"github.com/alethi-dev/gitstack/internal/server/hooks/stubs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// TestGitReceivePackOptsEnablesFsck asserts receive-pack, and only
// receive-pack, carries receive.fsckObjects plus the shared downgrade list.
func TestGitReceivePackOptsEnablesFsck(t *testing.T) {
	repoPath := "/srv/repos/ns/demo.git"

	rp := smartHTTPOpts("git-receive-pack", repoPath, "/run/hooks.sock", nil)
	joined := strings.Join(rp.Config, " ")
	if !strings.Contains(joined, "-c receive.fsckObjects=true") {
		t.Errorf("receive-pack Config = %q; want receive.fsckObjects=true", joined)
	}
	if want := strings.Join(gitcmd.ReceiveFsckConfig(), " "); !strings.Contains(joined, want) {
		t.Errorf("receive-pack Config = %q; want the gitcmd receive fsck config %q", joined, want)
	}

	up := smartHTTPOpts("git-upload-pack", repoPath, "/run/hooks.sock", nil)
	if j := strings.Join(up.Config, " "); strings.Contains(j, "fsck") {
		t.Errorf("upload-pack Config = %q; want no fsck config (it receives nothing)", j)
	}
}

// TestGitReceivePackOptsSelectsHooks asserts the smart-HTTP hook policy: hooks
// stay disabled for upload-pack, and only receive-pack enables them — with an
// explicit, server-selected hooks directory rather than git's ambient
// discovery.
func TestGitReceivePackOptsSelectsHooks(t *testing.T) {
	repoPath := "/srv/repos/ns/demo.git"

	up := smartHTTPOpts("git-upload-pack", repoPath, "/run/hooks.sock", nil)
	if up.Hooks != gitcmd.HooksDisabled {
		t.Errorf("upload-pack hooks = %v, want disabled", up.Hooks)
	}
	if up.HooksDir != "" {
		t.Errorf("upload-pack HooksDir = %q, want empty", up.HooksDir)
	}

	rp := smartHTTPOpts("git-receive-pack", repoPath, "/run/hooks.sock", nil)
	if rp.Hooks != gitcmd.HooksEnabled {
		t.Errorf("receive-pack hooks = %v, want enabled", rp.Hooks)
	}
	if want := filepath.Join(repoPath, "hooks"); rp.HooksDir != want {
		t.Errorf("receive-pack HooksDir = %q, want %q", rp.HooksDir, want)
	}
}

// TestHookConfigEnvForwardsOnlyAllowlist: the receive-pack environment carries
// the hook socket and the request-scoped pusher, and nothing else from the
// server process, even when that process holds secrets under GITSTACK_*.
func TestHookConfigEnvForwardsOnlyAllowlist(t *testing.T) {
	t.Setenv("GITSTACK_SIGNING_KEY", "fake-signing-key")
	t.Setenv("GITSTACK_STRIPE_SECRET", "sk_test_fake")
	t.Setenv("GITSTACK_SECRET_KEY", "fake-secret")
	t.Setenv("GITSTACK_SOCKET", "/elsewhere/derived.sock")
	t.Setenv("GITSTACK_STORAGE_SCRATCH", "/elsewhere/scratch")

	opts := smartHTTPOpts("git-receive-pack", "/srv/repos/ns/demo.git",
		"/run/hooks.sock", []string{"GITSTACK_PUSHER_ULID=01ULID"})
	want := []string{
		hookcli.SocketEnv + "=/run/hooks.sock",
		hookcli.CurlEnv + "=1",
		"GITSTACK_PUSHER_ULID=01ULID",
	}
	if !slices.Equal(opts.Env, want) {
		t.Fatalf("receive-pack env = %q, want exactly %q", opts.Env, want)
	}
	for _, kv := range opts.Env {
		for _, leaked := range []string{"SIGNING", "STRIPE", "SECRET", "DATA_DIR", "GITSTACK_SOCKET="} {
			if strings.Contains(kv, leaked) {
				t.Errorf("receive-pack env leaks %q", kv)
			}
		}
	}

	// Upload-pack runs no hooks and gets nothing beyond the request env.
	up := smartHTTPOpts("git-upload-pack", "/srv/repos/ns/demo.git", "/run/hooks.sock", nil)
	if len(up.Env) != 0 {
		t.Errorf("upload-pack env = %q, want empty", up.Env)
	}
}

// The curl stubs wait for the server's answer as long as the receive-pack
// running them lives, as the binary they replace did.
func TestReceiveHookTimeoutIsTheSubprocessTimeout(t *testing.T) {
	if got := stubs.ReceiveHookTimeout(); got != SubprocessTimeout {
		t.Fatalf("receive hook stubs wait %s, receive-pack lives %s", got, SubprocessTimeout)
	}
}

// requestEnv carries the wire protocol, the repo (so the hooks never read
// it off their path) and the pusher, whether an agent's token pushed and
// which scoped token, and nothing when the request has none.
func TestRequestEnv(t *testing.T) {
	got := requestEnv(gitserver.TransportRequest{Protocol: "version=2", ActorULID: "01ULID", Repo: testRepo})
	if want := []string{"GIT_PROTOCOL=version=2", "GITSTACK_REPO_ID=" + testRepo.ID, "GITSTACK_REPO_NAME=acme/widgets", "GITSTACK_PUSHER_ULID=01ULID"}; !slices.Equal(got, want) {
		t.Errorf("env = %q; want %q", got, want)
	}
	if got := requestEnv(gitserver.TransportRequest{}); len(got) != 0 {
		t.Errorf("anonymous env = %q; want empty", got)
	}
	got = requestEnv(gitserver.TransportRequest{ActorULID: "01ULID", ActorAgent: true})
	if want := []string{"GITSTACK_PUSHER_ULID=01ULID", "GITSTACK_PUSHER_AGENT=1"}; !slices.Equal(got, want) {
		t.Errorf("agent env = %q; want %q", got, want)
	}
	got = requestEnv(gitserver.TransportRequest{ActorULID: "01ULID", ActorAgent: true, ActorToken: "01TOKEN"})
	if want := []string{"GITSTACK_PUSHER_ULID=01ULID", "GITSTACK_PUSHER_AGENT=1", "GITSTACK_PUSHER_TOKEN=01TOKEN"}; !slices.Equal(got, want) {
		t.Errorf("scoped token env = %q; want %q", got, want)
	}
}

// AdvertiseRefs frames git's advertisement with the "# service=" pkt-line
// and a flush; an unknown repo or service runs nothing.
func TestAdvertiseRefs(t *testing.T) {
	_, root := newFixture(t)
	tr := NewTransport(filepath.Dir(filepath.Dir(filepath.Dir(root))), "/run/hooks.sock")
	var out strings.Builder
	err := tr.AdvertiseRefs(context.Background(), gitserver.TransportRequest{Repo: testRepo, Service: "git-upload-pack"}, &out)
	if err != nil {
		t.Fatal(err)
	}
	if want := "001e# service=git-upload-pack\n0000"; !strings.HasPrefix(out.String(), want) {
		t.Errorf("advertisement starts %q; want %q", out.String()[:min(len(out.String()), 40)], want)
	}
	if !strings.Contains(out.String(), "refs/heads/main") {
		t.Errorf("advertisement lacks refs/heads/main: %q", out.String())
	}

	out.Reset()
	err = tr.AdvertiseRefs(context.Background(), gitserver.TransportRequest{Repo: repotest.RepoID("acme", "missing"), Service: "git-upload-pack"}, &out)
	if !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("missing repo: err = %v; want ErrRepoNotFound", err)
	}
	if err := tr.AdvertiseRefs(context.Background(), gitserver.TransportRequest{Repo: testRepo, Service: "git-nope"}, &out); err == nil {
		t.Error("unknown service: want an error")
	}
	if out.Len() != 0 {
		t.Errorf("a refused advertise wrote %q", out.String())
	}
	if _, err := tr.ReceivePack(context.Background(), gitserver.ReceivePackRequest{
		TransportRequest: gitserver.TransportRequest{Repo: gitserver.RepoID{ID: "../escape"}, Service: "git-receive-pack"},
	}, strings.NewReader(""), io.Discard); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("malformed repo id: err = %v; want ErrRepoNotFound", err)
	}
}
