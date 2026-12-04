package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// The trial warning shows the namespace owner when the trial is ending,
// and no one else.
func TestTrialWarningBanner(t *testing.T) {
	t.Parallel()
	ends := time.Now().Add(3*24*time.Hour + time.Hour)
	s := &Server{opts: Options{TrialEnding: func(context.Context, *registry.Repo) (time.Time, bool) { return ends, true }}}
	rec := &registry.Repo{Namespace: "acme", Name: "web", Visibility: registry.VisibilityPrivate}
	owner := &users.User{Handle: "acme"}
	d := s.trialWarning(context.Background(), owner, rec)
	if d == nil || !strings.HasPrefix(d.Sentence, "The trial of private repos in acme ends on ") || d.BuyURL != "/buy?ns=acme&reason=private_trial" {
		t.Fatalf("warning = %+v; want the acme trial warning", d)
	}
	if d := s.trialWarning(context.Background(), &users.User{Handle: "bob"}, rec); d != nil {
		t.Errorf("warning for a viewer who can't act = %+v; want none", d)
	}
	s.opts.TrialEnding = func(context.Context, *registry.Repo) (time.Time, bool) { return time.Time{}, false }
	if d := s.trialWarning(context.Background(), owner, rec); d != nil {
		t.Errorf("warning outside the window = %+v; want none", d)
	}
}

func TestImportBlockedReasonTrialEnded(t *testing.T) {
	t.Parallel()
	chip, why := importBlockedReason(GitHubImportAccount{Namespace: "acme"}, GitHubImportRepo{Blocked: ImportRepoTrialEnded})
	if chip.Label != "Trial ended" || why != "The trial of private repos in acme has ended. Buy a plan to import private repos." {
		t.Errorf("reason = %+v, %q", chip, why)
	}
}

// An org that isn't on GitStack yet tells a plain member of it on GitHub
// that an admin creates it and adds them.
func TestImportAccountRowNeedsOrgAdmin(t *testing.T) {
	t.Parallel()
	row := importAccountRow(GitHubImportAccount{Login: "contoso", Org: true, State: ImportAccountNeedsOrgAdmin})
	if row.Status.Label != "Admins only" || row.DescMono != "contoso" {
		t.Errorf("row = %+v", row)
	}
	if want := " isn't on GitStack yet. An admin of the organization on GitHub creates it here and adds you, then you can import its repositories."; row.DescAfter != want {
		t.Errorf("DescAfter = %q, want %q", row.DescAfter, want)
	}
}

// A repository the viewer can see but does not administer on GitHub says
// why it can't be picked, and why it was left out if it was sent anyway.
func TestImportBlockedReasonNotAdmin(t *testing.T) {
	t.Parallel()
	chip, why := importBlockedReason(GitHubImportAccount{Namespace: "acme"}, GitHubImportRepo{Owner: "acme", Name: "docs", Blocked: ImportRepoNotAdmin})
	if chip.Label != "Admins only" || why != "You need admin access to acme/docs on GitHub to import it." {
		t.Errorf("reason = %+v, %q", chip, why)
	}
	if got := importLeftReason(string(ImportRepoNotAdmin)); got != "you are not an admin of it on GitHub" {
		t.Errorf("left-out reason = %q", got)
	}
}
