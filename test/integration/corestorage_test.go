//go:build integration

package integration_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/oklog/ulid/v2"
)

// Every server the suite boots runs the storage core, the only storage: a
// repo lives in the server's Postgres (GITSTACK_DATABASE_URL, its refs)
// and its folder store (GITSTACK_OBJSTORE, its packs), and every read and
// write of it runs in a cache folder under the server's scratch,
// <GITSTACK_STORAGE_SCRATCH>/core/cache/<repo id>.git. Nothing is written
// to <data dir>/repos.
//
// A test that reads a server's repo behind its back reads that cache
// (serverBare), synced first by a read through the server (syncBare). One
// that sets up a state no request can make (a ref git would never move
// through the hooks) changes the truth: a ref in Postgres under a lease of
// its own (truthMove, truthSetHead), at objects a push through the server
// already put in the store (pushFixtureObjects).

// storageEnv is the storage core's settings for the server whose data dir
// is dataDir: a folder store and a scratch folder of its own, never the
// shared default under os.TempDir. Every server the suite boots takes it.
func storageEnv(dataDir string) []string {
	return []string{
		"GITSTACK_OBJSTORE=file://" + bucketDir(dataDir),
		"GITSTACK_STORAGE_SCRATCH=" + scratchDir(dataDir),
	}
}

// bucketDir is the folder store of the server whose data dir is dataDir.
func bucketDir(dataDir string) string { return filepath.Join(dataDir, "storage", "bucket") }

// scratchDir is the scratch folder of the server whose data dir is
// dataDir.
func scratchDir(dataDir string) string { return filepath.Join(dataDir, "storage", "scratch") }

// cacheRoot holds the repo caches of the server whose data dir is dataDir
// (storagenode's layout).
func cacheRoot(dataDir string) string { return filepath.Join(scratchDir(dataDir), "core", "cache") }

// suiteDataDir is the shared suite server's data dir.
func suiteDataDir() string {
	return filepath.Join(homeDir, ".local", "share", "gs")
}

// gitServer is what a test needs to read a server's repos behind its
// back: its data dir (which finds its database and its caches), its URL,
// and a token that reads every repo the test reads that way.
type gitServer struct {
	dataDir string
	url     string
	token   string
}

// suiteServer is the shared suite server, read as root (a site admin, who
// reads every repo).
func suiteServer() gitServer {
	return gitServer{dataDir: suiteDataDir(), url: serverURL, token: rootToken}
}

// serverRepoID is the stable id the server minted for ns/name, from its
// database.
func serverRepoID(t *testing.T, dataDir, ns, name string) string {
	t.Helper()
	var id string
	if err := openServerDB(t, dataDir).QueryRow(`SELECT id FROM repos WHERE namespace = $1 AND name = $2`, ns, name).Scan(&id); err != nil {
		t.Fatalf("repo %s/%s id: %v", ns, name, err)
	}
	return id
}

// cacheSource is how syncBare brings one cache up to date: a read of its
// repo through its server.
type cacheSource struct {
	srv  gitServer
	qual string
}

// caches holds each cache folder serverBare handed out, by its clean path.
var caches sync.Map

// serverBare is srv's cache of the repo ns/name, synced to the truth: the
// bare repo a test reads what the server wrote. The server keeps it
// current through its own writes, but a test that reads it again after
// more of them calls syncBare first. It must never be written: a write
// behind the server goes to the truth (truthMove).
func serverBare(t *testing.T, srv gitServer, ns, name string) string {
	t.Helper()
	bare := filepath.Join(cacheRoot(srv.dataDir), serverRepoID(t, srv.dataDir, ns, name)+".git")
	caches.Store(filepath.Clean(bare), cacheSource{srv: srv, qual: ns + "/" + name})
	syncBare(t, bare)
	return bare
}

// suiteBare is serverBare on the shared suite server, for repoQual
// ("ns/name").
func suiteBare(t *testing.T, repoQual string) string {
	t.Helper()
	ns, name, _ := strings.Cut(repoQual, "/")
	return serverBare(t, suiteServer(), ns, name)
}

// syncBare brings the cache at bare (from serverBare) up to the truth: an
// ls-remote through its server opens the repo for a read, which syncs the
// cache first.
func syncBare(t *testing.T, bare string) {
	t.Helper()
	v, ok := caches.Load(filepath.Clean(bare))
	if !ok {
		t.Fatalf("syncBare: %s is no server cache from serverBare", bare)
	}
	src := v.(cacheSource)
	authed := strings.Replace(src.srv.url, "http://", "http://gs:"+src.srv.token+"@", 1) + "/" + src.qual + ".git"
	// credential.helper= keeps git from storing the URL's token (on macOS
	// its keychain helper can hang a non-interactive run).
	cmd := exec.Command("git", "-c", "credential.helper=", "ls-remote", "-q", authed)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sync the cache of %s through the server: %v\n%s", src.qual, err, out)
	}
}

