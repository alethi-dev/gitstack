package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/instancelock"
	"github.com/alethi-dev/gitstack/internal/server/nodes/storagenode"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Restore of review data (docs/design/2026-10-20-review-data-in-
// postgres.md, Cutover, "Restore and rollback"). The production image
// holds only gitstack-server and gs, so the operator's way in is
// maintenance mode (maintenance.go: serve idles) and this subcommand, run
// in the container over `railway ssh`.
//
// The volume is not the truth, the storage core is: the subcommand
// installs the core in its own process
// (storagenode.InstallForTool), so every repo it repairs is read from its
// cache synced to Postgres and the bucket, under the repo's lease, as the
// server's own writes are, and never from the volume.

// reviewsCommand is `gitstack-server reviews`: the counter raise after a
// Postgres restore, run in the container with the server stopped or in
// maintenance.
func reviewsCommand() *cli.Command {
	repoFlags := []cli.Flag{
		&cli.BoolFlag{Name: "all", Usage: "every registered repo"},
	}
	return &cli.Command{
		Name:  "reviews",
		Usage: "Review data in Postgres: raise the counters after a restore (server stopped or in maintenance)",
		Commands: []*cli.Command{
			{
				Name: "raise-counters",
				Usage: "After a Postgres restore: raise each repo's review counter past every review number its pins, manifests and the app's tables name, " +
					"and its push counter past every P<n> its records hold",
				ArgsUsage: "<ns>/<name>... | --all",
				Flags:     repoFlags,
				Action: func(ctx context.Context, c *cli.Command) error {
					return runRaiseCounters(ctx, c, os.Stdout)
				},
			},
		},
	}
}

// runRaiseCounters raises the counters of the repos the command names, one
// by one, reporting each, and fails when any failed.
func runRaiseCounters(ctx context.Context, c *cli.Command, w io.Writer) error {
	names := c.Args().Slice()
	if c.Bool("all") == (len(names) > 0) {
		return fmt.Errorf("name the repos (<ns>/<name>...) or pass --all")
	}
	rt, err := config.LoadRuntime()
	if err != nil {
		return fmt.Errorf("runtime config: %w", err)
	}
	cfg := rt.Config
	if cfg.AppDB.ConfigError != "" {
		return fmt.Errorf("this reads the review database: %s", cfg.AppDB.ConfigError)
	}
	// No server may serve beside it: maintenance mode does not hold the
	// instance lock on the storage core's folder, a serving server does.
	lock, err := instancelock.Acquire(cfg.Storage.CoreFolder())
	if err != nil {
		return fmt.Errorf("%w (stop the server, or set %s=1 and redeploy)", err, maintenanceEnv)
	}
	defer func() { _ = lock.Release() }()
	_, done, err := storagenode.InstallForTool(ctx, cfg)
	if err != nil {
		return fmt.Errorf("the repairs run against the storage core, and %w", err)
	}
	defer done()
	sqlDB, err := openAppDB(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer sqlDB.Close()
	rdb, err := reviewdb.Open(ctx, cfg.AppDB.DatabaseURL)
	if err != nil {
		return fmt.Errorf("open the review database: %w", err)
	}
	defer rdb.Close()
	conn := reviewdb.Ready(rdb)
	defer store.UseChooser(conn.Choose)()
	defer store.UseRepoAdmin(conn)()
	return raiseCounters(ctx, sqlDB, cfg.RepoRoot, names, w)
}

// raiseCounters raises the counters of the named repos, every registered
// one when names is empty, through the storage core; a repo the core does
// not hold is skipped as not found.
func raiseCounters(ctx context.Context, sqlDB *sql.DB, repoRoot string, names []string, w io.Writer) error {
	q := db.New(sqlDB)
	reg := registry.NewPostgresStore(sqlDB)
	var repos []*registry.Repo
	if len(names) == 0 {
		for _, r := range reg.List(ctx) {
			repos = append(repos, &r)
		}
	} else {
		for _, n := range names {
			ns, name, ok := strings.Cut(n, "/")
			rec, found := reg.Get(ctx, ns, name)
			if !ok || !found {
				return fmt.Errorf("no repo %q", n)
			}
			repos = append(repos, rec)
		}
	}
	git := local.New(repoRoot)
	failed := 0
	for _, rec := range repos {
		qual := rec.Namespace + "/" + rec.Name
		floor, err := registry.HighestReviewNamed(ctx, q, rec.Namespace, rec.Name)
		if err != nil {
			fmt.Fprintf(w, "%s: %v\n", qual, err)
			failed++
			continue
		}
		req := gitserver.RepairRequest{Repo: rec.RepoID(), Kind: gitserver.RepairRaiseCounters, Floor: floor}
		rep, err := git.Repair(ctx, req)
		switch {
		case errors.Is(err, gitserver.ErrRepoNotFound):
			fmt.Fprintf(w, "%s: no such repo in the storage; skipped\n", qual)
		case err != nil:
			fmt.Fprintf(w, "%s: failed: %v\n", qual, err)
			failed++
		default:
			fmt.Fprintf(w, "%s: counters raised to R%d and P%d\n", qual, rep.Counters.NextReview, rep.Counters.NextPush)
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d repos failed", failed, len(repos))
	}
	return nil
}
