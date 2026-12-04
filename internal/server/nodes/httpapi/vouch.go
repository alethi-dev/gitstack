package httpapinode

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// uiVouch adapts the JSON API's vouch gate to the review page's vouch strip
// and the repo settings page's Vouch section (uiserver.RepoVouch).
type uiVouch struct{ srv *httpapi.Server }

func (v uiVouch) Settings(ctx context.Context, rec *registry.Repo) (*views.RepoSettingsVouch, error) {
	st, err := v.srv.VouchState(ctx, rec)
	switch {
	case errors.Is(err, vouch.ErrTooLarge):
		return nil, &uiserver.VouchRefusal{Message: "The trust list is over 1 MiB, so it is treated as unreadable"}
	case err != nil:
		return nil, err
	}
	out := &views.RepoSettingsVouch{Enabled: st.Enabled, Require: st.Require, File: st.File, Request: st.Request, RequestURL: st.RequestURL, Invalid: st.Invalid}
	if st.Exists {
		out.FileURL = "/" + rec.Namespace + "/" + rec.Name + "/blob/" + rec.BaseBranch() + "/" + st.File
	}
	for _, e := range st.Entries {
		row := views.RepoSettingsVouchEntry{Entry: e.Entry, Status: e.Status, Details: e.Details, Handle: e.Handle, AvatarURL: e.AvatarURL, Source: e.Source}
		if e.Source != "" {
			row.SourceURL = "/" + e.Source
		}
		out.Entries = append(out.Entries, row)
	}
	for _, imp := range st.Imports {
		if imp.Skipped != "" {
			out.Skipped = append(out.Skipped, views.RepoSettingsVouchSkipped{Repo: imp.Repo, Reason: imp.Skipped})
		} else {
			out.Imported++
		}
	}
	for _, rv := range st.Reviews {
		out.Reviews = append(out.Reviews, views.RepoSettingsVouchReview{ID: rv.ReviewID, URL: rv.URL, Title: rv.Title, Author: rv.Author,
			TurnsOn: rv.TurnsOn, Require: rv.Require, Vouches: rv.Vouches})
	}
	return out, nil
}

func (v uiVouch) Candidates(ctx context.Context, rec *registry.Repo) ([]views.RepoSettingsVouchCandidate, error) {
	cs, err := v.srv.VouchCandidates(ctx, rec)
	if err != nil {
		return nil, err
	}
	out := make([]views.RepoSettingsVouchCandidate, 0, len(cs))
	for _, c := range cs {
		out = append(out, views.RepoSettingsVouchCandidate{Handle: c.User.Handle, AvatarURL: c.User.GitHubAvatarURL, OpenStacks: c.OpenStacks})
	}
	return out, nil
}

func (v uiVouch) Standing(ctx context.Context, rec *registry.Repo, u *users.User) (uiserver.VouchStanding, error) {
	st, err := v.srv.VouchStandingOf(ctx, rec, u.Handle)
	if err != nil || !st.Enabled {
		return uiserver.VouchStanding{}, err
	}
	out := uiserver.VouchStanding{Status: st.Status, Details: st.Details, Source: st.Source, File: st.File, FileExists: st.FileExists,
		Pending: st.Pending, RequireLanes: slices.Contains(st.Require, reviewpolicy.VouchLanes), Request: st.Request, RequestURL: st.RequestURL}
	if out.Status == "unknown" {
		out.Status = "unvouched"
	}
	return out, nil
}

func (v uiVouch) Act(ctx context.Context, rec *registry.Repo, actor *users.User, user, action, reason string, automerge bool) (string, error) {
	res, err := v.srv.VouchAct(ctx, rec, actor, httpapi.VouchRequest{User: user, Action: action, Reason: reason, Automerge: &automerge})
	if msg, ok := httpapi.VouchRefusalMessage(err); ok {
		return "", &uiserver.VouchRefusal{Message: sentence(msg)}
	}
	return res.ReviewID, err
}

func (v uiVouch) TurnOn(ctx context.Context, rec *registry.Repo, actor *users.User, require []string, request string, seed []string) (string, error) {
	res, err := v.srv.VouchOn(ctx, rec, actor, require, request, seed)
	switch {
	case errors.Is(err, proposal.ErrVouchOn):
		if res.ReviewID != "" {
			return "", &uiserver.VouchRefusal{Message: "Vouch is already turning on in " + res.ReviewID + "."}
		}
		return "", &uiserver.VouchRefusal{Message: "Vouch is already on."}
	case errors.Is(err, proposal.ErrPolicyInvalid):
		return "", &uiserver.VouchRefusal{Message: ".gitstack/policy.toml is invalid. Fix it first."}
	case errors.Is(err, proposal.ErrBadVouchEdit):
		return "", &uiserver.VouchRefusal{Message: "Where to ask must be an issue like I1 or #1, or an https URL."}
	case errors.Is(err, proposal.ErrNoBaseCommit):
		return "", &uiserver.VouchRefusal{Message: "The repository has no commits yet."}
	}
	return res.ReviewID, err
}

// sentence capitalizes msg and ends it with a period.
func sentence(msg string) string {
	if msg == "" {
		return msg
	}
	msg = strings.ToUpper(msg[:1]) + msg[1:]
	if !strings.HasSuffix(msg, ".") {
		msg += "."
	}
	return msg
}
