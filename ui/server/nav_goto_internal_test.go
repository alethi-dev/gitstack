package server

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/ui/views"
)

func goToLabels(rows []views.NavSearchGoTo) []string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Label)
	}
	return out
}

func goToEnv(viewer *users.User, repo *registry.Repo) navGoToEnv {
	return navGoToEnv{
		viewer:    viewer,
		repo:      repo,
		invites:   true,
		issues:    func() bool { return true },
		hasBranch: func(*registry.Repo, string) bool { return true },
	}
}

func TestNavGoTo_AliasMatching(t *testing.T) {
	t.Parallel()
	alice := &users.User{Handle: "alice"}
	env := goToEnv(alice, nil)
	cases := []struct {
		query string
		want  []string
	}{
		// An exact two-letter alias matches as typed.
		{"me", []string{"Dashboard"}},
		{"my", []string{"Dashboard"}},
		{"  ME ", []string{"Dashboard"}},
		// Two characters match exactly only, never by prefix.
		{"da", nil},
		{"de", nil},
		// Three characters are enough for a prefix.
		{"das", []string{"Dashboard"}},
		{"dar", []string{"Dark theme"}},
		{"tok", []string{"Devices"}},
		{"sub", []string{"Billing and plan"}},
		{"theme", []string{"Dark theme", "Light theme"}},
		// "feedback" offers both the in-place panel and the public board.
		{"feedback", []string{"Send feedback", "Feedback board"}},
		{"feat", []string{"Feedback board"}},
		// One character never matches by prefix.
		{"d", nil},
		{"m", nil},
		// A query that runs past every alias matches nothing.
		{"dashboards", nil},
		{"", nil},
	}
	for _, tc := range cases {
		if got := goToLabels(navGoTo(env, tc.query)); !slices.Equal(got, tc.want) {
			t.Errorf("navGoTo(%q) = %v; want %v", tc.query, got, tc.want)
		}
	}
}

func TestNavGoTo_RowsCarryTargetsAndMatchedAlias(t *testing.T) {
	t.Parallel()
	env := goToEnv(&users.User{Handle: "alice"}, nil)
	rows := navGoTo(env, "tok")
	want := views.NavSearchGoTo{
		Label: "Devices", Alias: "tokens", Hint: "Account", Icon: views.NavGoToIconDevices,
		URL: "/settings#devices", NoBoost: true,
	}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("tok = %+v; want %+v", rows, want)
	}
	queue := navGoTo(env, "queue")
	if len(queue) != 1 || queue[0].URL != "/alice?view=reviews" || queue[0].Action != views.NavGoToQueue {
		t.Errorf("queue = %+v", queue)
	}
	dark := navGoTo(env, "dark")
	if len(dark) != 1 || dark[0].Action != views.NavGoToTheme || dark[0].Theme != "dark" || dark[0].URL != "" {
		t.Errorf("dark = %+v", dark)
	}
	board := navGoTo(env, "board")
	if len(board) != 1 || board[0].URL != "/_feedback/board" || board[0].NoBoost {
		t.Errorf("board = %+v", board)
	}
	settings := navGoTo(env, "settings")
	if len(settings) != 1 || settings[0].URL != "/settings" || !settings[0].NoBoost {
		t.Errorf("settings = %+v", settings)
	}
	docs := navGoTo(env, "help")
	if len(docs) != 1 || docs[0].URL != "/docs/getting-started" || !docs[0].External || !docs[0].NoBoost {
		t.Errorf("help = %+v", docs)
	}
}

func TestNavGoTo_CapsTheGroup(t *testing.T) {
	// Temporarily widen the table's reach: every entry answers to "zz".
	saved := navGoToTable
	t.Cleanup(func() { navGoToTable = saved })
	navGoToTable = nil
	for _, e := range saved {
		e.aliases = []string{"zz"}
		e.show = nil
		navGoToTable = append(navGoToTable, e)
	}
	repo := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	if got := navGoTo(goToEnv(&users.User{Handle: "alice"}, repo), "zz"); len(got) != navGoToMax {
		t.Fatalf("got %d rows; want the cap %d", len(got), navGoToMax)
	}
}

func TestNavGoTo_AdminOnlyForSiteAdmins(t *testing.T) {
	t.Parallel()
	if got := navGoTo(goToEnv(&users.User{Handle: "alice"}, nil), "admin"); len(got) != 0 {
		t.Errorf("non-admin sees %v", goToLabels(got))
	}
	got := navGoTo(goToEnv(&users.User{Handle: "root", IsAdmin: true}, nil), "admin")
	if len(got) != 1 || got[0].URL != "/admin" || !got[0].NoBoost {
		t.Errorf("admin = %+v", got)
	}
}

