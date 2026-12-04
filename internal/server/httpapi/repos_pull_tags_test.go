package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
)

// A tag made on GitHub reaches GitStack through the push webhook, with its
// objects (production's commit is on no branch GitStack has yet), and stays
// in GitStack when GitHub deletes it.
func TestTagSyncFromGitHubWebhook(t *testing.T) {
	t.Parallel()
	_, srv, _, forge, gh, _, prod := deployBranchFixture(t)
	ctx := context.Background()
	must(t, newGitCmd(gh, "-c", "user.name=t", "-c", "user.email=t@example.com", "tag", "-a", "v1.0.0", "-m", "v1.0.0", prod))
	obj := ghTip(t, gh, "refs/tags/v1.0.0")

	srv.syncTagFromGitHub(ctx, "tester", "app", "v1.0.0", obj)
	if got := ghTip(t, forge, "refs/tags/v1.0.0"); got != obj {
		t.Fatalf("GitStack v1.0.0 = %q; want GitHub's %s", got, obj)
	}
	if got := ghTip(t, forge, "refs/heads/production"); got != "" {
		t.Fatalf("a tag sync created production at %s", got)
	}

	must(t, newGitCmd(gh, "update-ref", "-d", "refs/tags/v1.0.0"))
	srv.syncTagFromGitHub(ctx, "tester", "app", "v1.0.0", githubapp.ZeroSHA)
	if got := ghTip(t, forge, "refs/tags/v1.0.0"); got != obj {
		t.Fatalf("after GitHub's delete GitStack v1.0.0 = %q; want kept at %s", got, obj)
	}
}

type tagStatusRow struct {
	Ref         string `json:"ref"`
	SHA         string `json:"sha"`
	Error       string `json:"error"`
	GitHubSHA   string `json:"github_sha"`
	TagConflict bool   `json:"tag_conflict"`
	Hint        string `json:"hint"`
}

// tagStatusRows is mirror-status's rows for tags, by full ref.
func tagStatusRows(t *testing.T, ts string) map[string]tagStatusRow {
	t.Helper()
	req, _ := http.NewRequest("GET", ts+"/api/v1/repos/tester/app/mirror/status?include_missing=1", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var out struct {
		Refs []tagStatusRow `json:"refs"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	rows := map[string]tagStatusRow{}
	for _, r := range out.Refs {
		if strings.HasPrefix(r.Ref, "refs/tags/") {
			rows[r.Ref] = r
		}
	}
	return rows
}

// A tag GitHub has at another object never moves GitStack's: the webhook
// keeps GitStack's, mirror-status shows the conflict with GitHub's object
// and the way to settle it, and once GitHub deletes its tag the conflict
// is gone while GitStack's tag stays.
func TestTagConflictKeptAndShown(t *testing.T) {
	t.Parallel()
	ts, srv, _, forge, gh, mainTip, prod := deployBranchFixture(t)
	ctx := context.Background()
	mustUpdateRef(t, forge, "refs/tags/v2", mainTip)
	mustUpdateRef(t, gh, "refs/tags/v2", prod)

	srv.syncTagFromGitHub(ctx, "tester", "app", "v2", prod)
	if got := ghTip(t, forge, "refs/tags/v2"); got != mainTip {
		t.Fatalf("GitStack v2 = %q; want kept at %s", got, mainTip)
	}
	row, ok := tagStatusRows(t, ts)["refs/tags/v2"]
	if !ok || !row.TagConflict || row.GitHubSHA != prod || !strings.Contains(row.Error, mainTip) || !strings.Contains(row.Hint, "pull-github --tags") {
		t.Fatalf("v2 row = %+v (found %v); want a tag conflict naming both objects", row, ok)
	}

	must(t, newGitCmd(gh, "update-ref", "-d", "refs/tags/v2"))
	srv.syncTagFromGitHub(ctx, "tester", "app", "v2", githubapp.ZeroSHA)
	if row, ok := tagStatusRows(t, ts)["refs/tags/v2"]; ok {
		t.Fatalf("conflict row survived GitHub's delete: %+v", row)
	}
	if got := ghTip(t, forge, "refs/tags/v2"); got != mainTip {
		t.Fatalf("GitStack v2 = %q; want kept at %s", got, mainTip)
	}
}

// pull-github --tags creates every tag GitStack lacks in one pass and
// reports the conflicts; its dry run creates nothing.
func TestRepoPullTags(t *testing.T) {
	t.Parallel()
	ts, _, _, forge, gh, mainTip, prod := deployBranchFixture(t)
	mustUpdateRef(t, gh, "refs/tags/v1", prod)
	mustUpdateRef(t, gh, "refs/tags/v2", prod)
	mustUpdateRef(t, forge, "refs/tags/v2", mainTip)
	pull := func(body string) adminstate.RepoPullReport {
		t.Helper()
		req, _ := http.NewRequest("POST", ts+"/api/v1/repos/tester/app/pull", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer test-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("pull %s = %d; want 200", body, res.StatusCode)
		}
		var rep adminstate.RepoPullReport
		if err := json.NewDecoder(res.Body).Decode(&rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	actions := func(rep adminstate.RepoPullReport) map[string]string {
		m := map[string]string{}
		for _, a := range rep.Tags {
			m[a.Tag] = a.Action
		}
		return m
	}

	if got := actions(pull(`{"tags":true,"dry_run":true}`)); got["v1"] != "created" || got["v2"] != "conflict" {
		t.Fatalf("dry run tags = %v", got)
	}
	if got := ghTip(t, forge, "refs/tags/v1"); got != "" {
		t.Fatalf("dry run created v1 at %s", got)
	}
	if rep := pull(`{}`); len(rep.Tags) != 0 {
		t.Fatalf("a pull without tags reported tags: %+v", rep.Tags)
	}

	if got := actions(pull(`{"tags":true}`)); got["v1"] != "created" || got["v2"] != "conflict" {
		t.Fatalf("tags = %v", got)
	}
	if got := ghTip(t, forge, "refs/tags/v1"); got != prod {
		t.Fatalf("GitStack v1 = %q; want %s", got, prod)
	}
	if got := ghTip(t, forge, "refs/tags/v2"); got != mainTip {
		t.Fatalf("GitStack v2 = %q; want kept at %s", got, mainTip)
	}
	if row := tagStatusRows(t, ts)["refs/tags/v2"]; !row.TagConflict {
		t.Fatalf("v2 row = %+v; want the conflict recorded", row)
	}
}
