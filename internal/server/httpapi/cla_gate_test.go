package httpapi

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The CLA gate on a lane's land holds every commit to its author: the
// lane owner's commits need their agreement to the base branch's CLA blob
// at land time, a writer's are a maintainer's edit, anyone else's refuse
// the land. Who pushed a patchset (a maintainer's amend, the
// contributor's own rebase, the server's restack after a partial land)
// does not matter.
func TestCLAGate(t *testing.T) {
	t.Parallel()
	const eve, bob = "01HPEVEEEEEEEEEEEEEEEEEEEE", "01HPB0BBBBBBBBBBBBBBBBBBBB"
	review := func(id, pushedBy string, emails ...string) gitserver.LandingReview {
		return gitserver.LandingReview{
			Review:       store.Review{ReviewID: id, Patchsets: []store.Patchset{{Num: 1, PushedByULID: pushedBy}}},
			AuthorEmails: emails,
		}
	}
	agreements := map[string]bool{eve + "/blob-1": true}
	gate := func(mod func(*claGate)) claGate {
		g := claGate{
			Path: "CLA.md", Blob: "blob-1", Owner: eve, OwnerHandle: "eve", TargetID: "R2",
			Reviews:     []gitserver.LandingReview{review("R1", eve, "eve@example.com"), review("R2", eve, "eve@example.com")},
			Owns:        func(email string) bool { return email == "eve@example.com" },
			Writer:      func(email string) bool { return email == "bob@example.com" },
			OwnerEmails: []string{"eve@example.com"},
			Agreed:      func(user, blob string) (bool, error) { return agreements[user+"/"+blob], nil },
		}
		if mod != nil {
			mod(&g)
		}
		return g
	}
	for _, tt := range []struct {
		name string
		mod  func(*claGate)
		want string
	}{
		{"agreed to the base branch's CLA", nil, ""},
		{"no cla key", func(g *claGate) { g.Path, g.Blob = "", "" }, ""},
		{"stale hash: the CLA changed since", func(g *claGate) { g.Blob = "blob-2" }, "cla_required"},
		{"wrong account: someone else agreed", func(g *claGate) {
			g.Owner = bob
			g.Owns = func(email string) bool { return email == "bob@example.com" }
			g.Writer = func(string) bool { return false }
			g.Reviews = []gitserver.LandingReview{review("R1", bob, "bob@example.com")}
		}, "cla_required"},
		{"an author who is neither the contributor nor a writer", func(g *claGate) {
			g.Reviews = []gitserver.LandingReview{review("R1", eve, "eve@example.com", "someone@else.com")}
		}, "cla_author_mismatch"},
		// Author emails are self-declared, and a maintainer's is public:
		// whoever authored the commits, a lane lands only once its owner
		// agreed.
		{"commits all authored as a maintainer still need the owner's agreement", func(g *claGate) {
			g.Blob = "blob-2"
			g.Reviews = []gitserver.LandingReview{review("R1", bob, "bob@example.com")}
		}, "cla_required"},
		{"a maintainer-authored lane lands once the owner agreed", func(g *claGate) {
			g.Reviews = []gitserver.LandingReview{review("R1", bob, "bob@example.com")}
		}, ""},
		{"an empty author email is a stranger", func(g *claGate) {
			g.Reviews = []gitserver.LandingReview{review("R1", eve, "", "eve@example.com")}
		}, "cla_author_mismatch"},
		{"an empty author email is a stranger even with an agreement", func(g *claGate) {
			g.Reviews = []gitserver.LandingReview{review("R1", eve, "eve@example.com", "")}
		}, "cla_author_mismatch"},
		{"a maintainer's amend over the contributor's commits still needs it", func(g *claGate) {
			g.Blob = "blob-2"
			g.Reviews = []gitserver.LandingReview{review("R1", bob, "eve@example.com", "bob@example.com")}
		}, "cla_required"},
		{"the contributor's own rebase needs it", func(g *claGate) {
			g.Blob = "blob-2"
			g.Reviews = []gitserver.LandingReview{review("R1", eve, "eve@example.com")}
		}, "cla_required"},
		{"the server's restack after a partial land needs it", func(g *claGate) {
			g.Blob = "blob-2"
			g.Reviews = []gitserver.LandingReview{review("R2", "server", "eve@example.com")}
		}, "cla_required"},
		{"the CLA file is missing from the base", func(g *claGate) { g.Blob = "" }, "cla_missing"},
		{"the CLA could not be read", func(g *claGate) { g.Blob, g.BlobErr = "", errors.New("boom") }, "cla_state"},
		{"the land plan refused an empty author email", func(g *claGate) {
			g.Reviews[0].AuthorEmailsErr = fmt.Errorf("commit abc: %w", gitserver.ErrEmptyAuthorEmail)
		}, "cla_author_mismatch"},
		{"author emails could not be read", func(g *claGate) {
			g.Reviews[0].AuthorEmailsErr = errors.New("boom")
		}, "cla_state"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if lerr := gate(tt.mod).check(); lerr != nil {
				got = lerr.Code
				if lerr.Code == "cla_required" && (lerr.Details["cla"] != "CLA.md" || lerr.Details["review_id"] == nil) {
					t.Errorf("cla_required details = %+v", lerr.Details)
				}
				// The check row on the review page reads these words.
				if lerr.Code == "cla_required" && lerr.Msg != "@eve hasn't agreed to CLA.md" {
					t.Errorf("cla_required says %q", lerr.Msg)
				}
				if lerr.Code == "cla_author_mismatch" && !strings.HasSuffix(lerr.Msg, ", which isn't the contributor's or a maintainer's") {
					t.Errorf("cla_author_mismatch says %q", lerr.Msg)
				}
				if lerr.Code == "cla_author_mismatch" {
					if accepted, _ := lerr.Details["accepted_emails"].([]string); len(accepted) != 1 || accepted[0] != "eve@example.com" {
						t.Errorf("cla_author_mismatch details = %+v; want the accepted emails", lerr.Details)
					}
				}
			}
			if got != tt.want {
				t.Fatalf("gate = %q; want %q", got, tt.want)
			}
		})
	}
}

