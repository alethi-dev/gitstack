package storagenode

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storageview"
	"github.com/alethi-dev/gitstack/internal/server/health"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// The storage core (docs/design/2026-10-17-cloud-storage.md, step 6, the
// flip), the only storage: Postgres and the bucket are the truth, and
// every write takes the repo's lease and runs in this server's cache of
// it.
//
// Everything the core keeps on disk is on the server's own disk, under
// the storage scratch folder (GITSTACK_STORAGE_SCRATCH): the caches, the
// hooks folder every leased git command runs, the integrity checks'
// rebuilds and an import's clone (the cache root's work folders). The
// core's jobs are the checks and maintenance: the 15-minute and daily
// integrity checks, compaction, the orphan sweep, the tombstone cleanup,
// the purge and the daily audit, beside the core's own: the replay of
// pushes whose post-receive never ran, the caches' eviction down to
// their budget (GITSTACK_STORAGE_CACHE_BUDGET, half the scratch disk by
// default), and the sweep of a killed git's scratch out of idle caches.
//
// A core that cannot start stops the server: there is no other storage
// to serve repos from.

// runCore is the node's work: the installed core and its operator view
// (storageview.Open), which the admin storage views and the server_health
// reading read, or the error that stops the server.
func runCore(ctx context.Context, c *config.Config, r jobs.Runner) (Output, error) {
	sc := c.Storage
	if sc.ConfigError != "" {
		return Output{}, fmt.Errorf("%w: %s", errCoreConfig, sc.ConfigError)
	}
	if sc.Warning != "" {
		log.Warn("storage settings " + sc.Warning)
	}
	core, view, err := startCore(ctx, c, r)
	if err != nil {
		return Output{}, err
	}
	return Output{Core: core, Storage: view}, nil
}

// linksItself reports whether the core links its store to the database
// at its first start (storagecore.Options.LinkNew): a folder store
// (GITSTACK_OBJSTORE=file://), a self-host's, made beside its database
// by compose. A bucket is linked by hand with gsadmin storage bind.
func linksItself(objStore string) bool {
	return strings.HasPrefix(objStore, "file://")
}