// cacheGit runs git in the cache at bare after syncing it: a read of what
// the server wrote.
func cacheGit(t *testing.T, bare string, args ...string) string {
	t.Helper()
	syncBare(t, bare)
	return mustGitIn(t, bare, args...)
}

// truthStore opens the ref tables of the server whose data dir is dataDir.
func truthStore(t *testing.T, dataDir string) *refstore.Store {
	t.Helper()
	refs, err := refstore.Open(context.Background(), dbURLFor(t, dataDir))
	if err != nil {
		t.Fatalf("open the server's ref tables: %v", err)
	}
	t.Cleanup(refs.Close)
	return refs
}

// truthRefs is every live ref of repoID in the truth, by name.
func truthRefs(t *testing.T, dataDir, repoID string) map[string]string {
	t.Helper()
	rows, err := truthStore(t, dataDir).RefRows(context.Background(), repoID)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if r.Target != "" {
			out[r.Name] = r.Target
		}
	}
	return out
}

// truthRepo is repoID's repo_state row in the truth.
func truthRepo(t *testing.T, dataDir, repoID string) refstore.RepoRow {
	t.Helper()
	row, err := truthStore(t, dataDir).RepoRow(context.Background(), repoID)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

// withTruthLease runs fn under repoID's write lease, taken as a fixture of
// its own: the server's writes to the repo wait for it, as for another
// server's. A lease the server holds is waited out.
func withTruthLease(t *testing.T, dataDir, repoID string, fn func(refs *refstore.Store, l refstore.Lease)) {
	t.Helper()
	ctx := context.Background()
	refs := truthStore(t, dataDir)
	holder := "integration-fixture-" + ulid.Make().String()
	deadline := time.Now().Add(30 * time.Second)
	var l refstore.Lease
	for {
		var err error
		l, err = refs.AcquireLease(ctx, repoID, holder, refstore.DefaultLeaseTTL)
		if err == nil {
			break
		}
		if !errors.Is(err, refstore.ErrLeaseHeld) || time.Now().After(deadline) {
			t.Fatalf("take %s's write lease: %v", repoID, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	defer func() {
		if err := refs.ReleaseLease(ctx, l); err != nil {
			t.Errorf("release %s's write lease: %v", repoID, err)
		}
	}()
	fn(refs, l)
}

// truthMove moves ref of repoID in the truth from old to target, behind
// the server: the core's update-ref on the server's repo, a compare and
// swap as git's is. The objects target reaches must already be in the
// store (pushFixtureObjects); every cache picks the move up on its next
// sync.
func truthMove(t *testing.T, dataDir, repoID, ref, old, target string) {
	t.Helper()
	withTruthLease(t, dataDir, repoID, func(refs *refstore.Store, l refstore.Lease) {
		if _, err := refs.Commit(context.Background(), refstore.CommitRequest{
			Lease:   l,
			Updates: []refstore.Update{{Name: ref, Old: old, New: target}},
		}); err != nil {
			t.Fatalf("move %s of %s in the truth: %v", ref, repoID, err)
		}
	})
}

// truthSetHead points repoID's HEAD at branch in the truth, behind the
// server: the core's symbolic-ref HEAD on the server's repo.
func truthSetHead(t *testing.T, dataDir, repoID, branch string) {
	t.Helper()
	withTruthLease(t, dataDir, repoID, func(refs *refstore.Store, l refstore.Lease) {
		if _, err := refs.SetDefaultBranch(context.Background(), l, branch); err != nil {
			t.Fatalf("set %s's HEAD to %s in the truth: %v", repoID, branch, err)
		}
	})
}

// pushFixtureObjects puts the objects sha reaches, from the local repo
// dir, in the suite server's store for repoQual: a push through the server
// to a branch of their own, which stays. A fixture then points the ref it
// means at them with truthMove.
func pushFixtureObjects(t *testing.T, dir, repoQual, sha string) {
	t.Helper()
	branch := "fixture-" + strings.ToLower(ulid.Make().String())
	cmd := exec.Command("git", "-C", dir, "-c", "core.hooksPath="+os.DevNull,
		"push", "-q", serverURL+"/"+repoQual+".git", sha+":refs/heads/"+branch)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("push the fixture's objects to %s: %v\n%s", repoQual, err, out)
	}
}
