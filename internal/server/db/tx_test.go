package db_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

func insertUserParams(ulid, handle string) db.InsertUserParams {
	return db.InsertUserParams{
		ULID: ulid, Handle: handle, GitHubInstallations: "[]",
	}
}

func TestTxCommitsOnNil(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	err := db.Tx(ctx, sqlDB, func(q *db.Queries) error {
		return q.InsertUser(ctx, insertUserParams("01TX0000000000000000000001", "alice"))
	})
	if err != nil {
		t.Fatalf("Tx: %v", err)
	}
	if _, err := db.New(sqlDB).GetUserByULID(ctx, "01TX0000000000000000000001"); err != nil {
		t.Errorf("user not committed: %v", err)
	}
}

func TestTxRollsBackOnError(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	boom := errors.New("boom")
	err := db.Tx(ctx, sqlDB, func(q *db.Queries) error {
		if err := q.InsertUser(ctx, insertUserParams("01TX0000000000000000000002", "bob")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx err = %v; want boom", err)
	}
	if _, err := db.New(sqlDB).GetUserByULID(ctx, "01TX0000000000000000000002"); err == nil {
		t.Errorf("user committed despite error")
	}
}

func TestIsUniqueViolation(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	q := db.New(sqlDB)
	if err := q.InsertUser(ctx, insertUserParams("01TX0000000000000000000003", "carol")); err != nil {
		t.Fatal(err)
	}
	err := q.InsertUser(ctx, insertUserParams("01TX0000000000000000000003", "other"))
	if !db.IsUniqueViolation(err) {
		t.Errorf("IsUniqueViolation(dup PK) = false; err = %v", err)
	}
	err = q.InsertUser(ctx, insertUserParams("01TX0000000000000000000004", "carol"))
	if !db.IsUniqueViolation(err) {
		t.Errorf("IsUniqueViolation(dup handle) = false; err = %v", err)
	}
	if db.IsUniqueViolation(nil) {
		t.Errorf("IsUniqueViolation(nil) = true")
	}
}

// Transactions that read and then write the same row run serializable: the
// ones that lose to a concurrent commit run again, so no increment is lost
// and the closure sees the row as it is on each attempt.
func TestTxRetriesSerializationFailures(t *testing.T) {
	sqlDB := dbtest.Open(t)
	ctx := context.Background()
	const ulid = "01TX0000000000000000000005"
	if err := db.New(sqlDB).InsertUser(ctx, insertUserParams(ulid, "dave")); err != nil {
		t.Fatal(err)
	}
	start, err := db.New(sqlDB).GetUserByULID(ctx, ulid)
	if err != nil {
		t.Fatal(err)
	}
	const writers = 3
	var attempts atomic.Int64
	errs := make([]error, writers)
	var fns []func()
	for i := range writers {
		fns = append(fns, func() {
			errs[i] = db.Tx(ctx, sqlDB, func(q *db.Queries) error {
				attempts.Add(1)
				u, err := q.GetUserByULID(ctx, ulid)
				if err != nil {
					return err
				}
				time.Sleep(50 * time.Millisecond) // every writer reads before any commits
				_, err = q.UpdateUserInviteQuota(ctx, db.UpdateUserInviteQuotaParams{InviteQuota: u.InviteQuota + 1, ULID: ulid})
				return err
			})
		})
	}
	dbtest.Together(fns...)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}
	end, err := db.New(sqlDB).GetUserByULID(ctx, ulid)
	if err != nil {
		t.Fatal(err)
	}
	if end.InviteQuota != start.InviteQuota+writers {
		t.Errorf("invite_quota went from %d to %d; want %d more", start.InviteQuota, end.InviteQuota, writers)
	}
	if attempts.Load() <= writers {
		t.Errorf("%d attempts for %d writers: no transaction lost a race, so the test proved nothing", attempts.Load(), writers)
	}
}
