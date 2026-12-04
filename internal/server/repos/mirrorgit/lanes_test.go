package mirrorgit

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

const laneULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

// Lanes (refs/lanes/<ulid>/*) are contributors' stacks and never reach
// GitHub: a push to the mirror runs the pushed tree's own workflows with the
// repo's secrets. The mirror moves only refs/heads/<branch>, so a lane and
// its manifest stay behind even when the forge's branch of the same name is
// mirrored, and a pull from GitHub leaves them alone.
func TestMirrorNeverCarriesLanes(t *testing.T) {
	gs, gh, base := pullRepos(t)
	lane := commitOnParent(t, gs, base, "lane work")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/lanes/"+laneULID+"/fix", lane)
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/gitstack/lanes/"+laneULID+"/fix/manifest", lane)
	owner := commitOnParent(t, gs, base, "owner work")
	mustGit(t, "", "--git-dir", gs, "update-ref", "refs/heads/fix", owner)

	if err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "fix", New: owner}); err != nil {
		t.Fatalf("mirror push of fix: %v", err)
	}
	if got := ghHas(t, gh, "fix"); got != owner {
		t.Fatalf("GitHub fix = %q; want the owner branch %s", got, owner)
	}
	if refs := gitCapture(t, gh, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, "lanes") {
		t.Errorf("GitHub has lane refs:\n%s", refs)
	}
	if heads, err := RemoteHeads(context.Background(), gs, gh); err != nil || heads["fix"] != owner {
		t.Errorf("RemoteHeads = %v, %v", heads, err)
	}

	if _, err := PullFromGitHub(context.Background(), gs, gh, PullOptions{}); err != nil {
		t.Fatalf("pull: %v", err)
	}
	if got := strings.TrimSpace(gitCapture(t, gs, "rev-parse", "refs/lanes/"+laneULID+"/fix")); got != lane {
		t.Errorf("lane after a pull = %s; want it left at %s", got, lane)
	}
}

// The last step before git push refuses a lane key outright, whatever
// queued it: a server operation that moved a lane (a restack, an abandon,
// a land's branch delete) publishes the move under the lane's key.
func TestPushMirrorMoveRefusesLaneKeys(t *testing.T) {
	gs, gh, base := pullRepos(t)
	lane := commitOnParent(t, gs, base, "lane work")
	err := PushMirrorMove(context.Background(), gs, gh, gitserver.MirrorMove{Branch: "@" + laneULID + "/fix", New: lane, Force: true})
	if err == nil || !strings.Contains(err.Error(), "refusing to mirror lane") {
		t.Fatalf("err = %v; want the lane refusal", err)
	}
	if refs := gitCapture(t, gh, "for-each-ref", "--format=%(refname)"); strings.Contains(refs, laneULID) {
		t.Errorf("GitHub got the lane:\n%s", refs)
	}
}
