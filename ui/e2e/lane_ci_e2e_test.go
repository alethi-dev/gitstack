//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	httpserver "github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// TestLaneCIApprovalE2E drives approving CI on a contributor's lane
// (lane-ci-approval.spec.ts, docs/design/2026-11-24-lane-ci-approval.md) on
// a public repo whose main requires the Buildkite check of the server's
// in-process stand-in. bob owns the repo; alice, who cannot write it, has
// two reviews in her lanes: R1 changes a plain file, R2 a GitHub workflow,
// a file CI setup reads.
func TestLaneCIApprovalE2E(t *testing.T) {
	if _, err := exec.LookPath("bunx"); err != nil {
		t.Skip("bunx not found; skipping browser e2e")
	}
	specs := e2eSpecs(t, []string{"lane-ci-approval.spec.ts"})
	useReviewData(t)

	root := repocachetest.Root(t)
	// A repo of its own: the instance's review database is shared with
	// the other harnesses, which seed tester/demo's R1.
	const ns, name = "tester", "lanes"
	bare := repotest.Path(root, ns, name)
	ownerULID := "01HZ" + strings.Repeat("B", 22)
	aliceULID := "01HZ" + strings.Repeat("A", 22)
	lanes := buildLaneRepo(t, bare, aliceULID)

	sqlDB := dbtest.Open(t)
	usrs := users.NewPostgresStore(sqlDB)
	mustAdd(t, usrs, users.User{ULID: ownerULID, Handle: "bob", DisplayName: "Bob"})
	mustAdd(t, usrs, users.User{ULID: aliceULID, Handle: "alice", DisplayName: "Alice"})
	rps := registry.NewPostgresStore(sqlDB)
	if err := rps.Create(t.Context(), registry.Repo{ID: repotest.ID(ns, name), Namespace: ns, Name: name,
		OwnerULID: ownerULID, Visibility: registry.VisibilityPublic}); err != nil {
		t.Fatalf("repo create: %v", err)
	}
	for i, l := range lanes {
		rev := &store.Review{
			ReviewID: l.reviewID, Repo: ns + "/" + name, BranchName: l.key, BaseBranch: "main",
			PositionInStack: 1, AuthorULID: aliceULID, Title: l.title, Status: store.StatusOpen,
			CreatedAt: "2026-11-24T10:00:00Z", DefaultMergeKind: store.MergeKindSquash,
			Patchsets: []store.Patchset{{
				Num: 1, Kind: store.PatchsetKindInitial, BaseSHA: l.base, TipSHA: l.tip, CommitSHAs: []string{l.tip},
				BranchPushID: "push-" + l.reviewID, CreatedAt: "2026-11-24T10:00:00Z", PushedByULID: aliceULID,
			}},
		}
		if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
			t.Fatalf("seed review %d: %v", i, err)
		}
		storetest.RecordManifest(t, bare, l.key)
	}

	sess := sessions.NewStore(sqlDB)
	session := func(u string) (cookie, csrf string) {
		cookie, csrf = randHex(t), randHex(t)
		sess.Put(t.Context(), cookie, sessions.Session{UserULID: u, CSRFToken: csrf,
			ExpiresAt: time.Now().Add(time.Hour), AuthedAt: time.Now()})
		return cookie, csrf
	}
	bobCookie, bobCSRF := session(ownerULID)
	aliceCookie, _ := session(aliceULID)

	bus := events.New()
	devs := devices.NewPostgresStore(sqlDB)
	srv, err := httpserver.New(&config.Config{RepoRoot: root}, "srv-token", usrs, rps, sess, devs, bus)
	if err != nil {
		t.Fatalf("httpserver.New: %v", err)
	}
	// The app database's stores, the lane CI approvals among them.
	srv.WithAdminDB(sqlDB)
	srv.WithChecks(checks.NewStore(sqlDB))
	srv.WithIntegrations(integrations.NewStore(sqlDB, sqlDB, "e2e-secret-key"))
	// The queue of build requests, which records the build each approval
	// started, so Cancel CI can stop it.
	srv.WithCIRequests(cirequests.NewStore(sqlDB, sqlDB))
	_, bk := srv.UseLocalBuildkite()
	srv.WithCIConnectors(connect.Registry{bk.Kind(): bk})
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: usrs, Repos: rps, RepoRoot: root, Sessions: sess, Devices: devs, Bus: bus,
		Feedback:        feedback.NewPostgresStore(sqlDB),
		ReviewAggregate: srv.LiveReviewAggregate,
		Builders:        srv.BuildersService(),
	}); err != nil {
		t.Fatalf("ui RegisterRoutes: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	// bob connects the stand-in's sandbox/ci pipeline, whose check
	// (buildkite:ci) main requires.
	body, _ := json.Marshal(map[string]any{"kind": "buildkite", "settings": map[string]string{
		"organization": "sandbox", "pipeline": "ci", "api_token": "bkua_sandbox_local"}})
	req, _ := http.NewRequest("POST", ts.URL+"/api/v1/repos/"+ns+"/"+name+"/integrations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", bobCSRF)
	req.AddCookie(&http.Cookie{Name: "gs_session", Value: bobCookie})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect buildkite: %v", err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("connect buildkite = %d", res.StatusCode)
	}

	runPlaywright(t, specs,
		"LANE_BASE_URL="+ts.URL,
		"LANE_REPO="+ns+"/"+name,
		"LANE_MAINTAINER_SESSION="+bobCookie,
		"LANE_CONTRIBUTOR_SESSION="+aliceCookie,
		"LANE_REVIEW="+lanes[0].reviewID,
		"LANE_CI_FILES_REVIEW="+lanes[1].reviewID,
	)
}

