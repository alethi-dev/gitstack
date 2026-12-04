package server_test

import (
	"context"
	"io"
	"net/url"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// fakeVouch is a RepoVouch over an in-memory list.
type fakeVouch struct {
	enabled bool
	entries []views.RepoSettingsVouchEntry
	reviews []views.RepoSettingsVouchReview
	acts    []string
	on      []string
}

func (f *fakeVouch) Settings(context.Context, *registry.Repo) (*views.RepoSettingsVouch, error) {
	return &views.RepoSettingsVouch{Enabled: f.enabled, Require: []string{"lanes"}, File: ".github/VOUCHED.td", Entries: f.entries, Reviews: f.reviews,
		Skipped: []views.RepoSettingsVouchSkipped{{Repo: "acme/gone", Reason: "no public repository by that name on this server"}}}, nil
}

func (f *fakeVouch) Candidates(context.Context, *registry.Repo) ([]views.RepoSettingsVouchCandidate, error) {
	return []views.RepoSettingsVouchCandidate{{Handle: "eve", OpenStacks: 2}}, nil
}

func (f *fakeVouch) Standing(context.Context, *registry.Repo, *users.User) (uiserver.VouchStanding, error) {
	return uiserver.VouchStanding{Status: "unvouched"}, nil
}

func (f *fakeVouch) Act(_ context.Context, _ *registry.Repo, actor *users.User, user, action, reason string, automerge bool) (string, error) {
	if user == "taken" {
		return "", &uiserver.VouchRefusal{Message: "@taken is already vouched."}
	}
	f.acts = append(f.acts, strings.Join([]string{actor.Handle, user, action, reason, map[bool]string{true: "automerge", false: "manual"}[automerge]}, " "))
	return "R42", nil
}

func (f *fakeVouch) TurnOn(_ context.Context, _ *registry.Repo, _ *users.User, require []string, request string, seed []string) (string, error) {
	f.on = append(f.on, strings.Join(require, ",")+"|"+request+"|"+strings.Join(seed, ","))
	return "R43", nil
}

// The Vouch section turns the gate on with the contributors at work
// checked, then lists the trust list with Remove on each entry, and opens
// a review for each vouch or denounce, refusals worded in the section.
func TestRepoSettings_Vouch(t *testing.T) {
	t.Parallel()
	fv := &fakeVouch{}
	f := newRepoSettingsFixtureWithOptions(t, func(o *uiserver.Options) { o.Vouch = fv })
	page := func() string {
		t.Helper()
		resp := f.get(t, "rowan", "/rowan/widgets/settings")
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return string(body)
	}
	body := page()
	for _, want := range []string{`data-settings-section="vouch"`, `data-vouch-on-form`, `data-vouch-candidate="eve"`, `data-vouch-skipped="acme/gone"`} {
		if !strings.Contains(body, want) {
			t.Errorf("gate off: page lacks %s", want)
		}
	}
	if !strings.Contains(body, "2 open lane stacks") {
		t.Error("gate off: the candidate's open lane stacks are not counted")
	}
	target := f.post(t, "rowan", "/rowan/widgets/settings/vouch/on", url.Values{"require": {"lanes", "issues"}, "request": {"#1"}, "seed": {"eve"}})
	if len(fv.on) != 1 || fv.on[0] != "lanes,issues|#1|eve" || !strings.Contains(target, "opened=R43") || !strings.HasSuffix(target, "#vouch") {
		t.Fatalf("turn on: %v, redirect %q", fv.on, target)
	}
	// Proposed: the section shows the review turning it on, not the switch
	// again with its boxes rechecked.
	fv.reviews = []views.RepoSettingsVouchReview{{ID: "R43", URL: "/rowan/widgets/reviews/R43", Title: "Require a vouch for lane stacks", Author: "rowan", TurnsOn: true, Require: []string{"lanes"}, Vouches: []string{"@eve"}}}
	body = page()
	if !strings.Contains(body, `data-vouch-turning-on="R43"`) || !strings.Contains(body, "vouching @eve") || strings.Contains(body, `data-vouch-on-form`) {
		t.Error("gate proposed: want the pending review in place of the switch")
	}
	fv.reviews = nil

	fv.enabled = true
	fv.entries = []views.RepoSettingsVouchEntry{{Entry: "github:eve-gh", Status: "vouched", Handle: "eve"}, {Entry: "github:spammer", Status: "denounced", Details: "spam"},
		{Entry: "gitstack:fern", Status: "denounced", Handle: "fern", Source: "acme/shared-trust", SourceURL: "/acme/shared-trust"}}
	body = page()
	for _, want := range []string{`data-vouch-form`, `data-vouch-entry="github:eve-gh"`, `data-vouch-remove="github:spammer"`, `data-vouch-source-link="acme/shared-trust"`, "@eve", "acme/gone</span> skipped"} {
		if !strings.Contains(body, want) {
			t.Errorf("gate on: page lacks %s", want)
		}
	}
	if strings.Contains(body, `data-vouch-remove="gitstack:fern"`) {
		t.Error("gate on: an imported denounce offers Remove")
	}
	if strings.Contains(body, `data-vouch-on-form`) {
		t.Error("gate on: the switch-on form is still shown")
	}
	target = f.post(t, "rowan", "/rowan/widgets/settings/vouch", url.Values{"user": {"@drew"}, "action": {"denounce"}, "reason": {"spam"}})
	if len(fv.acts) != 1 || fv.acts[0] != "rowan @drew denounce spam automerge" || !strings.Contains(target, "opened=R42") {
		t.Fatalf("denounce: %v, redirect %q", fv.acts, target)
	}
	// The section links the review it opened, though automerge may have
	// landed it out of the open reviews already.
	opened := f.get(t, "rowan", target)
	b, _ := io.ReadAll(opened.Body)
	opened.Body.Close()
	if !strings.Contains(string(b), `data-vouch-opened="R42"`) || !strings.Contains(string(b), `href="/rowan/widgets/reviews/R42"`) {
		t.Error("after a denounce: the section does not link the review it opened")
	}
	target = f.post(t, "rowan", "/rowan/widgets/settings/vouch", url.Values{"user": {"taken"}, "action": {"vouch"}, "automerge": {"1"}})
	if !strings.Contains(target, "vouch_err=") {
		t.Fatalf("refused vouch redirects to %q", target)
	}
	resp := f.get(t, "rowan", target)
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); !strings.Contains(string(b), "@taken is already vouched.") {
		t.Error("the refusal is not shown in the section")
	}

	// Someone who cannot manage access cannot change it here.
	resp = f.get(t, "remy", "/rowan/widgets/settings")
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("read collaborator settings = %d; want 404", resp.StatusCode)
	}
}
