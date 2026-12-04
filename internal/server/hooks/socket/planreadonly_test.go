package socket

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

const (
	// overFreePool busts the free tier's 1 GiB namespace pool; underFreePool
	// sits comfortably inside it.
	overFreePool  int64 = 3 << 30
	underFreePool int64 = 1 << 20
)

// planReadOnlyFixture wires a hook-socket server with one repo registered
// under namespace "acme" holding poolBytes of storage (over
// plans.For(TierFree).MaxStorageBytes freezes the namespace), enforcement on,
// and one admin user. Callers POST to srv.router() directly, mirroring
// TestServerEchoesPreReceive.
//
// THE FIXTURE IS STORAGE, not the repo count it used to be: since #223 a
// count overage refuses the offending action and never freezes anything, so
// a count-based fixture would leave every assertion below testing a path the
// hook can no longer take.
type planReadOnlyFixture struct {
	srv      *server
	repoPath string
	adminID  string
}

func newPlanReadOnlyFixture(t *testing.T, poolBytes int64, enforce bool) planReadOnlyFixture {
	t.Helper()
	sqlDB := dbtest.Open(t)
	reg := registry.NewSQLiteStore(sqlDB)
	if err := reg.Create(context.Background(), registry.Repo{
		ID:        repotest.ID("acme", "proj"),
		Namespace: "acme", Name: "proj",
		OwnerULID: "owner", CreatedAt: "t", Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	resolver := billing.NewResolver(billing.NewStore(sqlDB), false)
	us := users.NewSQLiteStore(sqlDB)
	adminID, _ := ulid.New()
	if err := us.Add(context.Background(), users.User{ULID: adminID, Handle: "root", CreatedAt: "t", IsAdmin: true}); err != nil {
		t.Fatalf("seed admin user: %v", err)
	}

	root := t.TempDir()
	// The bare repo directory doesn't need real git content: the read-only
	// check reads the path string and the SIZE of what is under it, never a
	// git object. It does need to actually EXIST so repoQualFromBare's
	// symlink resolution (macOS's /var -> /private/var indirection) agrees
	// between root and the bare path; an unresolved non-existent path would
	// break the prefix check.
	repoPath := testBare(root, "acme", "proj")
	if err := os.MkdirAll(repoPath, 0o755); err != nil {
		t.Fatalf("mkdir bare repo dir: %v", err)
	}
	// Sparse: poolBytes of apparent size, no blocks allocated. The pool is
	// measured as apparent size over a directory walk, which is what makes a
	// multi-gibibyte fixture free -- and what makes this fixture load-bearing
	// rather than decorative.
	if poolBytes > 0 {
		f, err := os.Create(filepath.Join(repoPath, "gitstack-storage-fixture.bin"))
		if err != nil {
			t.Fatalf("create storage fixture: %v", err)
		}
		if err := f.Truncate(poolBytes); err != nil {
			t.Fatalf("truncate storage fixture: %v", err)
		}
		if err := f.Close(); err != nil {
			t.Fatalf("close storage fixture: %v", err)
		}
	}

	cfg := &config.Config{
		RepoRoot:  root,
		PublicURL: "https://gitstack.example",
		Plans:     config.PlanConfig{Enforce: enforce},
	}
	srv := newPushPathServer(cfg, pushPathDeps{repos: reg, users: us, resolver: resolver})
	return planReadOnlyFixture{srv: srv, repoPath: repoPath, adminID: adminID}
}

func (f planReadOnlyFixture) preReceive(t *testing.T, gitEnv map[string]string) Response {
	t.Helper()
	body, err := json.Marshal(withRepoEnv(Request{
		RepoPath: f.repoPath,
		Updates:  []Update{{Old: zeroSHA, New: strings.Repeat("a", 40), Ref: "refs/heads/feature"}},
		GitEnv:   gitEnv,
	}))
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/hooks/pre-receive", bytes.NewReader(body))
	f.srv.router().ServeHTTP(rec, req)
	var out Response
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return out
}

// TestPreReceiveRejectsOverQuotaNamespace pins the authoritative hook-level
// reject (#184): a namespace over its plan limits gets ExitCode 1 with the
// gs-plan-readonly marker and the fair-use contact remedy, for a
// plain branch push with no manifest update — i.e. it catches the update
// even though the "pure branch push, no manifest" path normally accepts
// silently.
func TestPreReceiveRejectsOverQuotaNamespace(t *testing.T) {
	f := newPlanReadOnlyFixture(t, overFreePool, true)
	out := f.preReceive(t, nil)
	if out.ExitCode != 1 {
		t.Fatalf("ExitCode = %d; want 1. Stderr=%q", out.ExitCode, out.Stderr)
	}
	if !strings.Contains(out.Stderr, "gs-plan-readonly:") {
		t.Errorf("Stderr = %q; want the gs-plan-readonly: marker", out.Stderr)
	}
	// The fixture is 2 GiB over the free pool, so the reject must name the
	// storage quota and quote the overage, not fall back to the generic
	// "over its plan limits" (#215/R541).
	if !strings.Contains(out.Stderr, "over its plan storage quota") {
		t.Errorf("Stderr = %q; want the human message naming the storage quota", out.Stderr)
	}
	if want := "Storage used: 3.0 GiB of 1.0 GiB (2.0 GiB over)"; !strings.Contains(out.Stderr, want) {
		t.Errorf("Stderr = %q; want the quantified overage %q", out.Stderr, want)
	}
	if !strings.Contains(out.Stderr, "email dev@alethi.dev to raise the limit") {
		t.Errorf("Stderr = %q; want the fair-use contact remedy", out.Stderr)
	}
	// No "remote: " prefix assertion here: that prefix is git's own doing when
	// it relays pre-receive hook stderr to the pushing client (one "remote: "
	// per line), not something rejectPlanReadOnly bakes in itself -- baking it
	// in here would double it on the wire (see rejectPlanReadOnly's doc
	// comment and the R376 fix that removed the baked-in prefix).
}

// TestPreReceiveAdminBypassesOverQuotaNamespace pins the actor exemption:
// the pusher's ULID travels in via GitEnv[PusherULIDEnv] (mirroring
// gitProtocolEnv/hookcli's real wiring), and a site admin push proceeds.
func TestPreReceiveAdminBypassesOverQuotaNamespace(t *testing.T) {
	f := newPlanReadOnlyFixture(t, overFreePool, true)
	out := f.preReceive(t, map[string]string{PusherULIDEnv: f.adminID})
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0 (site admin bypass). Stderr=%q", out.ExitCode, out.Stderr)
	}
}

// TestPreReceiveUnknownPusherNotTreatedAsAdmin: an unrecognized (or absent)
// pusher ULID must never grant the bypass — fail closed on an unknown actor.
func TestPreReceiveUnknownPusherNotTreatedAsAdmin(t *testing.T) {
	f := newPlanReadOnlyFixture(t, overFreePool, true)
	out := f.preReceive(t, map[string]string{PusherULIDEnv: "not-a-real-user"})
	if out.ExitCode != 1 {
		t.Fatalf("ExitCode = %d; want 1 (unknown pusher must not bypass)", out.ExitCode)
	}
}

// TestPreReceiveEnforcementOffAllowsOverQuotaNamespace: GITSTACK_PLAN_ENFORCE
// unset (the default) must leave every push working regardless of usage.
func TestPreReceiveEnforcementOffAllowsOverQuotaNamespace(t *testing.T) {
	f := newPlanReadOnlyFixture(t, overFreePool, false)
	out := f.preReceive(t, nil)
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0 (enforcement off). Stderr=%q", out.ExitCode, out.Stderr)
	}
}

// TestPreReceiveUnderQuotaAllowed: a namespace comfortably under its cap is
// unaffected.
func TestPreReceiveUnderQuotaAllowed(t *testing.T) {
	f := newPlanReadOnlyFixture(t, underFreePool, true)
	out := f.preReceive(t, nil)
	if out.ExitCode != 0 {
		t.Fatalf("ExitCode = %d; want 0 (under quota). Stderr=%q", out.ExitCode, out.Stderr)
	}
}
