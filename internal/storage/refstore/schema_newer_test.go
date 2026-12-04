package refstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// A database a newer GitStack migrated is refused, naming both versions,
// unless the opener serves it as the hosted service does; either way no
// migration runs over it.
func TestOpenRefusesANewerSchema(t *testing.T) {
	ctx := context.Background()
	url := pgtest.Fresh(t)
	s, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("Open on a fresh database: %v", err)
	}
	defer s.Close()
	if _, err := s.pool.Exec(ctx, `INSERT INTO `+MigrationTable+` (version_id, is_applied) VALUES (99999, true)`); err != nil {
		t.Fatal(err)
	}

	_, err = Open(ctx, url)
	var newer *schemaver.NewerError
	if !errors.As(err, &newer) || newer.Database != 99999 || newer.Known <= 0 || newer.Known >= 99999 {
		t.Fatalf("Open on a newer database = %v; want a NewerError", err)
	}
	for _, want := range []string{"the ref store's schema is at version 99999", "restore the backup taken before upgrading"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}

	served, err := OpenWith(ctx, url, schemaver.Warn)
	if err != nil {
		t.Fatalf("OpenWith(Warn) on a newer database: %v", err)
	}
	served.Close()
}
