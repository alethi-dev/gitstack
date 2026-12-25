package httpapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// graceEnv is a billing sweep server with users, an org and notices.
type graceEnv struct {
	srv   *Server
	bs    *billing.Store
	plans *plans.Store
	box   *noticeBox
}

func newGraceEnv(t *testing.T) *graceEnv {
	t.Helper()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	for _, u := range []users.User{
		{ULID: "01J0000000000000000000PAY1", Handle: "payer", CreatedAt: "t"},
		{ULID: "01J0000000000000000000WNR1", Handle: "owner", CreatedAt: "t"},
		{ULID: "01J0000000000000000000ADM1", Handle: "admin1", CreatedAt: "t"},
		{ULID: "01J0000000000000000000MEM1", Handle: "member", CreatedAt: "t"},
	} {
		if err := us.Add(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	ons := registry.NewOrgNamespacePostgresStore(sqlDB)
	if err := ons.Add(ctx, registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: "01J0000000000000000000WNR1", CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	oms := registry.NewOrgMemberPostgresStore(sqlDB)
	for _, m := range []registry.OrgMember{
		{OrgHandle: "acme", UserULID: "01J0000000000000000000WNR1", Role: registry.OrgRoleOwner},
		{OrgHandle: "acme", UserULID: "01J0000000000000000000ADM1", Role: registry.OrgRoleAdmin},
		{OrgHandle: "acme", UserULID: "01J0000000000000000000MEM1", Role: registry.OrgRoleMember},
	} {
		if _, err := oms.Insert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{users: us}
	s.WithAdminDB(sqlDB)
	bs := billing.NewStore(sqlDB)
	ps := plans.New(sqlDB)
	s.WithBillingStore(bs)
	s.WithPlans(ps)
	s.WithOrgMembers(oms)
	for _, ns := range []string{"payer", "acme"} {
		if err := ps.SetManaged(ctx, ns, plans.TierPro, plans.ManagedStripe); err != nil {
			t.Fatal(err)
		}
	}
	return &graceEnv{srv: s, bs: bs, plans: ps, box: wireNotices(t, s)}
}

func TestGraceStageAt(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		left time.Duration
		want email.GraceStage
	}{
		{14 * 24 * time.Hour, email.GraceStarted},
		{3*24*time.Hour + time.Minute, email.GraceStarted},
		{3 * 24 * time.Hour, email.GraceEnding},
		{time.Hour, email.GraceEnding},
	} {
		if got := graceStageAt(now.Add(tc.left), now); got != tc.want {
			t.Errorf("%v left = %d; want %d", tc.left, got, tc.want)
		}
	}
}

// A failed payment on an org warns its owners and admins once, however
// many sweeps run; a plain member hears nothing.
func TestGraceNoticeStartedOrgOnce(t *testing.T) {
	t.Parallel()
	e := newGraceEnv(t)
	seedSubscriptionWithGrace(t, e.bs, "sub_acme", "acme", time.Now().UTC().Add(13*24*time.Hour))
	for range 3 {
		e.srv.billingSweepOnce(context.Background())
	}
	// Members come in ULID order.
	wantQueued(t, e.box,
		"admin1@mail.example | We couldn't charge the payment method for acme",
		"owner@mail.example | We couldn't charge the payment method for acme",
	)
	body := e.box.text(t, "owner@mail.example")
	for _, want := range []string{"https://gitstack.example/acme/-/settings", "you own or administer acme"} {
		if !strings.Contains(body, want) {
			t.Errorf("text missing %q:\n%s", want, body)
		}
	}
}

// Three days out, the reminder; a sweep that first sees the window then
// sends only the reminder, not a late "payment failed".
func TestGraceNoticeEndingOnly(t *testing.T) {
	t.Parallel()
	e := newGraceEnv(t)
	seedSubscriptionWithGrace(t, e.bs, "sub_payer", "payer", time.Now().UTC().Add(2*24*time.Hour))
	e.srv.billingSweepOnce(context.Background())
	e.srv.billingSweepOnce(context.Background())
	got := e.box.queued(t)
	if len(got) != 1 || !strings.HasPrefix(got[0], "payer@mail.example | payer becomes read-only on ") {
		t.Fatalf("queued = %q", got)
	}
	if body := e.box.text(t, "payer@mail.example"); !strings.Contains(body, "https://gitstack.example/settings#billing") || !strings.Contains(body, "payer is your account") {
		t.Errorf("text:\n%s", body)
	}
}

// When the window ends the sweep demotes the namespace and warns that it
// is read-only, once; later sweeps over the same expired row send nothing.
func TestGraceNoticeReadOnlyOnce(t *testing.T) {
	t.Parallel()
	e := newGraceEnv(t)
	seedSubscriptionWithGrace(t, e.bs, "sub_payer", "payer", time.Now().UTC().Add(-time.Minute))
	for range 3 {
		e.srv.billingSweepOnce(context.Background())
	}
	if tier, _, _, _ := e.plans.Info(context.Background(), "payer"); tier != plans.TierFree {
		t.Fatalf("tier = %q; want free", tier)
	}
	wantQueued(t, e.box, "payer@mail.example | payer is now read-only")
}

// A new grace period (paid, then failed again) warns again.
func TestGraceNoticeNewPeriodWarnsAgain(t *testing.T) {
	t.Parallel()
	e := newGraceEnv(t)
	ctx := context.Background()
	seedSubscriptionWithGrace(t, e.bs, "sub_payer", "payer", time.Now().UTC().Add(13*24*time.Hour))
	e.srv.billingSweepOnce(ctx)
	if err := e.bs.ClearGrace(ctx, "sub_payer"); err != nil {
		t.Fatal(err)
	}
	if err := e.bs.SetGrace(ctx, "sub_payer", time.Now().UTC().Add(14*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.srv.billingSweepOnce(ctx)
	if got := e.box.queued(t); len(got) != 2 {
		t.Fatalf("queued = %q; want one per grace period", got)
	}
}

// A comped namespace never goes read-only, so it is never warned.
func TestGraceNoticeSkipsComped(t *testing.T) {
	t.Parallel()
	e := newGraceEnv(t)
	if err := e.plans.Set(context.Background(), "payer", plans.TierMax); err != nil {
		t.Fatal(err)
	}
	seedSubscriptionWithGrace(t, e.bs, "sub_payer", "payer", time.Now().UTC().Add(13*24*time.Hour))
	e.srv.billingSweepOnce(context.Background())
	wantQueued(t, e.box)
}
