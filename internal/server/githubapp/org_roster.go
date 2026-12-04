package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// orgRosterMaxPages bounds each member list's walk: 100 pages of 100 is
// 10,000 members. A list longer than that is an error, never a partial
// roster.
const orgRosterMaxPages = 100

// OrgInstallation is the app's own view of one of its installations
// (GET /app/installations/{id}, with the app JWT): the account it is on, by
// GitHub id and current login, and whether it is suspended. An
// installation id never moves to another account, so it follows an org
// through a rename.
type OrgInstallation struct {
	AccountID int64
	Login     string
	Suspended bool
}

// OrgRoster is a GitHub org's member lists as its installation reads them,
// each a set of GitHub user ids: Admins (role=admin), Members (role=all,
// admins included) and Public (the members who show their membership).
// Admins and Public are each the union of a read before and a read after
// the one Members read, so a membership change or a page shift during the
// read can only add someone to a list that keeps them, never take them
// out of it.
type OrgRoster struct {
	Admins, Members, Public map[int64]bool
}

// OrgInstallation reads GET /app/installations/{id} with the app JWT. A 404
// is ErrInstallationRequired; a set suspended_at is Suspended.
func (p *gitHubProvider) OrgInstallation(ctx context.Context, installationID int64) (OrgInstallation, error) {
	req, err := p.appRequest(ctx, http.MethodGet, fmt.Sprintf("/app/installations/%d", installationID), nil)
	if err != nil {
		return OrgInstallation{}, err
	}
	resp, err := p.do(req)
	if err != nil {
		return OrgInstallation{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusNotFound {
		return OrgInstallation{}, ErrInstallationRequired
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return OrgInstallation{}, fmt.Errorf("installation %d: status %d: %s", installationID, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		Account struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"account"`
		SuspendedAt *string `json:"suspended_at"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return OrgInstallation{}, err
	}
	return OrgInstallation{
		AccountID: out.Account.ID, Login: out.Account.Login,
		Suspended: out.SuspendedAt != nil && *out.SuspendedAt != "",
	}, nil
}

// OrgRoster mints the installation's token (which fails for an
// installation the app lost or that is suspended) and reads every page of
// five lists in order: /orgs/{login}/members?role=admin,
// /orgs/{login}/public_members, /orgs/{login}/members?role=all,
// /orgs/{login}/public_members and /orgs/{login}/members?role=admin.
// Admins and Public are the union of their two reads and Members is the
// one role=all read, so the lists that keep someone are read on both sides
// of the list that removes them. Any failed read fails the whole roster.
func (p *gitHubProvider) OrgRoster(ctx context.Context, installationID int64, login string) (OrgRoster, error) {
	if !ValidOwner(login) {
		return OrgRoster{}, fmt.Errorf("org roster: invalid org login %q", login)
	}
	token, err := p.installationToken(ctx, installationID)
	if err != nil {
		return OrgRoster{}, err
	}
	base := "/orgs/" + url.PathEscape(login)
	r := OrgRoster{Admins: map[int64]bool{}, Members: map[int64]bool{}, Public: map[int64]bool{}}
	admins := base + "/members?role=admin&per_page=100"
	public := base + "/public_members?per_page=100"
	for _, l := range []struct {
		path string
		into map[int64]bool
	}{
		{admins, r.Admins},
		{public, r.Public},
		{base + "/members?role=all&per_page=100", r.Members},
		{public, r.Public},
		{admins, r.Admins},
	} {
		err := p.pagedGetAll(ctx, installationID, token, l.path, orgRosterMaxPages, func(body []byte) error {
			var page []struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(body, &page); err != nil {
				return err
			}
			for _, m := range page {
				if m.ID != 0 {
					l.into[m.ID] = true
				}
			}
			return nil
		})
		if err != nil {
			return OrgRoster{}, fmt.Errorf("org roster %s: %w", login, err)
		}
	}
	return r, nil
}

// OrgInstallation has no installation to read in local mode, so nothing is
// ever removed on GitHub's word there.
func (p *localProvider) OrgInstallation(context.Context, int64) (OrgInstallation, error) {
	return OrgInstallation{}, ErrInstallationRequired
}

// OrgRoster has no roster to read in local mode.
func (p *localProvider) OrgRoster(context.Context, int64, string) (OrgRoster, error) {
	return OrgRoster{}, ErrInstallationRequired
}

func (disabledProvider) OrgInstallation(context.Context, int64) (OrgInstallation, error) {
	return OrgInstallation{}, ErrDisabled
}

func (disabledProvider) OrgRoster(context.Context, int64, string) (OrgRoster, error) {
	return OrgRoster{}, ErrDisabled
}

func (s *Swap) OrgInstallation(ctx context.Context, installationID int64) (OrgInstallation, error) {
	return s.Current().OrgInstallation(ctx, installationID)
}

func (s *Swap) OrgRoster(ctx context.Context, installationID int64, login string) (OrgRoster, error) {
	return s.Current().OrgRoster(ctx, installationID, login)
}
