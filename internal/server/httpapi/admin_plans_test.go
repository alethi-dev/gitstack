package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
)

// withURLParam injects a chi URL parameter into a request, so a handler that
// reads chi.URLParam(r, key) can be unit-tested without the full router.
func withURLParam(r *http.Request, key, val string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(key, val)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

const ulidAlice = "01J000000000000000000000A0"

// planServer wires a Server with a plans store over a fresh DB seeded with user
// "alice", who also owns org namespace "acme".
func planServer(t *testing.T) *Server {
	t.Helper()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	ctx := context.Background()
	if err := q.InsertUser(ctx, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertUser: %v", err)
	}
	if err := q.InsertOrgNamespace(ctx, db.InsertOrgNamespaceParams{Handle: "acme", CreatedByULID: ulidAlice, CreatedAt: "t"}); err != nil {
		t.Fatalf("InsertOrgNamespace: %v", err)
	}
	s := &Server{cfg: &config.Config{Plans: config.PlanConfig{Enforce: true}}}
	s.plans = plans.New(sqlDB)
	s.resolver = billing.NewResolver(billing.NewStore(sqlDB), true)
	return s
}

func putPlan(t *testing.T, s *Server, ns, tier string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("PUT", "/api/v1/admin/namespaces/"+ns+"/plan", strings.NewReader(`{"tier":"`+tier+`"}`))
	r = withURLParam(r, "ns", ns)
	w := httptest.NewRecorder()
	s.handleAdminSetPlan(w, r)
	return w
}

func getPlan(t *testing.T, s *Server, ns string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", "/api/v1/admin/namespaces/"+ns+"/plan", nil)
	r = withURLParam(r, "ns", ns)
	w := httptest.NewRecorder()
	s.handleAdminGetPlan(w, r)
	return w
}

func decodePlan(t *testing.T, w *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	var resp map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (%s)", err, w.Body.String())
	}
	return resp
}

// Setting a plan on a user namespace bills the user themselves.
func TestHandleAdminSetPlan_User(t *testing.T) {
	t.Parallel()
	s := planServer(t)
	w := putPlan(t, s, "alice", "pro")
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if got, _ := s.plans.Tier(context.Background(), "alice"); got != plans.TierPro {
		t.Fatalf("tier = %q; want pro", got)
	}
	resp := decodePlan(t, w)
	if resp["tier"] != "pro" || resp["owner"] != "alice" || resp["owner_kind"] != "user" {
		t.Errorf("resp = %+v; want pro/alice/user", resp)
	}
}

// Setting a plan on an org namespace bills the org itself: the row is keyed
// by the org handle and the creating user's plan is untouched.
func TestHandleAdminSetPlan_OrgBillsOrg(t *testing.T) {
	t.Parallel()
	s := planServer(t)
	w := putPlan(t, s, "acme", "max")
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	if got, _ := s.plans.Tier(context.Background(), "acme"); got != plans.TierMax {
		t.Fatalf("org tier = %q; want max", got)
	}
	if got, _ := s.plans.Tier(context.Background(), "alice"); got != plans.TierFree {
		t.Fatalf("creator tier = %q; want free (org plan must not leak to its creator)", got)
	}
	resp := decodePlan(t, w)
	if resp["namespace"] != "acme" || resp["owner"] != "acme" || resp["owner_kind"] != "org" {
		t.Errorf("resp = %+v; want acme/acme/org", resp)
	}
}

// An unknown namespace is rejected rather than silently created or read as free.
func TestHandleAdminPlan_UnknownNamespace(t *testing.T) {
	t.Parallel()
	s := planServer(t)
	for _, w := range []*httptest.ResponseRecorder{putPlan(t, s, "ghost", "pro"), getPlan(t, s, "ghost")} {
		if w.Code != http.StatusNotFound {
			t.Fatalf("status = %d, body = %s; want 404", w.Code, w.Body.String())
		}
		var env struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		if env.Error.Code != "namespace_not_found" {
			t.Errorf("code = %q; want namespace_not_found", env.Error.Code)
		}
	}
}

