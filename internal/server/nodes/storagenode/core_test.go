package storagenode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

func TestMain(m *testing.M) { pgtest.Main(m) }

// recordRunner starts no job; it records their names.
type recordRunner struct {
	mu   sync.Mutex
	jobs []string
}

func (r *recordRunner) Start(_ context.Context, j jobs.Job) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs = append(r.jobs, j.Name)
}

// The node installs the storage core: the Locker is repolock's backend,
// its caches and hooks folder are under the storage scratch folder, and
// its jobs are the replay with the checks and maintenance. The storage
// the node hands out is the core's operator view, which reads the truth.
func TestCoreInstalls(t *testing.T) {
	scratch := t.TempDir()
	c := &config.Config{RepoRoot: t.TempDir(), Socket: filepath.Join(t.TempDir(), "h.sock"),
		Storage: config.StorageConfig{
			DatabaseURL: pgtest.URL(t), ObjStore: "file://" + t.TempDir(), Scratch: scratch}}
	r := &recordRunner{}
	out, err := runCore(t.Context(), c, r)
	if err != nil {
		t.Fatalf("runCore: %v", err)
	}
	t.Cleanup(out.Core.Uninstall)
	if out.Core == nil || out.Storage == nil {
		t.Fatalf("output %+v: want the core and its view", out)
	}
	if rep, err := out.Storage.StorageStatus(t.Context(), nil); err != nil || rep.Mode != "core" || rep.Core == nil {
		t.Fatalf("the core's view: %+v %v", rep, err)
	}
	if err := repolock.Exists(t.Context(), repolock.Repo{ID: "01KNOREPO0000000000000000", Bare: "/nowhere.git"}); errors.Is(err, repolock.ErrNoBackend) {
		t.Fatal("the core is not repolock's backend")
	}
	for _, f := range []string{"core/hooks/reference-transaction", "core/hooks/pre-receive", "core/hooks/post-receive"} {
		if _, err := os.Stat(filepath.Join(scratch, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(scratch, "core", "cache")); err != nil {
		t.Errorf("cache root: %v", err)
	}
	// The lease holder's id is kept beside the caches, and names this
	// server's holder.
	if id, err := os.ReadFile(filepath.Join(scratch, "core", "holder")); err != nil {
		t.Errorf("holder id: %v", err)
	} else if rep, err := out.Storage.StorageStatus(t.Context(), nil); err != nil || !strings.HasPrefix(rep.Core.Holder, strings.TrimSpace(string(id))+"-") {
		t.Errorf("the holder %+v does not start from the id %q: %v", rep.Core, id, err)
	}
	for _, want := range []string{"storage-replay-pushes", "storage-cache-evict", "storage-cache-scratch-sweep", "storage-check-written", "storage-compact", "storage-audit"} {
		if !slices.ContainsFunc(r.jobs, func(n string) bool { return strings.HasPrefix(n, want) }) {
			t.Errorf("jobs %v: none named %s", r.jobs, want)
		}
	}
	// The default budget is half the scratch disk.
	total, _, err := health.DiskUsage(scratch)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := out.Core.CacheHealth().Budget, int64(total/100*config.DefaultCacheBudgetPercent); got != want {
		t.Errorf("cache budget %d, want %d (half the scratch disk)", got, want)
	}
}

// A core over a new folder store (a fresh compose self-host: an empty
// database and an empty folder) links the two at its first start, so the
// deleting jobs and the console's link check need no gsadmin storage
// bind. A folder that already holds repo files is left unlinked.
func TestCoreLinksANewFolderStore(t *testing.T) {
	newConfig := func(objs string) *config.Config {
		return &config.Config{RepoRoot: t.TempDir(), Socket: filepath.Join(t.TempDir(), "h.sock"),
			Storage: config.StorageConfig{
				DatabaseURL: pgtest.Fresh(t), ObjStore: "file://" + objs, Scratch: t.TempDir()}}
	}
	linked := func(c *config.Config) bool {
		t.Helper()
		out, err := runCore(t.Context(), c, &recordRunner{})
		if err != nil {
			t.Fatalf("runCore: %v", err)
		}
		defer out.Core.Uninstall()
		rep, err := out.Storage.StorageStatus(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return rep.Linked
	}
	folder := t.TempDir()
	first := newConfig(folder)
	if !linked(first) {
		t.Fatal("a new folder store is not linked after the core's first start")
	}
	if _, err := os.Stat(filepath.Join(folder, "files", "gitstack-binding")); err != nil {
		t.Fatalf("the folder's marker: %v", err)
	}

	used := t.TempDir()
	if err := os.MkdirAll(filepath.Join(used, "files", "repos", "X", "packs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(used, "files", "repos", "X", "packs", "f.pack"), []byte("pack"), 0o644); err != nil {
		t.Fatal(err)
	}
	if linked(newConfig(used)) {
		t.Fatal("a folder holding repo files and no marker was linked without an operator")
	}

	// A linked database over another, empty folder (a restore that did
	// not put /data back, a wrong path) does not start.
	first.Storage.ObjStore = "file://" + t.TempDir()
	_, err := runCore(t.Context(), first, &recordRunner{})
	if !errors.Is(err, repocache.ErrMarkerMissing) || !strings.Contains(err.Error(), "gitstack-server storage bind") {
		t.Fatalf("a linked database over a folder with no marker: %v, want ErrMarkerMissing naming storage bind", err)
	}

	// A copy of the linked database (a dump loaded elsewhere) over the
	// linked folder does not start, and names the command that adopts.
	first.Storage.ObjStore = "file://" + folder
	first.Storage.DatabaseURL = pgtest.Clone(t, first.Storage.DatabaseURL)
	_, err = runCore(t.Context(), first, &recordRunner{})
	if !errors.Is(err, repocache.ErrBindingMismatch) || !strings.Contains(err.Error(), "gitstack-server storage bind") {
		t.Fatalf("a copy of the linked database: %v, want ErrBindingMismatch naming storage bind", err)
	}
}

// Only a folder store is linked at start; a bucket is linked by hand.
func TestOnlyAFolderStoreLinksItself(t *testing.T) {
	for raw, want := range map[string]bool{
		"file:///data/objects": true,
		"s3://bucket/prefix/":  false,
		"S3://bucket":          false,
		"":                     false,
	} {
		if got := linksItself(raw); got != want {
			t.Errorf("linksItself(%q) = %v, want %v", raw, got, want)
		}
	}
}

// A core that cannot run stops the server: a setting it cannot use, or
// storage it cannot reach. Nothing is installed as repolock's backend.
func TestCoreThatCannotRunStopsTheServer(t *testing.T) {
	bad := &config.Config{RepoRoot: t.TempDir(),
		Storage: config.StorageConfig{ConfigError: "GITSTACK_OBJSTORE is not set"}}
	if _, err := runCore(t.Context(), bad, &recordRunner{}); !errors.Is(err, errCoreConfig) || !strings.Contains(err.Error(), "GITSTACK_OBJSTORE") {
		t.Fatalf("a core with a bad setting: %v", err)
	}
	unreachable := &config.Config{RepoRoot: t.TempDir(), Socket: filepath.Join(t.TempDir(), "h.sock"),
		Storage: config.StorageConfig{Scratch: t.TempDir(),
			DatabaseURL: "postgres://nobody:x@127.0.0.1:1/none?sslmode=disable&connect_timeout=2", ObjStore: "file://" + t.TempDir()}}
	if _, err := runCore(t.Context(), unreachable, &recordRunner{}); err == nil {
		t.Fatal("a core whose database is unreachable started")
	}
	if err := repolock.Exists(t.Context(), repolock.Repo{ID: "01KNOREPO0000000000000000", Bare: "/nowhere.git"}); !errors.Is(err, repolock.ErrNoBackend) {
		t.Fatalf("a core that did not start left a backend installed: %v", err)
	}
}

// The cache budget is GITSTACK_STORAGE_CACHE_BUDGET's size, or its share
// of the scratch disk's size (half when unset); a disk whose size cannot
// be read stops the core rather than run it with no budget.
func TestCacheBudget(t *testing.T) {
	disk := func(total uint64, err error) func(string) (uint64, uint64, error) {
		return func(string) (uint64, uint64, error) { return total, total / 2, err }
	}
	for _, tc := range []struct {
		name string
		sc   config.StorageConfig
		disk func(string) (uint64, uint64, error)
		want int64
		err  string
	}{
		{name: "a size", sc: config.StorageConfig{CacheBudgetBytes: 20 << 30}, disk: disk(0, errors.New("unused")), want: 20 << 30},
		{name: "a share", sc: config.StorageConfig{CacheBudgetPercent: 40}, disk: disk(1000, nil), want: 400},
		{name: "unset is half", sc: config.StorageConfig{}, disk: disk(1000, nil), want: 500},
		{name: "a disk that cannot be read", sc: config.StorageConfig{CacheBudgetPercent: 50}, disk: disk(0, errors.New("statfs failed")),
			err: "read the size of the scratch disk"},
		{name: "a disk of no size", sc: config.StorageConfig{CacheBudgetPercent: 50}, disk: disk(0, nil), err: "set a size instead"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := cacheBudgetOn(tc.sc, t.TempDir(), tc.disk)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("budget %d, err %v; want %q", got, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("budget %d, err %v; want %d", got, err, tc.want)
			}
		})
	}
}

// config's floor for GITSTACK_STORAGE_DELETE_AGE is the core's own
// (repocache.MinDeleteAge), which app code cannot import.
func TestMinDeleteAgeIsTheCores(t *testing.T) {
	if config.MinStorageDeleteAge != repocache.MinDeleteAge {
		t.Fatalf("config.MinStorageDeleteAge %s, repocache.MinDeleteAge %s", config.MinStorageDeleteAge, repocache.MinDeleteAge)
	}
}
