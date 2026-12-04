package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// GitHub's org membership roles (GET /user/memberships/orgs/{org}).
const (
	OrgRoleAdmin  = "admin"
	OrgRoleMember = "member"
)

// OrgMembership is GitHub's answer for the user's active membership of an
// org, read with the user's own token.
type OrgMembership struct {
	// Role is OrgRoleAdmin or OrgRoleMember.
	Role string
	// OrgID is the org's GitHub id; 0 when the provider has none (local
	// mode without a recorded id).
	OrgID int64
}

// Admin reports whether the user is an owner of the org on GitHub (GitHub
// calls the role "admin").
func (m OrgMembership) Admin() bool { return m.Role == OrgRoleAdmin }

// RepoPermissions is what GitHub says a user may do in a repository: the
// permissions object of a repository read with the user's own token.
type RepoPermissions struct {
	Admin bool
	Push  bool
	Pull  bool
}

// UserRepo is a repository as the user's own token sees it.
type UserRepo struct {
	Owner string
	// OwnerID is the owning account's GitHub id; 0 when the provider has
	// none (local mode without a recorded id).
	OwnerID     int64
	Name        string
	RepoID      int64
	Permissions RepoPermissions
}

func (disabledProvider) UserRepo(context.Context, string, string, string) (UserRepo, error) {
	return UserRepo{}, ErrDisabled
}

// UserRepo reads GET /repos/{owner}/{repo} with the user's own token. A
// user-to-server token reaches only repositories the app is installed on,
// so a 404 means any of: no such repository, the user cannot see it, or
// the app is not installed on it. All three are ErrRepoNotFound, and so is
// a 403 that is not an SSO refusal, so the caller can answer them the same.
// An org that enforces SAML SSO the user has not authorized answers with an
// *OrgSSORequiredError. A repository without a permissions object is read
// as no permissions at all.
func (p *gitHubProvider) UserRepo(ctx context.Context, userAccessToken, owner, name string) (UserRepo, error) {
	if userAccessToken == "" {
		return UserRepo{}, ErrUserAuthorizationRequired
	}
	if err := ValidateRepoRef(owner, name); err != nil {
		return UserRepo{}, err
	}
	req, err := p.tokenRequest(ctx, userAccessToken, http.MethodGet, "/repos/"+url.PathEscape(owner)+"/"+url.PathEscape(name), nil)
	if err != nil {
		return UserRepo{}, err
	}
	resp, err := p.do(req)
	if err != nil {
		return UserRepo{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return UserRepo{}, ErrUserAuthorizationRequired
	case resp.StatusCode == http.StatusNotFound:
		return UserRepo{}, ErrRepoNotFound
	case resp.StatusCode == http.StatusForbidden:
		if sso := ssoRefusal(owner, resp.Header, body); sso != nil {
			return UserRepo{}, sso
		}
		return UserRepo{}, ErrRepoNotFound
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return UserRepo{}, fmt.Errorf("repo lookup as user: status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Owner struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"owner"`
		Permissions githubPermissions `json:"permissions"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return UserRepo{}, err
	}
	if out.ID == 0 || out.Owner.Login == "" {
		return UserRepo{}, fmt.Errorf("repo lookup as user: no id or owner in the answer")
	}
	return UserRepo{
		Owner: out.Owner.Login, OwnerID: out.Owner.ID, Name: out.Name, RepoID: out.ID,
		Permissions: out.Permissions.permissions(),
	}, nil
}

// githubPermissions is the permissions object GitHub puts on a repository
// read with a user's token.
type githubPermissions struct {
	Admin bool `json:"admin"`
	Push  bool `json:"push"`
	Pull  bool `json:"pull"`
}

func (g githubPermissions) permissions() RepoPermissions {
	return RepoPermissions(g)
}

// The local provider's stand-in for GitHub's per-user answers, beside the
// bare repos under its root. Every user shares local mode's one token, so
// these files set the answer for everyone:
//
//   - <owner>/<repo>.permission holds "admin", "write", "read" or "none"
//     (none: the repository is hidden from the user); absent is "admin".
//   - <owner>/.org-role holds "admin", "member" or "none" (none: not a
//     member); absent is "admin".
//   - <owner>/.github-id holds the account's numeric GitHub id; absent is 0,
//     no id.

// localPermission reads owner/name's permission file. ok is false for
// "none".
func (p *localProvider) localPermission(owner, name string) (perm RepoPermissions, ok bool) {
	b, err := os.ReadFile(filepath.Join(p.root, owner, name+".permission"))
	if err != nil {
		return RepoPermissions{Admin: true, Push: true, Pull: true}, true
	}
	switch strings.TrimSpace(string(b)) {
	case "none":
		return RepoPermissions{}, false
	case "read":
		return RepoPermissions{Pull: true}, true
	case "write":
		return RepoPermissions{Push: true, Pull: true}, true
	default:
		return RepoPermissions{Admin: true, Push: true, Pull: true}, true
	}
}

// localOrgRole reads owner's org role file: OrgRoleAdmin, OrgRoleMember,
// or "" for not a member.
func (p *localProvider) localOrgRole(owner string) string {
	b, err := os.ReadFile(filepath.Join(p.root, owner, ".org-role"))
	if err != nil {
		return OrgRoleAdmin
	}
	switch strings.TrimSpace(string(b)) {
	case "none":
		return ""
	case OrgRoleMember:
		return OrgRoleMember
	default:
		return OrgRoleAdmin
	}
}

// localOwnerID reads owner's GitHub id file; 0 when there is none.
func (p *localProvider) localOwnerID(owner string) int64 {
	if !ValidOwner(owner) {
		return 0
	}
	b, err := os.ReadFile(filepath.Join(p.root, owner, ".github-id"))
	if err != nil {
		return 0
	}
	id, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil || id < 0 {
		return 0
	}
	return id
}

// UserRepo answers from the bare repo under the root and its permission
// file: a missing repository, or one whose permission is "none", is
// ErrRepoNotFound.
func (p *localProvider) UserRepo(_ context.Context, userAccessToken, owner, name string) (UserRepo, error) {
	if userAccessToken == "" {
		return UserRepo{}, ErrUserAuthorizationRequired
	}
	path, err := p.repoPath(owner, name)
	if err != nil {
		return UserRepo{}, err
	}
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return UserRepo{}, ErrRepoNotFound
		}
		return UserRepo{}, err
	}
	perm, ok := p.localPermission(owner, name)
	if !ok {
		return UserRepo{}, ErrRepoNotFound
	}
	return UserRepo{
		Owner: owner, OwnerID: p.localOwnerID(owner), Name: name,
		RepoID: localRepoID(owner, name), Permissions: perm,
	}, nil
}
