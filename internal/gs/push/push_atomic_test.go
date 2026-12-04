package push

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestRejectedBranchLeavesServerManifestUntouched pins issue #271: gs push
// updates the branch and the manifest in one git push, and the manifest
// refspec is force-prefixed. Without --atomic, git applies the two ref
// updates independently, so when the branch update is refused (a lease or
// fast-forward failure because another clone moved the branch) the server
// still takes the manifest, which then describes a branch tip the branch
// does not have. With --atomic the whole push is refused: the server's
// manifest ref and branch stay where the other clone left them, and the
// local manifest mirror ref does not advance.
func TestRejectedBranchLeavesServerManifestUntouched(t *testing.T) {
	cases := []struct {
		name    string
		force   bool
		wantMsg string
		// serverRace: clone B's commit reaches the server on another branch,
		// and a pre-receive hook moves feature onto it while clone A's push
		// is in flight. Clone A's client-side checks all pass (it saw the
		// branch at c1), so the refusal is receive-pack's own
		// compare-and-swap on the branch ref: the concurrent-push race.
		serverRace bool
		moveSelf   func(t *testing.T, dir string) string // returns the new local tip
	}{
		{
			// gs amended: the push force-with-leases the branch, and the
			// lease is stale because the other clone pushed since.
			name:    "lease",
			force:   true,
			wantMsg: "force-with-lease rejected: remote ref changed",
			moveSelf: func(t *testing.T, dir string) string {
				if err := writeFile(dir, "a.txt", "a amended\n"); err != nil {
					t.Fatal(err)
				}
				git(t, dir, "add", "a.txt")
				git(t, dir, "commit", "-q", "--amend", "-m", "a amended")
				return git(t, dir, "rev-parse", "HEAD")
			},
		},
		{
			// gs commit extended the stack: a plain push, refused because
			// the other clone pushed since ("fetch first": this clone has
			// never seen the commit the server's branch now points at).
			// The name stays free of diagnosis keywords: t.TempDir paths
			// carry it into the transcript.
			name:    "extend",
			wantMsg: "remote moved under you",
			moveSelf: func(t *testing.T, dir string) string {
				return commit(t, dir, "c.txt", "c\n")
			},
		},
		{
			name:       "race",
			serverRace: true,
			wantMsg:    "remote moved under you",
			moveSelf: func(t *testing.T, dir string) string {
				return commit(t, dir, "c.txt", "c\n")
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			server := t.TempDir()
			git(t, server, "init", "-q", "--bare")

			// Clone A pushes R1 and the manifest describing it.
			a := t.TempDir()
			git(t, a, "init", "-q", "-b", "feature")
			git(t, a, "remote", "add", "origin", server)
			c1 := commit(t, a, "a.txt", "a\n")
			saveOneReviewManifest(t, a, c1)
			if _, err := Push(ctx, Opts{Workdir: a}); err != nil {
				t.Fatalf("initial push: %v", err)
			}

			// Clone B, byte-identical to A, extends R1 and pushes first.
			b := t.TempDir()
			if out, err := exec.Command("cp", "-a", a+"/.", b).CombinedOutput(); err != nil {
				t.Fatalf("copy clone: %v\n%s", err, out)
			}
			c2 := commit(t, b, "b.txt", "b\n")
			if tc.serverRace {
				git(t, b, "push", "-q", "origin", "HEAD:refs/heads/other")
				// Ref updates are refused inside the push quarantine, so
				// the hook steps out of it; c2 is already in the main
				// object store.
				hook := "#!/bin/sh\nenv -u GIT_QUARANTINE_PATH git update-ref refs/heads/feature " + c2 + "\n"
				if err := os.WriteFile(filepath.Join(server, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
					t.Fatal(err)
				}
			} else {
				saveOneReviewManifest(t, b, c2)
				if _, err := Push(ctx, Opts{Workdir: b}); err != nil {
					t.Fatalf("clone B push: %v", err)
				}
			}
			serverManifest := git(t, server, "rev-parse", manifestRef("feature"))

			// Clone A moves R1 on its own and pushes: the branch update must
			// be refused, and with it the manifest update.
			mirrorBefore := git(t, a, "rev-parse", manifestRef("feature"))
			tip := tc.moveSelf(t, a)
			saveOneReviewManifest(t, a, tip)
			res, err := Push(ctx, Opts{Workdir: a, Force: tc.force})
			if err == nil {
				t.Fatal("push over a branch another clone moved succeeded; want a refusal")
			}
			transcript := ""
			if res != nil {
				transcript = res.Stderr
			}
			t.Logf("git push transcript:\n%s", transcript)

			if got := git(t, server, "rev-parse", "refs/heads/feature"); got != c2 {
				t.Errorf("server branch = %s, want %s, where clone B moved it", got, c2)
			}
			if got := git(t, server, "rev-parse", manifestRef("feature")); got != serverManifest {
				t.Errorf("server manifest ref moved to %s on a push whose branch update was refused; want %s, its value before the push (the push was not atomic)", got, serverManifest)
			}
			if got := git(t, a, "rev-parse", manifestRef("feature")); got != mirrorBefore {
				t.Errorf("local manifest mirror ref advanced to %s on a refused push; want %s", got, mirrorBefore)
			}

			// The refusal reads as the branch moving, not as the manifest ref
			// failing: "(atomic push failed)" on the manifest line must not
			// pull the diagnosis anywhere else.
			var rec *repostate.Recovery
			if !errors.As(err, &rec) {
				t.Fatalf("err = %v (%T), want a *repostate.Recovery", err, err)
			}
			if !strings.HasPrefix(rec.Msg, tc.wantMsg) || rec.Next != "gs sync" {
				t.Errorf("recovery = %q / next %q, want %q / gs sync", rec.Msg, rec.Next, tc.wantMsg)
			}
		})
	}
}

func manifestRef(branch string) string {
	return "refs/gitstack/branches/" + branch + "/manifest"
}

// saveOneReviewManifest writes a one-review manifest whose review and branch
// tips are tip.
func saveOneReviewManifest(t *testing.T, dir, tip string) {
	t.Helper()
	m := &manifest.Manifest{
		Branch:    "feature",
		BranchTip: tip,
		Reviews:   []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip}},
	}
	if err := manifest.Save(dir, m); err != nil {
		t.Fatal(err)
	}
}

