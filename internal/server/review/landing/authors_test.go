package landing

import (
	"context"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A squash with KeepAuthors (a contributor's lane) is authored by the
// slice's first author, credits the others as co-authors, and is
// committed by the server, whoever lands it.
func TestSquashKeepsAuthors(t *testing.T) {
	r := newTrailerRepo(t)
	base := r.commit("", "seed", map[string]string{"a": "1\n"})
	c1 := r.commit(base, "eve's fix", map[string]string{"a": "2\n"})
	tree := r.git("", "rev-parse", c1+"^{tree}")
	cmd := exec.Command("git", "--git-dir", r.bare, "commit-tree", tree, "-p", c1, "-m", "bob's touch")
	cmd.Env = append(cmd.Environ(), "GIT_AUTHOR_NAME=Bob", "GIT_AUTHOR_EMAIL=bob@x", "GIT_COMMITTER_NAME=Bob",
		"GIT_COMMITTER_EMAIL=bob@x", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	c2 := strings.TrimSpace(string(out))
	lander := gitcmd.CommitOptions{Identity: gitcmd.Identity{AuthorName: "Lander", AuthorEmail: "lander@x",
		CommitterName: "GitStack", CommitterEmail: "server@x"}}
	for _, keep := range []bool{true, false} {
		plan := &Plan{BaseSnapshot: base, KeepAuthors: keep, Landing: []*store.Review{r.review("R4", store.MergeKindSquash, base, c1, c2)}}
		_, landed, err := BuildLandedHistoryWithOptions(context.Background(), r.bare, plan, "", "", lander)
		if err != nil {
			t.Fatal(err)
		}
		got := r.git("", "log", "-1", "--format=%an <%ae>|%cn|%B", landed[0].CommitSHA)
		if keep {
			if !strings.HasPrefix(got, "Ada <ada@x>|GitStack|") || !strings.Contains(got, "Co-authored-by: Bob <bob@x>") {
				t.Errorf("a lane's squash = %q; want Ada as author, Bob as co-author, the server as committer", got)
			}
		} else if !strings.HasPrefix(got, "Lander <lander@x>|") || strings.Contains(got, "Co-authored-by") {
			t.Errorf("an owner stack's squash = %q; want the lander, no co-authors", got)
		}
	}
}
