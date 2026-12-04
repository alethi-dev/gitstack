package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// RepositorySelectionAll is UserInstallation.RepositorySelection for an
// installation that covers every repository of its account; "selected" means
// the owner picked some.
const RepositorySelectionAll = "all"

// InstallationRepo is one repository of an installation the user can see,
// as GitHub's GET /user/installations/{id}/repositories lists it: what the
// import page needs to offer it and preflight it before anything is cloned.
type InstallationRepo struct {
	Owner         string
	Name          string
	RepoID        int64
	DefaultBranch string
	Visibility    registry.Visibility
	// SizeKB is GitHub's reported size in kibibytes (the "size" field), the
	// same estimate FindRepo reports. 0 means unknown.
	SizeKB   int64
	Archived bool
	Fork     bool
	// PushedAt is when GitHub last saw a push; zero when it never did.
	PushedAt time.Time
	// OwnerAvatarURL and OwnerID are the owner's GitHub avatar and id;
	// empty when unknown.
	OwnerAvatarURL string
	OwnerID        int64
	// Permissions is what the user may do in the repository.
	Permissions RepoPermissions
}

// installationReposMaxPages bounds GET /user/installations/{id}/repositories at 100
// repos a page: 2,000 repositories is past any account the import page can
// usefully show, and a pathological listing must not loop.
const installationReposMaxPages = 20

// ErrOrgSSORequired means the org enforces SAML single sign-on and the
// user's token is not authorized for it, so GitHub will not answer for the
// org until the user authorizes SSO. It is also ErrOrgMembershipUnverifiable.
var ErrOrgSSORequired = errors.New("github org requires SAML SSO authorization")

// OrgSSORequiredError is the ConfirmOrgMembership answer for an org that
// enforces SAML SSO. URL is GitHub's authorization page for it when GitHub
// named one (the X-GitHub-SSO header), else "".
type OrgSSORequiredError struct {
	Org string
	URL string
}

func (e *OrgSSORequiredError) Error() string {
	return "github org " + e.Org + " requires SAML SSO authorization"
}

// Is makes an SSO refusal both ErrOrgSSORequired and the generic
// ErrOrgMembershipUnverifiable every existing caller fails closed on.
func (e *OrgSSORequiredError) Is(target error) bool {
	return target == ErrOrgSSORequired || target == ErrOrgMembershipUnverifiable
}

// ssoRefusal recognizes GitHub's 403 for an org that enforces SAML SSO: the
// X-GitHub-SSO header ("required; url=...") or the body's mention of SAML
// enforcement. nil when the 403 is anything else.
func ssoRefusal(org string, h http.Header, body []byte) *OrgSSORequiredError {
	header := h.Get("X-GitHub-SSO")
	if header == "" && !strings.Contains(strings.ToLower(string(body)), "saml") {
		return nil
	}
	e := &OrgSSORequiredError{Org: org}
	for _, part := range strings.Split(header, ";") {
		part = strings.TrimSpace(part)
		if u, ok := strings.CutPrefix(part, "url="); ok && strings.HasPrefix(u, "https://") {
			e.URL = u
		}
	}
	return e
}

func (disabledProvider) ListInstallationRepos(context.Context, string, int64) ([]InstallationRepo, error) {
	return nil, ErrDisabled
}

func (disabledProvider) ListUserOrgs(context.Context, string) ([]UserOrg, error) {
	return nil, ErrDisabled
}

