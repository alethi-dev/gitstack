package reviewdb

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
	"github.com/alethi-dev/gitstack/internal/storage/schemaver"
)

// newerDatabase is a fresh database migrated, then marked as migrated by
// a newer GitStack.
func newerDatabase(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	url := pgtest.Fresh(t)
	db, err := Open(ctx, url)
	if err != nil {
		t.Fatalf("Open on a fresh database: %v", err)
	}
	defer db.Close()
	if _, err := db.pool.Exec(ctx, `INSERT INTO `+MigrationTable+` (version_id, is_applied) VALUES (99999, true)`); err != nil {
		t.Fatal(err)
	}
	return url
}

// A database a newer GitStack migrated is refused, naming both versions,
// unless the opener serves it as the hosted service does.
func TestOpenRefusesANewerSchema(t *testing.T) {
	ctx := context.Background()
	url := newerDatabase(t)

	_, err := Open(ctx, url)
	var newer *schemaver.NewerError
	if !errors.As(err, &newer) || newer.Database != 99999 || newer.Known <= 0 || newer.Known >= 99999 {
		t.Fatalf("Open on a newer database = %v; want a NewerError", err)
	}
	for _, want := range []string{"the review data's schema is at version 99999", "restore the backup taken before upgrading"} {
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

// The server's Conn refuses review data on a newer database with the
// schema's refusal as the reason, not as Postgres being unreachable; on
// the hosted service it serves.
func TestConnectRefusesANewerSchema(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := newerDatabase(t)

	c := connect(ctx, url, schemaver.Refuse, fastRetry)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		_, err := c.DB()
		var newer *schemaver.NewerError
		if errors.Is(err, store.ErrUnavailable) && errors.As(err, &newer) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("DB on a newer database: err = %v, want ErrUnavailable wrapping a NewerError", err)
		}
	}

	hosted := connect(ctx, url, schemaver.Warn, fastRetry)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := hosted.DB(); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("hosted DB on a newer database: %v", err)
		}
	}
}