// laneFixture is one review on a contributor's lane: its stack key and the
// commit it adds on main.
type laneFixture struct {
	reviewID, title, key string
	base, tip            string
}

// buildLaneRepo makes the bare repo: main requiring buildkite:ci, and two
// of owner's lanes off it, each one review's commit, with the lane's tip
// and manifest refs as a push leaves them.
func buildLaneRepo(t *testing.T, bare, owner string) []laneFixture {
	t.Helper()
	work := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", work}, args...)...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e.test",
			"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e.test",
		)
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	writeFile(t, work, "README.md", "# lane fixture\n")
	writeFile(t, work, ".gitstack/policy.star", "def review(r):\n    return [check(\"buildkite:ci\")]\n")
	git("add", "-A")
	git("commit", "-q", "-m", "base")
	base := git("rev-parse", "HEAD")

	lanes := []laneFixture{
		{reviewID: "R1", title: "docs: fix the README", key: refs.LaneStack(owner, "fix").Key()},
		{reviewID: "R2", title: "ci: cache the module download", key: refs.LaneStack(owner, "ci-cache").Key()},
	}
	git("checkout", "-q", "-b", "fix", base)
	writeFile(t, work, "README.md", "# lane fixture\n\nFixed.\n")
	git("commit", "-qam", "docs: fix the README")
	lanes[0].tip = git("rev-parse", "HEAD")
	git("checkout", "-q", "-b", "ci-cache", base)
	writeFile(t, work, ".github/workflows/ci.yml", "on: push\njobs:\n  test: {runs-on: ubuntu-latest}\n")
	git("add", "-A")
	git("commit", "-q", "-m", "ci: cache the module download")
	lanes[1].tip = git("rev-parse", "HEAD")
	git("checkout", "-q", "main")

	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatalf("mkdir bare parent: %v", err)
	}
	if out, err := exec.Command("git", "init", "-q", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	push := []string{"push", "-q", bare, "main:refs/heads/main"}
	for i := range lanes {
		lanes[i].base = base
		push = append(push, lanes[i].tip+":"+refs.StackTipRef(lanes[i].key))
	}
	git(push...)
	for _, l := range lanes {
		blob, err := manifest.MarshalBlob(&manifest.Manifest{Branch: refs.ManifestBranch(l.key), BranchTip: l.tip,
			Reviews: []manifest.ManifestRow{{ReviewID: l.reviewID, TipSHA: l.tip}}})
		if err != nil {
			t.Fatal(err)
		}
		hash := exec.Command("git", "-C", bare, "hash-object", "-w", "--stdin")
		hash.Stdin = bytes.NewReader(blob)
		sha, err := hash.Output()
		if err != nil {
			t.Fatalf("hash manifest: %v", err)
		}
		ref, err := refs.ManifestRef(l.key)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "-C", bare, "update-ref", ref, strings.TrimSpace(string(sha))).CombinedOutput(); err != nil {
			t.Fatalf("update-ref %s: %v\n%s", ref, err, out)
		}
	}
	return lanes
}