// ListInstallationRepos lists every bare repository under the local root as
// if the one local installation could reach them all: owner is the directory
// above the repo, the way repoPath lays them out. A repository whose
// permission file says "none" is left out, as GitHub leaves out one the user
// cannot see (user_access.go).
func (p *localProvider) ListInstallationRepos(ctx context.Context, userAccessToken string, installationID int64) ([]InstallationRepo, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	if installationID <= 0 {
		return nil, ErrInstallationRequired
	}
	owners, err := os.ReadDir(p.root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []InstallationRepo
	for _, o := range owners {
		if !o.IsDir() || !ValidOwner(o.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(p.root, o.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			name, ok := strings.CutSuffix(e.Name(), ".git")
			if !e.IsDir() || !ok || !ValidRepoName(name) {
				continue
			}
			path, err := p.repoPath(o.Name(), name)
			if err != nil {
				continue
			}
			perm, visible := p.localPermission(o.Name(), name)
			if !visible {
				continue
			}
			var pushed time.Time
			if st, err := os.Stat(path); err == nil {
				pushed = st.ModTime()
			}
			out = append(out, InstallationRepo{
				Owner: o.Name(), Name: name, RepoID: localRepoID(o.Name(), name),
				DefaultBranch: mirrorgit.LocalRemoteDefaultBranch(ctx, path),
				Visibility:    registry.VisibilityPrivate, SizeKB: dirSizeKB(path), PushedAt: pushed,
				OwnerID: p.localOwnerID(o.Name()), Permissions: perm,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Owner != out[j].Owner {
			return out[i].Owner < out[j].Owner
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ListUserOrgs has nothing to report locally: the fake GitHub has no org
// rosters, so every org the sandbox knows comes from an installation.
func (p *localProvider) ListUserOrgs(_ context.Context, userAccessToken string) ([]UserOrg, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	return nil, nil
}

// ListInstallationRepos reads GET /user/installations/{id}/repositories with
// the user's own token, every page up to installationReposMaxPages: only the
// repositories of the installation the user can see, each with the user's
// permissions. ErrInstallationRequired means the installation is gone,
// suspended, or not one the user can see; ErrUserAuthorizationRequired that
// GitHub refused the token.
func (p *gitHubProvider) ListInstallationRepos(ctx context.Context, userAccessToken string, installationID int64) ([]InstallationRepo, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	if installationID <= 0 {
		return nil, ErrInstallationRequired
	}
	var out []InstallationRepo
	path := "/user/installations/" + strconv.FormatInt(installationID, 10) + "/repositories?per_page=100"
	// Untagged (0): the user token spends the user's budget, not the
	// installation's, as writeToken notes for acting-user writes.
	err := p.pagedGet(ctx, 0, userAccessToken, path, installationReposMaxPages, func(body []byte) error {
		var page struct {
			Repositories []struct {
				ID            int64  `json:"id"`
				Name          string `json:"name"`
				Private       bool   `json:"private"`
				Size          int64  `json:"size"`
				Archived      bool   `json:"archived"`
				Fork          bool   `json:"fork"`
				DefaultBranch string `json:"default_branch"`
				PushedAt      string `json:"pushed_at"`
				Owner         struct {
					Login     string `json:"login"`
					ID        int64  `json:"id"`
					AvatarURL string `json:"avatar_url"`
				} `json:"owner"`
				Permissions githubPermissions `json:"permissions"`
			} `json:"repositories"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, r := range page.Repositories {
			vis := registry.VisibilityPublic
			if r.Private {
				vis = registry.VisibilityPrivate
			}
			pushed, _ := time.Parse(time.RFC3339, r.PushedAt)
			out = append(out, InstallationRepo{
				Owner: r.Owner.Login, Name: r.Name, RepoID: r.ID, DefaultBranch: r.DefaultBranch,
				Visibility: vis, SizeKB: r.Size, Archived: r.Archived, Fork: r.Fork, PushedAt: pushed,
				OwnerAvatarURL: r.Owner.AvatarURL, OwnerID: r.Owner.ID,
				Permissions: r.Permissions.permissions(),
			})
		}
		return nil
	})
	var se *statusError
	switch {
	case errors.As(err, &se) && se.Status == http.StatusUnauthorized:
		return nil, ErrUserAuthorizationRequired
	case errors.As(err, &se) && (se.Status == http.StatusNotFound || se.Status == http.StatusForbidden):
		return nil, fmt.Errorf("list installation %d repositories: %w", installationID, ErrInstallationRequired)
	case err != nil:
		return nil, fmt.Errorf("list installation %d repositories: %w", installationID, err)
	}
	return out, nil
}

// ListUserOrgs reads GET /user/memberships/orgs?state=active with the user's
// own token: the orgs GitHub confirms the user is an active member of. What
// it can see depends on the app's permissions, so callers treat it as a hint
// (orgs the app may not be installed on yet), never as proof of membership.
func (p *gitHubProvider) ListUserOrgs(ctx context.Context, userAccessToken string) ([]UserOrg, error) {
	if userAccessToken == "" {
		return nil, ErrUserAuthorizationRequired
	}
	var out []UserOrg
	path := "/user/memberships/orgs?state=active&per_page=100"
	for page := 0; page < 10 && path != ""; page++ {
		req, err := p.tokenRequest(ctx, userAccessToken, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		resp, err := p.do(req)
		if err != nil {
			return nil, err
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		next := nextLinkPath(resp.Header.Get("Link"))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, ErrUserAuthorizationRequired
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("list user org memberships: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var parsed []struct {
			State        string `json:"state"`
			Organization struct {
				Login     string `json:"login"`
				ID        int64  `json:"id"`
				AvatarURL string `json:"avatar_url"`
			} `json:"organization"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		for _, m := range parsed {
			if m.State == "active" && m.Organization.Login != "" {
				out = append(out, UserOrg{Login: m.Organization.Login, ID: m.Organization.ID, AvatarURL: m.Organization.AvatarURL})
			}
		}
		path = next
	}
	return out, nil
}
