package local

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// Clone and fetch under the cloud storage core
// (docs/design/2026-10-17-cloud-storage.md, Reads, as built): upload-pack
// runs in the repo's read view, the cache synced to the truth, so its ref
// advertisement is the truth's refs and its HEAD the truth's default
// branch (sync points HEAD at repo_state.default_branch). The info/refs
// and POST halves of a fetch may reach different servers; each syncs, so
// the POST's cache is at least as new as the advertisement it follows,
// and objects are never deleted from the truth, so it holds every object
// the advertisement named. Partial clones and their lazy fetches are
// ordinary upload-pack requests with the filter settings of
// uploadPackFilterConfig.

// replayLimit bounds how much of an upload-pack request is kept so the
// request can be run again after the view recovered. A clone's or fetch's
// request is its wants and haves, well under this; a larger one is not
// retried.
const replayLimit = 1 << 20

// RepoExists implements gitserver.Transport: the truth keeps the repo,
// and it is neither deleted nor purged. It is the truth's
// answer, one read of the repo's row (repolock.Exists), and syncs no
// cache: a request for a repo this server has no cache of fills none
// before it is admitted. The advertise or exchange that follows syncs
// the cache itself. A Postgres that cannot answer is the request's error,
// never a not-found.
func (t *Transport) RepoExists(ctx context.Context, repo gitserver.RepoID) error {
	p, err := t.repos.path(repo)
	if err != nil {
		return err
	}
	err = repolock.Exists(ctx, repolock.Repo{ID: repo.ID, Bare: p})
	if errors.Is(err, repolock.ErrRepoGone) {
		return gitserver.ErrRepoNotFound
	}
	return err
}

// advertiseUploadPackCore is AdvertiseRefs for git-upload-pack under the
// storage core. It is not retried: the advertisement names refs and reads
// no object, and it writes as it goes.
func (t *Transport) advertiseUploadPackCore(ctx context.Context, req gitserver.TransportRequest, w io.Writer) error {
	v, err := t.repos.viewRepo(ctx, req.Repo)
	if err != nil {
		return err
	}
	defer v.Close()
	ctx, cancel := context.WithTimeout(ctx, SubprocessTimeout)
	defer cancel()
	cmd := gitcmd.Command(ctx, smartHTTPOpts(req.Service, v.Dir(), t.hookSocket, requestEnv(req)),
		"upload-pack", "--stateless-rpc", "--advertise-refs", v.Dir())
	fmt.Fprintf(w, "%04x# service=%s\n0000", len("# service="+req.Service+"\n")+4, req.Service)
	cmd.Stdout = w
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

// UploadPack runs upload-pack for one fetch or clone exchange, in the
// repo's cache. When upload-pack fails on an object the cache should hold
// (git says so, or the cache lost a pack), the view syncs the cache in
// full; the request runs once
// more when nothing had been written to the client yet and the request
// was small enough to keep. Otherwise the client's fetch fails, and its
// next one finds the cache whole.
func (t *Transport) UploadPack(ctx context.Context, req gitserver.TransportRequest, in io.Reader, out io.Writer) error {
	v, err := t.repos.viewRepo(ctx, req.Repo)
	if err != nil {
		return err
	}
	defer v.Close()
	kept := &keptReader{r: in, limit: replayLimit}
	cw := &writeCounter{w: out}
	err = t.uploadPackIn(ctx, req, v.Dir(), kept, cw)
	if err == nil {
		return nil
	}
	if !v.Recover(ctx, err) || cw.n > 0 || kept.over {
		return err
	}
	return t.uploadPackIn(ctx, req, v.Dir(), io.MultiReader(bytes.NewReader(kept.buf.Bytes()), in), cw)
}

// uploadPackIn runs one upload-pack exchange in the bare repo at dir. A
// failure whose stderr says an object is missing matches
// repocache.ErrMissingObject.
func (t *Transport) uploadPackIn(ctx context.Context, req gitserver.TransportRequest, dir string, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, SubprocessTimeout)
	defer cancel()
	cmd := gitcmd.Command(ctx, smartHTTPOpts(req.Service, dir, t.hookSocket, requestEnv(req)), "upload-pack", "--stateless-rpc", dir)
	stderr := &tailBuffer{limit: 4096}
	cmd.Stdin = in
	cmd.Stdout = out
	cmd.Stderr = io.MultiWriter(os.Stderr, stderr)
	err := cmd.Run()
	if err != nil && repocache.MissingObject(stderr.String()) {
		return fmt.Errorf("%w: upload-pack: %w: %s", repocache.ErrMissingObject, err, strings.TrimSpace(stderr.String()))
	}
	return err
}

// keptReader reads r and keeps the first limit bytes it read, so the
// request can be replayed; over is set once it read more.
type keptReader struct {
	r     io.Reader
	limit int
	buf   bytes.Buffer
	over  bool
}

func (k *keptReader) Read(p []byte) (int, error) {
	n, err := k.r.Read(p)
	if n > 0 && !k.over {
		if k.buf.Len()+n > k.limit {
			k.over = true
			k.buf.Reset()
		} else {
			k.buf.Write(p[:n])
		}
	}
	return n, err
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	b     []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > t.limit {
		t.b = t.b[len(t.b)-t.limit:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}
