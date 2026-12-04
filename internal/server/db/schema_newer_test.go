package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// A database a newer GitStack migrated is refused, naming both versions,
// and left as it was.
func TestMigrateRefusesANewerSchema(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, sqlDB); err != nil {
		t.Fatalf("Migrate on a current database: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `INSERT INTO app_goose_version (version_id, is_applied) VALUES (99999, true)`); err != nil {
		t.Fatal(err)
	}
	err := db.Migrate(ctx, sqlDB)
	var newer *schemaver.NewerError
	if !errors.As(err, &newer) || newer.Database != 99999 || newer.Known <= 0 || newer.Known >= 99999 {
		t.Fatalf("Migrate on a newer database = %v; want a NewerError", err)
	}
	if want := "restore the backup taken before upgrading"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not say %q", err, want)
	}
}
