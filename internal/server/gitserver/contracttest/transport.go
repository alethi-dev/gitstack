package contracttest

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// serveGit serves repo over git's smart-HTTP protocol by bridging each
// request to tr, the way the app's transport handler does minus its
// authentication and limits, and returns the repo's clone URL. Pushes
// carry pusherULID as the actor.
func serveGit(t *testing.T, tr gitserver.Transport, repo gitserver.RepoID) string {
	t.Helper()
	mux := http.NewServeMux()
	request := func(r *http.Request, service string) gitserver.TransportRequest {
		return gitserver.TransportRequest{Repo: repo, Service: service, Protocol: r.Header.Get("Git-Protocol"), ActorULID: pusherULID}
	}
	mux.HandleFunc("GET /repo.git/info/refs", func(w http.ResponseWriter, r *http.Request) {
		service := r.URL.Query().Get("service")
		w.Header().Set("Content-Type", "application/x-"+service+"-advertisement")
		w.Header().Set("Cache-Control", "no-cache")
		if err := tr.AdvertiseRefs(r.Context(), request(r, service), w); err != nil {
			t.Errorf("AdvertiseRefs(%s): %v", service, err)
		}
	})
	mux.HandleFunc("POST /repo.git/{service}", func(w http.ResponseWriter, r *http.Request) {
		service := r.PathValue("service")
		body := io.Reader(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer gz.Close()
			body = gz
		}
		w.Header().Set("Content-Type", "application/x-"+service+"-result")
		var err error
		switch service {
		case "git-upload-pack":
			err = tr.UploadPack(r.Context(), request(r, service), body, w)
		case "git-receive-pack":
			_, err = tr.ReceivePack(r.Context(), gitserver.ReceivePackRequest{TransportRequest: request(r, service)}, body, w)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			t.Logf("%s: %v", service, err)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + "/repo.git"
}

// client runs a git client in dir with a clean configuration and a fixed
// identity.
func client(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + os.TempDir(),
		"GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=Ada", "GIT_AUTHOR_EMAIL=ada@example.com",
		"GIT_COMMITTER_NAME=Ada", "GIT_COMMITTER_EMAIL=ada@example.com",
		"GIT_AUTHOR_DATE=" + createdAt, "GIT_COMMITTER_DATE=" + createdAt,
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return strings.TrimSpace(out.String()), err
}

func mustClient(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := client(t, dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// runTransport checks gitserver.Transport with a real git client: a clone
// and fetch through AdvertiseRefs and UploadPack, a push through
// ReceivePack that asks the app first, and a push the app refuses.
func runTransport(t *testing.T, newImpl Factory) {
	ctx := context.Background()
	s := newSeeded(t, newImpl)
	tr := s.impl.Transport
	url := serveGit(t, tr, s.repo)
	work := t.TempDir()
	clone := filepath.Join(work, "clone")

	t.Run("RepoExists", func(t *testing.T) {
		if err := tr.RepoExists(ctx, s.repo); err != nil {
			t.Errorf("RepoExists = %v", err)
		}
		wantErr(t, "RepoExists of a missing repo", tr.RepoExists(ctx, newRepoID(t, "acme", "missing")), gitserver.ErrRepoNotFound)
	})

	t.Run("Clone", func(t *testing.T) {
		for _, proto := range []string{"0", "2"} {
			dst := clone
			if proto == "0" {
				dst = filepath.Join(work, "clone-v0")
			}
			mustClient(t, work, "-c", "protocol.version="+proto, "clone", "--quiet", url, dst)
			if got := mustClient(t, dst, "rev-parse", "HEAD", "origin/feature"); got != s.c[1]+"\n"+s.c[3] {
				t.Errorf("protocol v%s clone: HEAD, origin/feature = %q; want c1, c3", proto, got)
			}
			if got := mustClient(t, dst, "symbolic-ref", "HEAD"); got != "refs/heads/main" {
				t.Errorf("protocol v%s clone checked out %s, want main", proto, got)
			}
		}
		ls := mustClient(t, work, "ls-remote", url)
		for _, want := range []string{s.c[1] + "\tHEAD", s.c[1] + "\trefs/heads/main", s.c[3] + "\trefs/heads/feature"} {
			if !strings.Contains(ls, want) {
				t.Errorf("ls-remote lacks %q:\n%s", want, ls)
			}
		}
		// A partial clone fetches file contents on demand.
		partial := filepath.Join(work, "partial")
		mustClient(t, work, "clone", "--quiet", "--filter=blob:none", "--no-checkout", url, partial)
		if got := mustClient(t, partial, "show", s.c[0]+":src/foo.go"); got != "package foo" {
			t.Errorf("partial clone read %q", got)
		}
	})

	t.Run("Push", func(t *testing.T) {
		if _, err := os.Stat(clone); err != nil {
			t.Skip("needs the clone")
		}
		if err := os.WriteFile(filepath.Join(clone, "pushed.txt"), []byte("pushed\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mustClient(t, clone, "add", "pushed.txt")
		mustClient(t, clone, "commit", "--quiet", "-m", "pushed")
		sha := mustClient(t, clone, "rev-parse", "HEAD")
		mustClient(t, clone, "push", "--quiet", "origin", "HEAD:refs/heads/plain")

		refs, err := s.impl.Reads.Refs(ctx, s.repo)
		if err != nil {
			t.Fatal(err)
		}
		if !hasBranch(refs, "plain", sha) {
			t.Errorf("after the push Refs = %+v; want plain at %s", refs.Branches, sha)
		}
		var asked bool
		for _, p := range s.cb.Pushes() {
			if slices.Contains(p.Refs, "refs/heads/plain") && p.PusherULID == pusherULID && p.Repo.ID == s.repo.ID {
				asked = true
			}
		}
		if !asked {
			t.Errorf("AuthorizePush never saw the push of plain: %+v", s.cb.Pushes())
		}

		// A fetch sees the pushed branch.
		mustClient(t, filepath.Join(work, "clone-v0"), "fetch", "--quiet", "origin")
		if got := mustClient(t, filepath.Join(work, "clone-v0"), "rev-parse", "origin/plain"); got != sha {
			t.Errorf("fetch: origin/plain = %s, want %s", got, sha)
		}
	})

	// A stacked push of a branch and its manifest, through the real hooks:
	// the review is recorded in the push's post-receive (from git, or by
	// catching the branch up on a repo whose review data is in Postgres)
	// and the client reads the gs-patchset line back; a second push is
	// recorded on its own, as the next patchset of the next push.
	t.Run("ManifestPush", func(t *testing.T) {
		if _, err := os.Stat(clone); err != nil {
			t.Skip("needs the clone")
		}
		mustClient(t, clone, "checkout", "--quiet", "-b", "stacked", s.c[1])
		// The review the pushes name, carved first as gs review create
		// carves it: a manifest may name only a review number the repo
		// handed out.
		mustClient(t, clone, "push", "--quiet", "origin", "HEAD:refs/heads/stacked")
		carved, err := s.impl.Stacks.CarveReview(ctx, gitserver.CarveRequest{
			Repo: s.repo, Branch: "stacked", Title: "stacked", DefaultBranch: "main", AuthorULID: pusherULID})
		if err != nil {
			t.Fatal(err)
		}
		id := carved.Review.ReviewID
		push := func(n int) string {
			t.Helper()
			if err := os.WriteFile(filepath.Join(clone, "stacked.txt"), []byte(fmt.Sprintf("stacked %d\n", n)), 0o644); err != nil {
				t.Fatal(err)
			}
			mustClient(t, clone, "add", "stacked.txt")
			mustClient(t, clone, "commit", "--quiet", "-m", fmt.Sprintf("stacked %d", n))
			tip := mustClient(t, clone, "rev-parse", "HEAD")
			body := fmt.Sprintf(`{"branch":"stacked","branch_tip":%q,"reviews":[{"review_id":%q,"tip_sha":%q}]}`, tip, id, tip)
			path := filepath.Join(work, fmt.Sprintf("manifest-%d.json", n))
			if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			blob := mustClient(t, clone, "hash-object", "-w", path)
			return mustClient(t, clone, "push", "--force", "origin", "HEAD:refs/heads/stacked", "+"+blob+":refs/gitstack/branches/stacked/manifest")
		}
		if out := push(1); !strings.Contains(out, "gs-patchset "+id+" 1 initial P1") {
			t.Errorf("first push printed:\n%s\nwant its gs-patchset line", out)
		}
		if out := push(2); !strings.Contains(out, "gs-patchset "+id+" 2 fast_forward P2") {
			t.Errorf("second push printed:\n%s\nwant its own gs-patchset line", out)
		}
		rec, err := s.impl.Reviews.Review(ctx, s.repo, id)
		if err != nil {
			t.Fatal(err)
		}
		if ps := rec.Review.Patchsets; len(ps) != 2 || ps[0].PushedByULID != pusherULID || ps[1].BranchPushID != "P2" {
			t.Errorf("%s patchsets = %+v", id, ps)
		}
	})

	t.Run("RefusedPush", func(t *testing.T) {
		if _, err := os.Stat(clone); err != nil {
			t.Skip("needs the clone")
		}
		s.cb.SetRefusePush(true)
		defer s.cb.SetRefusePush(false)
		mustClient(t, clone, "commit", "--quiet", "--allow-empty", "-m", "refused")
		out, err := client(t, clone, "push", "origin", "HEAD:refs/heads/refused")
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("refused push: err = %v\n%s", err, out)
		}
		if !strings.Contains(out, "refused by the contract suite") {
			t.Errorf("refused push did not relay the app's message:\n%s", out)
		}
		refs, err := s.impl.Reads.Refs(ctx, s.repo)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range refs.Branches {
			if b.Name == "refused" {
				t.Errorf("refused push created %+v", b)
			}
		}
	})
}

func hasBranch(refs gitserver.Refs, name, sha string) bool {
	for _, b := range refs.Branches {
		if b.Name == name && b.SHA == sha {
			return true
		}
	}
	return false
}
