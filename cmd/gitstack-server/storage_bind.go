package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/storage/objstore"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/storage/repocache"
)

// `gitstack-server storage bind` links the object store to the database
// as `gsadmin storage bind` does, with no server running: the storage
// core refuses to start on a database restored from a dump (a new
// database holding the old link), so gsadmin, which goes through the
// server, cannot fix it. It runs in the server's container, with the
// container's storage variables.
func storageBindCommand() *cli.Command {
	return &cli.Command{
		Name: "bind",
		Usage: "Link the object store to the database, as gsadmin storage bind does, with no server needed. " +
			"After restoring Postgres from a dump, adopt the store with --adopt <the id the refusal names>",
		Flags: []cli.Flag{
			&cli.StringFlag{Name: "adopt", Usage: "the store's marker id: make this database the store's owner (a restore, a move to a new database)"},
			&cli.BoolFlag{Name: "force", Usage: "link a store with no marker that already holds repo files this database never recorded"},
		},
		Action: func(ctx context.Context, c *cli.Command) error {
			rt, err := config.LoadRuntime()
			if err != nil {
				return fmt.Errorf("runtime config: %w", err)
			}
			sc := rt.Config.Storage
			if sc.ConfigError != "" {
				return fmt.Errorf("storage bind reads the storage: %s", sc.ConfigError)
			}
			refs, err := refstore.Connect(ctx, sc.DatabaseURL)
			if err != nil {
				return err
			}
			defer refs.Close()
			objs, err := objstore.Open(sc.ObjStore, os.Getenv)
			if err != nil {
				return err
			}
			return storageBind(ctx, refs, objs, c.String("adopt"), c.Bool("force"), os.Stdout)
		},
	}
}

// storageBind runs repocache.Bind and says what it did. A refusal that
// an adopt would settle names the id to adopt.
func storageBind(ctx context.Context, refs *refstore.Store, objs objstore.Store, adopt string, force bool, w io.Writer) error {
	res, err := repocache.Bind(ctx, refs, objs, repocache.BindOptions{Adopt: adopt, Force: force})
	if errors.Is(err, repocache.ErrMarkerExists) && adopt == "" {
		if m, rerr := repocache.MarkerID(ctx, objs); rerr == nil && m != "" {
			return fmt.Errorf("%w; if this database is meant to own the store (a restore of its backup), run again with --adopt %s", err, m)
		}
	}
	if err != nil {
		return err
	}
	var did []string
	if res.WroteMarker {
		did = append(did, "wrote the marker")
	}
	if res.CreatedRow {
		did = append(did, "made the row")
	}
	if res.Adopted {
		did = append(did, "adopted the store")
	}
	if len(did) == 0 {
		fmt.Fprintf(w, "already linked: %s\n", res.ID)
		return nil
	}
	fmt.Fprintf(w, "linked %s to database %s: %s\n", res.ID, res.Identity, strings.Join(did, ", "))
	return nil
}
