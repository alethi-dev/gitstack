package httpapi

import (
	"context"
	"net/http"
	"os/exec"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func TestWriterCannotLandAnotherAuthorsReview(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	eve := eveUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob, eve})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	mustAddRepoWriter(t, srv, "alice", "demo", eve.ULID)
	bare := registeredBare(t, srv, "alice", "demo")

	base := commitFile(t, bare, "", "base.txt", "base\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitFile(t, bare, base, "change.txt", "change\n")
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = eve.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	seedLGTM(t, bare, "R1", alice.ULID)

	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, bobToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", res.StatusCode)
	}
}

// A change to the landing policy is owner-controlled: while an owner other
// than its author could approve it, a writer's LGTM on it is refused.
func TestPolicyFileLGTMRequiresOwner(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	eve := eveUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob, eve})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	if err := srv.repos.SetGrant(context.Background(), "alice", "demo", eve.ULID, registry.RoleOwner, ""); err != nil {
		t.Fatal(err)
	}
	bare := registeredBare(t, srv, "alice", "demo")

	base := commitPolicyFile(t, bare, "", "[issues]\nrequire_fixes = false\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitGitstackFile(t, bare, base, "policy.star", star("lgtms(1)"))
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = alice.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}

	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/submit", `{"verdict":"lgtm","ops":[]}`, bobToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("status %d, want 403", res.StatusCode)
	}
}

func TestPolicyFileLandRequiresOwnerLGTM(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	bob := bobUser()
	eve := eveUser()
	ts, srv := newServerWithUsers(t, []users.User{alice, bob, eve})
	mustCreateRepo(t, srv, "alice", "demo")
	mustAddRepoWriter(t, srv, "alice", "demo", bob.ULID)
	mustAddRepoWriter(t, srv, "alice", "demo", eve.ULID)
	bare := registeredBare(t, srv, "alice", "demo")

	base := commitPolicyFile(t, bare, "", "[issues]\nrequire_fixes = false\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	tip := commitGitstackFile(t, bare, base, "policy.star", star("lgtms(1)"))
	r := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
	r.Repo = "alice/demo"
	r.AuthorULID = bob.ULID
	if _, err := storetest.SaveReview(context.Background(), bare, r, ""); err != nil {
		t.Fatal(err)
	}
	seedLGTM(t, bare, "R1", eve.ULID)

	res := doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, bobToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("status %d, want 409", res.StatusCode)
	}
	if code := errCode(t, res); code != "owners_approval_required" {
		t.Fatalf("error code = %q, want owners_approval_required", code)
	}

	seedLGTM(t, bare, "R1", alice.ULID)
	res = doAuthPOST(t, ts, "/api/v1/repos/alice/demo/reviews/R1/land", `{}`, bobToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status %d, want 200: %s", res.StatusCode, errCode(t, res))
	}
}

// commitPolicyFile commits content as .gitstack/policy.toml on top of
// parent's tree (an empty tree when parent is "").
func commitPolicyFile(t *testing.T, bare, parent, content string) string {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"--git-dir", bare}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	hash := exec.Command("git", "--git-dir", bare, "hash-object", "-w", "--stdin")
	hash.Stdin = strings.NewReader(content)
	blobOut, err := hash.CombinedOutput()
	if err != nil {
		t.Fatalf("hash policy blob: %v\n%s", err, blobOut)
	}
	policyBlob := strings.TrimSpace(string(blobOut))

	mkGitstack := exec.Command("git", "--git-dir", bare, "mktree")
	mkGitstack.Stdin = strings.NewReader("100644 blob " + policyBlob + "\tpolicy.toml\n")
	subtreeOut, err := mkGitstack.CombinedOutput()
	if err != nil {
		t.Fatalf("mktree .gitstack: %v\n%s", err, subtreeOut)
	}
	gitstackTree := strings.TrimSpace(string(subtreeOut))

	var rootEntries []string
	if parent != "" {
		lsOut, err := exec.Command("git", "--git-dir", bare, "ls-tree", parent).CombinedOutput()
		if err != nil {
			t.Fatalf("ls-tree %s: %v\n%s", parent, err, lsOut)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(lsOut)), "\n") {
			if line == "" {
				continue
			}
			fields := strings.SplitN(line, "\t", 2)
			if len(fields) == 2 && fields[1] == ".gitstack" {
				continue
			}
			rootEntries = append(rootEntries, line)
		}
	}
	rootEntries = append(rootEntries, "040000 tree "+gitstackTree+"\t.gitstack")
	mkRoot := exec.Command("git", "--git-dir", bare, "mktree")
	mkRoot.Stdin = strings.NewReader(strings.Join(rootEntries, "\n") + "\n")
	rootOut, err := mkRoot.CombinedOutput()
	if err != nil {
		t.Fatalf("mktree root: %v\n%s", err, rootOut)
	}
	rootTree := strings.TrimSpace(string(rootOut))
	if parent == "" {
		return git("commit-tree", rootTree, "-m", "owners")
	}
	return git("commit-tree", rootTree, "-p", parent, "-m", "owners")
}