// A noreply address counts only as the lane owner's. The owner's GitHub
// noreply and GitStack noreply are hers, and the refusal lists the one
// the server writes for her; a writer's noreply, which anyone can type,
// is a stranger's, while the writer's own account email still counts.
func TestCLAEmailsNoreplyOnlyTheOwners(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	alice.GitHubID, alice.GitHubLogin, alice.Email = 11, "alice-gh", "alice@example.com"
	eve.GitHubID, eve.GitHubLogin = 22, "eve-gh"
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice, eve}, nil)
	srv.cfg.PublicURL = "https://gitstack.example:8443"
	rec := &registry.Repo{Namespace: "alice", Name: "site", OwnerULID: alice.ULID}
	who, err := srv.claEmails(t.Context(), rec, eve.ULID)
	if err != nil {
		t.Fatal(err)
	}
	for email, owns := range map[string]bool{
		"22+eve-gh@users.noreply.github.com": true,
		"eve-gh@users.noreply.github.com":    true,
		"eve@users.noreply.gitstack.example": true,
		// Her GitStack noreply from before a domain change.
		"eve@users.noreply.old.example":        true,
		"alice@users.noreply.gitstack.example": false,
		"someone@example.com":                  false,
	} {
		if got := who.owns(email); got != owns {
			t.Errorf("owns(%q) = %v; want %v", email, got, owns)
		}
	}
	for email, writer := range map[string]bool{
		"alice@example.com":                    true,
		"11+alice-gh@users.noreply.github.com": false,
		"alice-gh@users.noreply.github.com":    false,
		"alice@users.noreply.gitstack.example": false,
	} {
		if got := who.writer(email); got != writer {
			t.Errorf("writer(%q) = %v; want %v", email, got, writer)
		}
	}
	if want := []string{"22+eve-gh@users.noreply.github.com"}; !slices.Equal(who.ownerEmails, want) {
		t.Errorf("owner's accepted emails = %v; want %v", who.ownerEmails, want)
	}
	// A spoofed writer noreply on a lane's commit refuses the land.
	g := claGate{Path: "CLA.md", Blob: "b", Owner: eve.ULID, OwnerHandle: "eve", TargetID: "R1",
		Reviews: []gitserver.LandingReview{{Review: store.Review{ReviewID: "R1"},
			AuthorEmails: []string{"11+alice-gh@users.noreply.github.com"}}},
		Owns: who.owns, Writer: who.writer, OwnerEmails: who.ownerEmails,
		Agreed: func(string, string) (bool, error) { return true, nil }}
	if lerr := g.check(); lerr == nil || lerr.Code != "cla_author_mismatch" {
		t.Fatalf("a writer's noreply on a lane commit = %+v; want cla_author_mismatch", lerr)
	}
}

