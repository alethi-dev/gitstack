// Package schemaver checks a migration set's schema against the binary's
// before the set migrates: a database a newer GitStack migrated is
// refused, since running an older build over it could read and write
// tables it does not know (docs/design/2026-10-31-open-source.md,
// "Releases and upgrades"). The app tables, review data and the ref store
// each keep a set of goose migrations on the one database, and each runs
// this check.
package schemaver

import (
	"context"
	"errors"
	"fmt"

	"github.com/pressly/goose/v3"

	"github.com/alethi-dev/gitstack/internal/log"
)

// NewerError refuses a database whose schema a newer GitStack migrated.
type NewerError struct {
	// Schema names the migration set for an operator: "the app
	// database", "the review data", "the ref store".
	Schema string
	// Database is the schema version the database is at; Known is the
	// newest this binary has.
	Database, Known int64
}

func (e *NewerError) Error() string {
	return fmt.Sprintf("%s's schema is at version %d, newer than this server's %d: a newer GitStack ran on it. Run that release or newer, or restore the backup taken before upgrading", e.Schema, e.Database, e.Known)
}

// Check returns a *NewerError when the database p migrates is at a
// version newer than every migration p knows, and nil when p may run.
// schema names the set in the error.
func Check(ctx context.Context, p *goose.Provider, schema string) error {
	cur, err := p.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("read %s's schema version: %w", schema, err)
	}
	if srcs := p.ListSources(); len(srcs) > 0 && cur > srcs[len(srcs)-1].Version {
		return &NewerError{Schema: schema, Database: cur, Known: srcs[len(srcs)-1].Version}
	}
	return nil
}

// OnNewer is what opening a store does with a schema newer than the
// binary's.
type OnNewer int

const (
	// Refuse fails the open with the *NewerError: a self-host's server,
	// which stays down until it runs that release again or restores its
	// backup, and every operator command.
	Refuse OnNewer = iota
	// Warn logs the refusal as a warning and serves the database as it
	// is, migrating nothing: the hosted service, which rolls back by
	// deploying an older build over a migrated database.
	Warn
)

// ForServer is the server's choice: Warn on the hosted service, Refuse
// on a self-host.
func ForServer(hosted bool) OnNewer {
	if hosted {
		return Warn
	}
	return Refuse
}

// Allow is err, Check's or a migration's, as o leaves it: nil, logged as a
// warning, when o is Warn and err is a *NewerError; err otherwise.
func (o OnNewer) Allow(err error) error {
	var newer *NewerError
	if o == Warn && errors.As(err, &newer) {
		log.Warn("serving a database migrated by a newer build", "err", err)
		return nil
	}
	return err
}