// startCore installs the storage core over c's storage settings and
// starts its jobs on r, and opens its operator view. Its errors stop the
// server.
func startCore(ctx context.Context, c *config.Config, r jobs.Runner) (*storagecore.Core, *storageview.View, error) {
	sc := c.Storage
	base, err := coreBase(c)
	if err != nil {
		return nil, nil, err
	}
	// The core folder's holder id, made per process
	// (storagecore.ProcessHolder): Install frees only the leases of
	// <id>-d<deployment>..., a crashed process of this deploy's (off
	// Railway, of this boot's). The file lives as long as the caches
	// beside it: a container restarted keeps it, and a new container
	// makes a new one, whose leases its predecessor left expire by their
	// TTL.
	id, err := storagecore.HolderID(base)
	if err != nil {
		return nil, nil, fmt.Errorf("storage core: holder identity: %w", err)
	}
	holder := storagecore.ProcessHolder(id, os.Getenv)
	refs, err := refstore.OpenWith(ctx, sc.DatabaseURL, schemaver.ForServer(c.Hosted))
	if err != nil {
		return nil, nil, fmt.Errorf("storage core: the ref tables: %w", err)
	}
	objs, err := objstore.Open(sc.ObjStore, os.Getenv)
	if err != nil {
		refs.Close()
		return nil, nil, fmt.Errorf("storage core: the bucket: %w", err)
	}
	// Each bucket call a request waits on counts on its span
	// (gs.bucket.count), as its Postgres round trips do.
	objs = objstore.Counted(objs)
	budget, err := cacheBudget(sc, base)
	if err != nil {
		refs.Close()
		return nil, nil, err
	}
	if w := sc.RailwayCacheBudgetWarning(); w != "" && config.RunningOnRailway(os.Getenv) {
		log.Warn("storage core: "+w, "cache_budget_bytes", budget)
	}
	logger := log.L()
	core, err := storagecore.Install(ctx, r, storagecore.Options{
		Refs: refs, Objects: objs,
		Root:       filepath.Join(base, "cache"),
		HooksDir:   filepath.Join(base, "hooks"),
		SpoolDir:   filepath.Join(base, "spool"),
		LinkNew:    linksItself(sc.ObjStore),
		Holder:     holder,
		HookSocket: c.Socket,
		Config:     c,
		Jobs: storagecore.StorageJobs(storagecore.JobOptions{Refs: refs, Objects: objs,
			Checks: filepath.Join(base, "checks"), DeleteAge: sc.DeleteAge, Deletes: sc.Deletes}),
		CacheBudget:      budget,
		Logger:           logger,
		StallAfterUpload: sc.StallAfterUpload,
		StallAfterCommit: sc.StallAfterCommit,
	})
	if err != nil {
		refs.Close()
		return nil, nil, err
	}
	view, err := storageview.Open(storageview.Config{Refs: refs, Objects: objs, Manager: core.Manager, Holder: holder,
		Checks: filepath.Join(base, "checks"), DeleteAge: deleteAge(sc), Deletes: sc.Deletes,
		HintEnv: storageHintEnv(c.Auth.DevAuth)})
	if err != nil {
		core.Uninstall()
		refs.Close()
		return nil, nil, fmt.Errorf("storage core: its operator view: %w", err)
	}
	log.Info("storage core on: Postgres and the bucket are the truth; writes run in this server's caches under the repo's lease",
		"objstore", redactObjStore(sc.ObjStore), "caches", filepath.Join(base, "cache"), "holder", holder,
		"cache_budget", sc.CacheBudget(), "cache_budget_bytes", budget,
		"deletes", onOff(sc.Deletes), "delete_age", deleteAge(sc).String())
	if sc.StallAfterUpload > 0 || sc.StallAfterCommit > 0 {
		log.Warn("storage core: crash drill on, every commit step waits under the repo's lease",
			"after_upload", sc.StallAfterUpload.String(), "after_commit", sc.StallAfterCommit.String())
	}
	return core, view, nil
}

// coreBase is the core's folder on the server's own disk,
// <GITSTACK_STORAGE_SCRATCH>/core, made when missing.
func coreBase(c *config.Config) (string, error) {
	base := c.Storage.CoreFolder()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("storage core: its folder: %w", err)
	}
	return base, nil
}

// cacheBudget is the caches' budget in bytes: GITSTACK_STORAGE_CACHE_BUDGET
// as a size, or as a percentage of the size of the disk that holds base,
// the core's folder on the scratch disk (50% when unset). A disk whose size
// cannot be read stops the core: a core with no budget would fill it.
func cacheBudget(sc config.StorageConfig, base string) (int64, error) {
	return cacheBudgetOn(sc, base, health.DiskUsage)
}

func cacheBudgetOn(sc config.StorageConfig, base string, usage func(string) (uint64, uint64, error)) (int64, error) {
	if sc.CacheBudgetBytes > 0 {
		return sc.CacheBudgetBytes, nil
	}
	pct := sc.CacheBudgetPercent
	if pct <= 0 {
		pct = config.DefaultCacheBudgetPercent
	}
	total, _, err := usage(base)
	if err != nil || total == 0 {
		return 0, fmt.Errorf("storage core: read the size of the scratch disk for its cache budget (GITSTACK_STORAGE_CACHE_BUDGET %d%%; set a size instead): %v", pct, err)
	}
	return int64(total / 100 * uint64(pct)), nil
}

// deleteAge is the age the core's deleting jobs wait for.
func deleteAge(sc config.StorageConfig) time.Duration {
	if sc.DeleteAge > 0 {
		return sc.DeleteAge
	}
	return config.MinStorageDeleteAge
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// errCoreConfig stops a server whose storage settings the core cannot
// use.
var errCoreConfig = errors.New("the storage core cannot use a storage setting")
