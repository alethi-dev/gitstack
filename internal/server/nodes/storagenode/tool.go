package storagenode

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/storagecore"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
)

// InstallForTool installs the storage core for an operator's subcommand
// that runs beside a stopped server (or one in maintenance mode, which
// runs nothing), such as `gitstack-server
// reviews raise-counters`: from then on every git-side write in the
// process takes the repo's lease and runs in its cache, synced to the
// truth, and the commit step answers on a hook socket of the tool's own,
// exactly as in the server. It starts none of the core's jobs, so no
// replay, check or eviction runs from the tool. The caches are the
// server's (<GITSTACK_STORAGE_SCRATCH>/core/cache), so the tool reuses
// what the server filled; its hooks folder and socket are its own, in a
// gstool* folder of the system's temp dir that done removes (a crashed
// tool leaves its folder behind). The tool writes as the core folder's
// holder with "-tool" added (storagecore.ProcessHolder), so it never
// frees a server's leases, and a tool that crashed holding a lease has it
// freed by the next run only within the same Railway deployment (or, off
// Railway, the same boot); after a redeploy the lease waits out its TTL.
// done uninstalls the core and stops the socket.
func InstallForTool(ctx context.Context, c *config.Config) (core *storagecore.Core, done func(), err error) {
	if c.Storage.ConfigError != "" {
		return nil, nil, fmt.Errorf("%w: %s", errCoreConfig, c.Storage.ConfigError)
	}
	base, err := coreBase(c)
	if err != nil {
		return nil, nil, err
	}
	id, err := storagecore.HolderID(base)
	if err != nil {
		return nil, nil, fmt.Errorf("storage core: holder identity: %w", err)
	}
	// A unix socket's path must stay short (104 bytes on macOS), so the
	// tool's socket and hooks go in a folder of the system's temp dir.
	dir, err := os.MkdirTemp("", "gstool")
	if err != nil {
		return nil, nil, fmt.Errorf("storage core: the tool's hook folder: %w", err)
	}
	var cleanup []func()
	done = func() {
		for i := len(cleanup) - 1; i >= 0; i-- {
			cleanup[i]()
		}
	}
	cleanup = append(cleanup, func() { _ = os.RemoveAll(dir) })
	fail := func(err error) (*storagecore.Core, func(), error) {
		done()
		return nil, nil, err
	}
	sock := filepath.Join(dir, "h.sock")
	ln, err := socket.Listen(sock)
	if err != nil {
		return fail(fmt.Errorf("storage core: the tool's hook socket: %w", err))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+storagecore.HookPath, storagecore.ServeCommitStep)
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "this is an operator tool's hook socket: it serves the commit step only", http.StatusServiceUnavailable)
	})
	hs := &http.Server{Handler: mux}
	go func() { _ = hs.Serve(ln) }()
	cleanup = append(cleanup, func() { _ = hs.Close() })
	refs, err := refstore.Open(ctx, c.Storage.DatabaseURL)
	if err != nil {
		return fail(fmt.Errorf("storage core: the ref tables: %w", err))
	}
	cleanup = append(cleanup, refs.Close)
	objs, err := objstore.Open(c.Storage.ObjStore, os.Getenv)
	if err != nil {
		return fail(fmt.Errorf("storage core: the bucket: %w", err))
	}
	budget, err := cacheBudget(c.Storage, base)
	if err != nil {
		return fail(err)
	}
	core, err = storagecore.Install(ctx, noJobs{}, storagecore.Options{
		Refs: refs, Objects: objs,
		Root:     filepath.Join(base, "cache"),
		HooksDir: filepath.Join(dir, "hooks"),
		Holder:   storagecore.ProcessHolder(id+"-tool", os.Getenv), HookSocket: sock, Config: c,
		CacheBudget: budget,
	})
	if err != nil {
		return fail(err)
	}
	cleanup = append(cleanup, core.Uninstall)
	return core, done, nil
}

// noJobs starts no job: a tool runs none of the core's.
type noJobs struct{}

func (noJobs) Start(context.Context, jobs.Job) {}