// TestPushRefusesServerWithoutAtomic: against a receive-pack that does not
// advertise the atomic capability, gs push refuses outright (no non-atomic
// fallback), names the version floor, and writes nothing on the server.
func TestPushRefusesServerWithoutAtomic(t *testing.T) {
	server := t.TempDir()
	git(t, server, "init", "-q", "--bare")
	git(t, server, "config", "receive.advertiseAtomic", "false")

	a := t.TempDir()
	git(t, a, "init", "-q", "-b", "feature")
	git(t, a, "remote", "add", "origin", server)
	c1 := commit(t, a, "a.txt", "a\n")
	saveOneReviewManifest(t, a, c1)
	res, err := Push(context.Background(), Opts{Workdir: a})
	if err == nil {
		t.Fatal("push to a server without the atomic capability succeeded; want a refusal")
	}
	if res != nil {
		t.Logf("git push transcript:\n%s", res.Stderr)
	}
	var rec *repostate.Recovery
	if !errors.As(err, &rec) {
		t.Fatalf("err = %v (%T), want a *repostate.Recovery", err, err)
	}
	if !strings.Contains(rec.Msg, "2.4 or later") {
		t.Errorf("recovery = %q, want it to name the server git version floor", rec.Msg)
	}
	if refs := git(t, server, "for-each-ref"); refs != "" {
		t.Errorf("server has refs after a refused push:\n%s", refs)
	}
}
