package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// TestCanActOnBillingBanner pins the visibility rule (#187): the namespace's
// personal owner (handle match), an org owner/admin, or a site admin may act
// on the banners; every other viewer -- including a plain org member, a
// differently-handled user, and an anonymous visitor -- may not.
func TestCanActOnBillingBanner(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		viewer *users.User
		ns     string
		want   bool
	}{
		{"nil viewer (anonymous)", nil, "acme", false},
		{"personal handle match", &users.User{Handle: "joel"}, "joel", true},
		{"personal handle mismatch", &users.User{Handle: "joel"}, "acme", false},
		{"site admin, unaffiliated ns", &users.User{Handle: "root", IsAdmin: true}, "acme", true},
		{"org owner", &users.User{Handle: "olivia", OrgMemberships: map[string]string{"acme": registry.OrgRoleOwner}}, "acme", true},
		{"org admin", &users.User{Handle: "adam", OrgMemberships: map[string]string{"acme": registry.OrgRoleAdmin}}, "acme", true},
		{"plain org member", &users.User{Handle: "mia", OrgMemberships: map[string]string{"acme": registry.OrgRoleMember}}, "acme", false},
		{"no membership at all", &users.User{Handle: "outsider"}, "acme", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := canActOnBillingBanner(tc.viewer, tc.ns); got != tc.want {
				t.Errorf("canActOnBillingBanner = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestBillingPaymentURL pins billingPaymentURL's three-way split, including
// the site-admin-on-foreign-personal-namespace gap: canActOnBillingBanner
// lets a site admin act on any namespace, but a personal namespace that
// isn't the viewer's own handle has no reachable billing page today
// (/{ns}/-/settings 404s for non-org handles), so the function must return
// "" rather than a dead link.
func TestBillingPaymentURL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		viewer *users.User
		ns     string
		isOrg  bool
		want   string
	}{
		{"personal namespace", &users.User{Handle: "joel"}, "joel", false, "/settings#billing"},
		{"org namespace", &users.User{Handle: "joel"}, "acme", true, "/acme/-/settings"},
		{"site admin, org namespace", &users.User{Handle: "root", IsAdmin: true}, "acme", true, "/acme/-/settings"},
		{"site admin, foreign personal namespace: no reachable billing page", &users.User{Handle: "root", IsAdmin: true}, "mallory", false, ""},
		{"nil viewer, org namespace", nil, "acme", true, "/acme/-/settings"},
		{"nil viewer, non-org namespace: no reachable billing page", nil, "acme", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := billingPaymentURL(tc.viewer, tc.ns, tc.isOrg); got != tc.want {
				t.Errorf("billingPaymentURL = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExportMirrorCommand(t *testing.T) {
	t.Parallel()
	if got, want := exportMirrorCommand("https://gitstack.example.com", "acme", ""), "git clone --mirror https://gitstack.example.com/acme/<repo>.git"; got != want {
		t.Errorf("placeholder command = %q, want %q", got, want)
	}
	if got, want := exportMirrorCommand("https://gitstack.example.com", "acme", "site"), "git clone --mirror https://gitstack.example.com/acme/site.git"; got != want {
		t.Errorf("concrete command = %q, want %q", got, want)
	}
}

// TestBillingBanners_VisibilityAndPrecedence proves: a viewer who cannot act
// sees neither banner regardless of state; read-only wins whenever it and
// grace would both apply; and either banner alone renders when the other
// condition is false.
func TestBillingBanners_VisibilityAndPrecedence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	owner := &users.User{Handle: "joel"}
	outsider := &users.User{Handle: "mallory"}

	noReason := func(context.Context, string) *billing.ReadOnlyReason { return nil }
	// Storage is the only overage that can freeze a namespace (#223), so it
	// is the only reason this seam can be handed.
	overPool := func(context.Context, string) *billing.ReadOnlyReason {
		return &billing.ReadOnlyReason{Limit: billing.LimitStorage, Used: 3 << 30, Max: 2 << 30}
	}
	inGrace := func(context.Context, string) (bool, string) { return true, "July 31, 2026" }
	noGrace := func(context.Context, string) (bool, string) { return false, "" }

	t.Run("viewer cannot act: nothing renders even when over quota and in grace", func(t *testing.T) {
		s := &Server{opts: Options{NamespaceReadOnlyReason: overPool, NamespaceGrace: inGrace}}
		ro, grace := s.billingBanners(ctx, outsider, "joel", "cmd", nil)
		if ro != nil || grace != nil {
			t.Fatalf("expected no banners for a viewer who cannot act, got ro=%v grace=%v", ro, grace)
		}
	})

	t.Run("read-only wins when both would apply", func(t *testing.T) {
		s := &Server{opts: Options{NamespaceReadOnlyReason: overPool, NamespaceGrace: inGrace}}
		ro, grace := s.billingBanners(ctx, owner, "joel", "git clone --mirror x", []string{"site"})
		if ro == nil {
			t.Fatal("expected read-only banner")
		}
		if grace != nil {
			t.Fatalf("read-only should suppress the grace banner, got %v", grace)
		}
		if ro.Namespace != "joel" || ro.ExportCommand != "git clone --mirror x" || len(ro.RepoNames) != 1 {
			t.Errorf("read-only banner data mismatch: %+v", ro)
		}
	})

	t.Run("grace shows when writable and in grace", func(t *testing.T) {
		s := &Server{opts: Options{NamespaceReadOnlyReason: noReason, NamespaceGrace: inGrace}}
		ro, grace := s.billingBanners(ctx, owner, "joel", "cmd", nil)
		if ro != nil {
			t.Fatalf("expected no read-only banner, got %v", ro)
		}
		if grace == nil || grace.GraceEnds != "July 31, 2026" || grace.PaymentURL != "/settings#billing" {
			t.Errorf("grace banner data mismatch: %+v", grace)
		}
	})

	t.Run("neither shows when writable and not in grace", func(t *testing.T) {
		s := &Server{opts: Options{NamespaceReadOnlyReason: noReason, NamespaceGrace: noGrace}}
		ro, grace := s.billingBanners(ctx, owner, "joel", "cmd", nil)
		if ro != nil || grace != nil {
			t.Fatalf("expected no banners, got ro=%v grace=%v", ro, grace)
		}
	})

	t.Run("a reason whose limit is unidentified still yields a readable sentence", func(t *testing.T) {
		// console.templ interpolates LimitClause straight into "This namespace
		// is <clause>, so repos are read only." An empty clause ships a broken
		// sentence with no test failing, and only the caller can guarantee it
		// is set. Assert non-emptiness, never wording: the words live in
		// billing.ReadOnlyReason and must stay single-sourced there.
		unidentified := func(context.Context, string) *billing.ReadOnlyReason {
			return &billing.ReadOnlyReason{}
		}
		s := &Server{opts: Options{NamespaceReadOnlyReason: unidentified}}
		ro, _ := s.billingBanners(ctx, owner, "joel", "cmd", nil)
		if ro == nil {
			t.Fatal("expected a read-only banner for a non-nil reason")
		}
		if ro.LimitClause == "" {
			t.Error("LimitClause is empty: the banner would render \"This namespace is , so repos are read only.\"")
		}
		if ro.LimitDetail != "" {
			t.Errorf("LimitDetail = %q; an unidentified limit has no numbers to quantify", ro.LimitDetail)
		}
	})

	t.Run("enforcement off (nil funcs) shows nothing", func(t *testing.T) {
		s := &Server{opts: Options{}}
		ro, grace := s.billingBanners(ctx, owner, "joel", "cmd", nil)
		if ro != nil || grace != nil {
			t.Fatalf("expected no banners with enforcement off, got ro=%v grace=%v", ro, grace)
		}
	})
}