// A known namespace with no plan row reads as free (definitively, with owner).
func TestHandleAdminGetPlan_DefaultsFree(t *testing.T) {
	t.Parallel()
	s := planServer(t)
	w := getPlan(t, s, "acme")
	if w.Code != 200 {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	resp := decodePlan(t, w)
	if resp["tier"] != "free" || resp["owner"] != "acme" || resp["owner_kind"] != "org" {
		t.Errorf("resp = %+v; want free/acme/org", resp)
	}
}

func clearPlan(t *testing.T, s *Server, ns string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("DELETE", "/api/v1/admin/namespaces/"+ns+"/plan", nil)
	r = withURLParam(r, "ns", ns)
	w := httptest.NewRecorder()
	s.handleAdminClearPlan(w, r)
	return w
}

// DELETE /admin/namespaces/{ns}/plan hands a staff-managed namespace back to
// self-serve: a manual row at any tier (a free fraud-freeze, a comp) is
// removed so the namespace reads free and unmanaged; a namespace with no row
// is an idempotent no-op; a Stripe-managed row is refused, because deleting it
// would read a paying namespace as free until the next webhook.
func TestHandleAdminClearPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		seed       func(t *testing.T, s *Server)
		ns         string
		wantStatus int
		wantCode   string
		wantExists bool
		wantTier   plans.Tier
	}{
		{
			name: "manual free freeze is cleared",
			seed: func(t *testing.T, s *Server) {
				if err := s.plans.Set(context.Background(), "acme", plans.TierFree); err != nil {
					t.Fatal(err)
				}
			},
			ns: "acme", wantStatus: http.StatusOK, wantTier: plans.TierFree,
		},
		{
			name: "manual comp is cleared",
			seed: func(t *testing.T, s *Server) {
				if err := s.plans.Set(context.Background(), "alice", plans.TierMax); err != nil {
					t.Fatal(err)
				}
			},
			ns: "alice", wantStatus: http.StatusOK, wantTier: plans.TierFree,
		},
		{
			name: "no row is an idempotent no-op",
			seed: func(*testing.T, *Server) {},
			ns:   "acme", wantStatus: http.StatusOK, wantTier: plans.TierFree,
		},
		{
			name: "stripe row is refused and kept",
			seed: func(t *testing.T, s *Server) {
				if err := s.plans.SetManaged(context.Background(), "acme", plans.TierPro, plans.ManagedStripe); err != nil {
					t.Fatal(err)
				}
			},
			ns: "acme", wantStatus: http.StatusConflict, wantCode: "plan_stripe_managed",
			wantExists: true, wantTier: plans.TierPro,
		},
		{
			name: "unknown namespace",
			seed: func(*testing.T, *Server) {},
			ns:   "ghost", wantStatus: http.StatusNotFound, wantCode: "namespace_not_found", wantTier: plans.TierFree,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := planServer(t)
			tc.seed(t, s)
			w := clearPlan(t, s, tc.ns)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d, body = %s; want %d", w.Code, w.Body.String(), tc.wantStatus)
			}
			if tc.wantCode != "" {
				var env struct {
					Error struct {
						Code string `json:"code"`
					} `json:"error"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &env)
				if env.Error.Code != tc.wantCode {
					t.Errorf("code = %q; want %q", env.Error.Code, tc.wantCode)
				}
			} else if resp := decodePlan(t, w); resp["tier"] != "free" || resp["namespace"] != tc.ns {
				t.Errorf("resp = %+v; want %s at free", resp, tc.ns)
			}
			tier, _, exists, err := s.plans.Info(context.Background(), tc.ns)
			if err != nil || exists != tc.wantExists || tier != tc.wantTier {
				t.Errorf("Info after clear = %q, exists=%v, %v; want %q, exists=%v", tier, exists, err, tc.wantTier, tc.wantExists)
			}
		})
	}
}