// The refusal's accepted emails leave out an address the gate would refuse:
// one an OIDC provider vouched for that a GitHub-verified user holds.
func TestCLAOwnerEmailsLeaveOutAddressesTheGateRefuses(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	alice.Email = "alice@example.com"
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice, eve}, nil)
	if err := srv.users.SetOIDCEmails(t.Context(), eve.ULID, "https://sso.example", []string{"alice@example.com", "eve@sso.example"}); err != nil {
		t.Fatal(err)
	}
	rec := &registry.Repo{Namespace: "alice", Name: "site", OwnerULID: alice.ULID}
	who, err := srv.claEmails(t.Context(), rec, eve.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(who.ownerEmails, "alice@example.com") || !slices.Contains(who.ownerEmails, "eve@sso.example") {
		t.Errorf("owner's accepted emails = %v; want eve@sso.example and not alice's", who.ownerEmails)
	}
	if who.owns("alice@example.com") {
		t.Error("the gate accepts the GitHub holder's address as eve's")
	}
}

// The gate holds a GitStack noreply address to its handle alone, as the
// chart does: a provider that vouches for another user's noreply makes it
// neither the owner's nor listed. A commit email the owner chose is listed.
func TestCLAOwnerEmailsFollowTheCommitIdentity(t *testing.T) {
	t.Parallel()
	alice, eve := aliceUser(), eveUser()
	srv, _ := newServerWithUsersAndRepos(t, []users.User{alice, eve}, nil)
	srv.cfg.PublicURL = "https://gitstack.example"
	if err := srv.users.SetOIDCEmails(t.Context(), eve.ULID, "https://sso.example", []string{"alice@users.noreply.gitstack.example", "eve@sso.example"}); err != nil {
		t.Fatal(err)
	}
	rec := &registry.Repo{Namespace: "alice", Name: "site", OwnerULID: alice.ULID}
	who, err := srv.claEmails(t.Context(), rec, eve.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"eve@sso.example", "eve@users.noreply.gitstack.example"}; !slices.Equal(who.ownerEmails, want) {
		t.Errorf("owner's accepted emails = %v; want %v", who.ownerEmails, want)
	}
	if who.owns("alice@users.noreply.gitstack.example") {
		t.Error("the gate accepts alice's noreply as eve's because a provider vouched for it")
	}
	if err := srv.users.SetCommitIdentity(t.Context(), eve.ULID, "", "eve@sso.example"); err != nil {
		t.Fatal(err)
	}
	if who, err = srv.claEmails(t.Context(), rec, eve.ULID); err != nil {
		t.Fatal(err)
	}
	if want := []string{"eve@sso.example"}; !slices.Equal(who.ownerEmails, want) {
		t.Errorf("with a chosen commit email, accepted emails = %v; want %v", who.ownerEmails, want)
	}
}
