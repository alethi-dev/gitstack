package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// ciEventsServer is newCITestServer with the request queue, a connected
// Buildkite integration, and main holding a policy whose [ci] table builds
// release/* pushes and v* tags.
func ciEventsServer(t *testing.T) (ciTestServer, string, string) {
	t.Helper()
	c := newCITestServer(t)
	c.srv.WithCIRequests(cirequests.NewStore(c.db, c.db))
	id := c.connect(t)["id"].(string)
	bare := registeredBare(t, c.srv, "tester", "demo")
	base, _, _, _ := seedTwoCommits(t, bare)
	main := commitFile(t, bare, base, ".gitstack/policy.toml", "[ci]\nbranches = [\"release/*\"]\ntags = [\"v*\"]\n")
	mustUpdateRef(t, bare, "refs/heads/main", main)
	return c, id, main
}

func TestCIRefsMovedQueuesEveryTrigger(t *testing.T) {
	t.Parallel()
	c, id, main := ciEventsServer(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	sha := func(s string) string { return s + main[len(s):] }

	c.srv.CIRefsMoved(ctx, *rec, gitserver.BranchesMoved{Cause: gitserver.CauseLand,
		Moves: []gitserver.BranchMove{{Branch: "main", Old: sha("1"), New: sha("a")}, {Branch: "feat", Old: sha("2"), New: zeroCommit}}})
	c.srv.CIRefsMoved(ctx, *rec, gitserver.BranchesMoved{Cause: gitserver.CausePush, ActorULID: "01PERSON",
		Moves: []gitserver.BranchMove{{Branch: "release/1", Old: zeroCommit, New: sha("b")}},
		Tags:  []gitserver.TagMove{{Name: "v1.0", New: sha("c")}, {Name: "nightly", New: sha("d")}, {Name: "v0.9", Old: sha("e")}}})
	// None of these build: a stack branch, the base branch pushed, an
	// unmatched branch, and a branch the integration's own token pushed.
	c.srv.CIRefsMoved(ctx, *rec, gitserver.BranchesMoved{Cause: gitserver.CausePush, StackPush: true,
		Moves: []gitserver.BranchMove{{Branch: "release/2", Old: zeroCommit, New: sha("f")}}})
	c.srv.CIRefsMoved(ctx, *rec, gitserver.BranchesMoved{Cause: gitserver.CausePush,
		Moves: []gitserver.BranchMove{{Branch: "main", Old: zeroCommit, New: sha("f")}, {Branch: "feature", Old: zeroCommit, New: sha("f")}}})
	c.srv.CIRefsMoved(ctx, *rec, gitserver.BranchesMoved{Cause: gitserver.CausePush, ActorULID: integrationActorPrefix + id,
		Moves: []gitserver.BranchMove{{Branch: "release/3", Old: zeroCommit, New: sha("f")}}})

	got, err := c.srv.ciRequests.ForRepo(ctx, rec.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"main refs/heads/main": true, "push refs/heads/release/1": true, "tag refs/tags/v1.0": true}
	if len(got) != len(want) {
		t.Fatalf("queued %d requests, want %d: %+v", len(got), len(want), got)
	}
	for _, r := range got {
		if !want[r.Event+" "+r.Ref] || r.IntegrationID != id {
			t.Errorf("unexpected request %+v", r)
		}
	}

	// The job delivers them to Buildkite and records each build as a
	// check on its commit.
	c.srv.deliverCIRequests(ctx)
	builds := c.fake.Builds()
	if len(builds) != 3 {
		t.Fatalf("builds = %+v", builds)
	}
	for _, b := range builds {
		switch b.MetaData["gitstack_event"] {
		case "tag":
			if b.Branch != "v1.0" || b.Env["GITSTACK_REF"] != "refs/tags/v1.0" || b.Commit != sha("c") {
				t.Errorf("tag build = %+v", b)
			}
		case "main":
			if b.Branch != "main" || b.Env["GITSTACK_EVENT"] != "main" || b.Env["GITSTACK_DELIVERY"] == "" {
				t.Errorf("main build = %+v", b)
			}
		case "push":
			if b.Branch != "release/1" {
				t.Errorf("push build = %+v", b)
			}
		default:
			t.Errorf("build with no event: %+v", b)
		}
	}
	for _, r := range got {
		after, _, _ := c.srv.ciRequests.Get(ctx, r.ID)
		if after.State != cirequests.StateDone || after.ExternalID == "" {
			t.Errorf("request after delivery = %+v", after)
		}
	}
	rows, _ := c.checks.ChecksForCommits(ctx, "tester", "demo", []string{sha("a")})
	if len(rows[sha("a")]) != 1 || rows[sha("a")][0].Outcome != checks.OutcomeRunning {
		t.Fatalf("main's check = %+v", rows)
	}
}

func TestCIDeliveryRetriesThenBreaks(t *testing.T) {
	t.Parallel()
	c, id, main := ciEventsServer(t)
	ctx := context.Background()
	rec, _ := c.srv.repos.Get(ctx, "tester", "demo")
	// A pipeline Buildkite does not have: a refusal that is not final.
	in, _, _ := c.ints.Get(ctx, id)
	in.Settings["pipeline"] = "gone"
	if _, err := c.db.ExecContext(ctx, `UPDATE integrations SET settings_json = '{"organization":"acme","pipeline":"gone"}' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	c.srv.ciQueue.Enqueue(ctx, *rec, cirequests.Request{Event: cirequests.EventMain, Ref: "refs/heads/main", SHA: main}, "")
	c.srv.deliverCIRequests(ctx)
	list, _ := c.srv.ciRequests.ForRepo(ctx, rec.ID, 5)
	if len(list) != 1 || list[0].State != cirequests.StatePending || list[0].LastError == "" {
		t.Fatalf("after a failed delivery: %+v", list)
	}
	// A revoked token is final, and breaks the integration.
	in.Secrets["api_token"] = "bkua_revoked"
	if err := c.ints.SetSecrets(ctx, id, in.Secrets, ""); err != nil {
		t.Fatal(err)
	}
	// Its backoff over, the job tries it again.
	if _, err := c.db.ExecContext(ctx, `UPDATE ci_build_requests SET next_at = now() - interval '1 minute' WHERE id = $1`, list[0].ID); err != nil {
		t.Fatal(err)
	}
	c.srv.deliverCIRequests(ctx)
	after, _, _ := c.srv.ciRequests.Get(ctx, list[0].ID)
	if after.State != cirequests.StateFailed {
		t.Fatalf("after a revoked token: %+v", after)
	}
	if in, _, _ := c.ints.Get(ctx, id); in.Status != "broken" {
		t.Fatalf("integration = %q, want broken", in.Status)
	}
}

// zeroCommit is git's id for no commit.
const zeroCommit = "0000000000000000000000000000000000000000"