func TestNavGoTo_InvitesOnlyWhenTheFeatureRuns(t *testing.T) {
	t.Parallel()
	env := goToEnv(&users.User{Handle: "alice"}, nil)
	env.invites = false
	if got := navGoTo(env, "invite"); len(got) != 0 {
		t.Errorf("invites off still offers %v", goToLabels(got))
	}
}

func TestNavGoTo_RepoSectionsOnlyWithARepo(t *testing.T) {
	t.Parallel()
	alice := &users.User{Handle: "alice"}
	for _, q := range []string{"branches", "stacks", "bra", "history", "landed", "commits", "merged", "issues", "code", "files", "tree"} {
		if got := navGoTo(goToEnv(alice, nil), q); len(got) != 0 {
			t.Errorf("%q without a repo = %v", q, goToLabels(got))
		}
	}
	linked := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app", GitHubLink: registry.GitHubLink{Owner: "alice", Repo: "app", InstallationID: 1}}
	env := goToEnv(alice, linked)
	wants := map[string]string{
		"branches": "/alice/app#repo-stacks",
		"stacks":   "/alice/app/stacks",
		"bra":      "/alice/app#repo-stacks",
		"commits":  "/alice/app/history/commits",
		"landed":   "/alice/app/history",
		"merged":   "/alice/app/history",
		"issues":   "/alice/app/issues",
		"code":     "/alice/app/tree/main/",
		"files":    "/alice/app/tree/main/",
		"tree":     "/alice/app/tree/main/",
	}
	for q, want := range wants {
		got := navGoTo(env, q)
		if len(got) != 1 || got[0].URL != want || got[0].Hint != "alice/app" {
			t.Errorf("%q = %+v; want one row to %s", q, got, want)
		}
	}
	// No issues pages when the viewer sees no tracker; no code row for an
	// empty repo. An empty repo's home still renders its Open stacks
	// panel, so Branches stays.
	bare := &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"}
	env = goToEnv(alice, bare)
	env.issues = func() bool { return false }
	env.hasBranch = func(*registry.Repo, string) bool { return false }
	for _, q := range []string{"issues", "code"} {
		if got := navGoTo(env, q); len(got) != 0 {
			t.Errorf("%q = %v; want none", q, goToLabels(got))
		}
	}
	if got := navGoTo(env, "branches"); len(got) != 1 || got[0].URL != "/alice/app#repo-stacks" {
		t.Errorf("branches on an empty repo = %+v", got)
	}
	// On a repo page, two characters still match exactly only: "me" is the
	// dashboard, not also "merged", and "co" is neither commits nor code.
	cases := []struct {
		query string
		want  []string
	}{
		{"me", []string{"Dashboard"}},
		{"mer", []string{"History"}},
		{"co", nil},
		{"com", []string{"History"}},
		{"cod", []string{"Code"}},
		{"bra", []string{"Branches"}},
	}
	for _, tc := range cases {
		if got := goToLabels(navGoTo(goToEnv(alice, linked), tc.query)); !slices.Equal(got, tc.want) {
			t.Errorf("on a repo page navGoTo(%q) = %v; want %v", tc.query, got, tc.want)
		}
	}
}

// "history" offers both views of a repo's history, told apart by their
// sub-labels; "landed" and "commits" each reach one.
func TestNavGoTo_HistoryRows(t *testing.T) {
	t.Parallel()
	env := goToEnv(&users.User{Handle: "alice"}, &registry.Repo{ID: repotest.ID("alice", "app"), Namespace: "alice", Name: "app"})
	type row struct{ sub, url string }
	rows := func(q string) []row {
		var out []row
		for _, g := range navGoTo(env, q) {
			if g.Label != "History" || g.Icon != views.NavGoToIconHistory || g.Hint != "alice/app" {
				t.Errorf("%q: unexpected row %+v", q, g)
			}
			out = append(out, row{g.Sub, g.URL})
		}
		return out
	}
	landed := row{"landed reviews", "/alice/app/history"}
	commits := row{"commits", "/alice/app/history/commits"}
	for q, want := range map[string][]row{
		"hist":    {landed, commits},
		"history": {landed, commits},
		"landed":  {landed},
		"lan":     {landed},
		"commits": {commits},
	} {
		if got := rows(q); !slices.Equal(got, want) {
			t.Errorf("navGoTo(%q) = %+v; want %+v", q, got, want)
		}
	}
}
