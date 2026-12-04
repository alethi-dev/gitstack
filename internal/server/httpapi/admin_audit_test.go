package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// TestAdminAuditRejectsNegativeOffset: a negative offset is a 400, never a
// query Postgres refuses (a 500).
func TestAdminAuditRejectsNegativeOffset(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/audit?offset=-1", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("GET /api/v1/admin/audit?offset=-1 = %d; want 400", res.StatusCode)
	}
	if code := errCode(t, res); code != "bad_offset" {
		t.Errorf("error code = %q; want bad_offset", code)
	}
}

// AdminRecentAudit is the newest rows first, as many as asked for, with
// the actor as a handle and the args and time decodable; a limit out of
// range is clamped rather than read as ListAudit's default of 50.
func TestAdminRecentAudit(t *testing.T) {
	t.Parallel()
	srv, _ := newAdminStateSrv(t)
	ctx := context.Background()
	root, _ := srv.users.ByHandle(ctx, "root")
	q := srv.adminQueries()
	for i, row := range []db.InsertAdminAuditParams{
		{Action: "user.patch", TargetType: "user", TargetID: "bob", Args: `{"is_admin":true}`, CreatedAt: "2026-11-27T10:00:00Z"},
		{Action: "repo.resync", TargetType: "repo", TargetID: "acme/api", CreatedAt: "2026-11-28T10:00:00Z"},
		{Action: "plan.set", TargetType: "namespace", TargetID: "acme", Args: `{"tier":"pro"}`, CreatedAt: "2026-11-29T10:00:00Z"},
	} {
		row.ID = fmt.Sprintf("01AUD000000000000000000%03d", i)
		row.ActorUlid = root.ULID
		if err := q.InsertAdminAudit(ctx, row); err != nil {
			t.Fatal(err)
		}
	}

	got, err := srv.AdminRecentAudit(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Action != "plan.set" || got[1].Action != "repo.resync" {
		t.Fatalf("recent = %+v; want plan.set then repo.resync", got)
	}
	if got[0].Actor != "root" || got[0].TargetID != "acme" || got[0].ArgValues()["tier"] != "pro" {
		t.Errorf("newest = %+v; want root setting acme to pro", got[0])
	}
	if want := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC); !got[0].At().Equal(want) {
		t.Errorf("At = %v; want %v", got[0].At(), want)
	}
	if got[1].ArgValues() != nil {
		t.Errorf("args of a row with none = %v; want nil", got[1].ArgValues())
	}

	if got, err := srv.AdminRecentAudit(ctx, 0); err != nil || len(got) != 1 {
		t.Errorf("limit 0 = %d rows, %v; want 1", len(got), err)
	}

	srv.sqlDB = nil
	if _, err := srv.AdminRecentAudit(ctx, 3); !errors.Is(err, errAdminDisabled) {
		t.Errorf("no app database: err = %v; want errAdminDisabled", err)
	}
}
