// Package adminclient is gsadmin's HTTP client for the server's
// /api/v1/admin/* endpoints. It mirrors internal/gs/reviewclient (Bearer
// auth, shared gshttp transport, typed API errors) and decodes into the
// adminstate types the render code reads.
package adminclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Client talks to one environment's server.
type Client struct {
	Server string
	Token  string
}

// New returns a client for the given server URL and admin device token.
func New(server, token string) *Client { return &Client{Server: server, Token: token} }

// APIError is a non-2xx response from the server, carrying the error envelope's
// code so callers can branch (e.g. on repo_not_found).
type APIError struct {
	Status  int
	Code    string
	Message string
	Body    string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("server returned %d (%s): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("server returned %d: %s", e.Status, e.Body)
}

// IsErrorCode reports whether err is an APIError with the given code.
func IsErrorCode(err error, code string) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Code == code
}

// get performs a read-only GET against /api/v1+path and decodes into out.
func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// do issues an authenticated request to /api/v1+path, marshaling body (if any)
// as JSON and decoding the response into out (if any). Used by both the read
// helpers and the write verbs.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Server+"/api/v1"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return gshttp.WrapConnErr(err, c.Server, method+" "+path)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 400 {
		apiErr := &APIError{Status: res.StatusCode, Body: string(raw)}
		var envelope struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &envelope) == nil {
			apiErr.Code = envelope.Error.Code
			apiErr.Message = envelope.Error.Message
		}
		return apiErr
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// StatusResponse is the server's /admin/status payload: the db/disk core plus
// the process's version and uptime.
type StatusResponse struct {
	adminstate.StatusReport
	Version       string `json:"version"`
	UptimeSeconds int64  `json:"uptime_seconds"`
}

func (c *Client) Status(ctx context.Context) (*StatusResponse, error) {
	var out StatusResponse
	if err := c.get(ctx, "/admin/status", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Repos(ctx context.Context) ([]adminstate.RepoSummary, error) {
	var out struct {
		Repos []adminstate.RepoSummary `json:"repos"`
	}
	if err := c.get(ctx, "/admin/repos", &out); err != nil {
		return nil, err
	}
	return out.Repos, nil
}

func (c *Client) Repo(ctx context.Context, ns, name string) (*adminstate.RepoReport, error) {
	var out adminstate.RepoReport
	if err := c.get(ctx, "/admin/repos/"+ns+"/"+name, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Users(ctx context.Context) ([]adminstate.UserSummary, error) {
	var out struct {
		Users []adminstate.UserSummary `json:"users"`
	}
	if err := c.get(ctx, "/admin/users", &out); err != nil {
		return nil, err
	}
	return out.Users, nil
}

func (c *Client) User(ctx context.Context, handle string) (*adminstate.UserReport, error) {
	var out adminstate.UserReport
	if err := c.get(ctx, "/admin/users/"+handle, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FeedbackUser is a resolved user reference in admin feedback payloads.
type FeedbackUser struct {
	ULID        string `json:"ulid"`
	Handle      string `json:"handle,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Email       string `json:"email,omitempty"`
}

// FeedbackItem is one feature request or bug report as exposed to admins.
type FeedbackItem struct {
	ID            string        `json:"id"`
	Kind          string        `json:"kind"`
	Title         string        `json:"title"`
	Details       string        `json:"details,omitempty"`
	CreatedAt     string        `json:"created_at"`
	Page          string        `json:"page,omitempty"`
	Author        *FeedbackUser `json:"author"`
	Response      string        `json:"response,omitempty"`
	RespondedAt   string        `json:"responded_at,omitempty"`
	Responder     *FeedbackUser `json:"responder,omitempty"`
	Status        string        `json:"status"`
	Visibility    string        `json:"visibility"`
	ArchivedAt    string        `json:"archived_at,omitempty"`
	VoteCount     int           `json:"vote_count"`
	HasScreenshot bool          `json:"has_screenshot"`
	ScreenshotURL string        `json:"screenshot_url,omitempty"`
}

type FeedbackDetail struct {
	FeedbackItem
	Voters []FeedbackUser `json:"voters"`
}

type FeedbackFilter struct {
	Kind   string
	Limit  int
	Offset int
	// Archived selects the archived (soft-deleted) set instead of the
	// default active items.
	Archived bool
}

type FeedbackListResponse struct {
	Total      int            `json:"total"`
	Limit      int            `json:"limit"`
	Offset     int            `json:"offset"`
	NextOffset *int           `json:"next_offset,omitempty"`
	Items      []FeedbackItem `json:"items"`
}

func (c *Client) Feedback(ctx context.Context, f FeedbackFilter) (*FeedbackListResponse, error) {
	q := url.Values{}
	if f.Kind != "" {
		q.Set("kind", f.Kind)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.Offset > 0 {
		q.Set("offset", strconv.Itoa(f.Offset))
	}
	if f.Archived {
		q.Set("archived", "1")
	}
	path := "/admin/feedback"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out FeedbackListResponse
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) FeedbackItem(ctx context.Context, id string) (*FeedbackDetail, error) {
	var out FeedbackDetail
	if err := c.get(ctx, "/admin/feedback/"+url.PathEscape(id), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// --- write verbs ---

func (c *Client) RespondFeedback(ctx context.Context, id, response string) (*FeedbackItem, error) {
	var out FeedbackItem
	if err := c.do(ctx, http.MethodPatch, "/admin/feedback/"+url.PathEscape(id), map[string]any{"response": response}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) DeleteFeedback(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/admin/feedback/"+url.PathEscape(id), nil, nil)
}

// SetFeedbackStatus flips an item's open/resolved lifecycle status and returns
// the updated item.
func (c *Client) SetFeedbackStatus(ctx context.Context, id, status string) (*FeedbackItem, error) {
	var out FeedbackItem
	if err := c.do(ctx, http.MethodPatch, "/admin/feedback/"+url.PathEscape(id), map[string]any{"status": status}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ArchiveFeedback soft-deletes an item (recoverable via RestoreFeedback).
func (c *Client) ArchiveFeedback(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPatch, "/admin/feedback/"+url.PathEscape(id), map[string]any{"archived": true}, nil)
}

// RestoreFeedback returns a previously archived item to the active set.
func (c *Client) RestoreFeedback(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPatch, "/admin/feedback/"+url.PathEscape(id), map[string]any{"archived": false}, nil)
}

// PatchUser sets is_admin, disabled, and/or invite_quota on a user. Nil
// fields are unchanged.
func (c *Client) PatchUser(ctx context.Context, handle string, isAdmin, disabled *bool, inviteQuota *int) error {
	body := map[string]any{}
	if isAdmin != nil {
		body["is_admin"] = *isAdmin
	}
	if disabled != nil {
		body["disabled"] = *disabled
	}
	if inviteQuota != nil {
		body["invite_quota"] = *inviteQuota
	}
	return c.do(ctx, http.MethodPatch, "/admin/users/"+handle, body, nil)
}

// UserInviteRow is one invite in a UserInvitesResponse.
type UserInviteRow struct {
	ULID             string `json:"ulid"`
	Email            string `json:"email"`
	Status           string `json:"status"`
	CreatedAt        string `json:"created_at"`
	ExpiresAt        string `json:"expires_at"`
	RedeemedAt       string `json:"redeemed_at,omitempty"`
	RedeemedBy       string `json:"redeemed_by,omitempty"`
	RedeemedByHandle string `json:"redeemed_by_handle,omitempty"`
}

// UserInvitesResponse is GET /admin/users/{handle}/invites: quota summary,
// impact stats, and every invite the user has issued. Sent/Accepted are the
// direct numbers; TransitiveAccepted counts every account in the user's
// invite subtree at any depth.
type UserInvitesResponse struct {
	Handle             string          `json:"handle"`
	InviteQuota        int             `json:"invite_quota"`
	Remaining          int             `json:"remaining"`
	Unlimited          bool            `json:"unlimited"`
	Sent               int             `json:"sent"`
	Accepted           int             `json:"accepted"`
	TransitiveAccepted int             `json:"transitive_accepted"`
	Invites            []UserInviteRow `json:"invites"`
}

// UserInvites lists a user's invites (issued/accepted/remaining) for
// support conversations.
func (c *Client) UserInvites(ctx context.Context, handle string) (*UserInvitesResponse, error) {
	var out UserInvitesResponse
	if err := c.get(ctx, "/admin/users/"+url.PathEscape(handle)+"/invites", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// InviteTreeNode is one account in the invite-forest dump; Invited holds
// the accounts this user's accepted invites admitted, recursively.
type InviteTreeNode struct {
	ULID      string            `json:"ulid"`
	Handle    string            `json:"handle"`
	CreatedAt string            `json:"created_at,omitempty"`
	Invited   []*InviteTreeNode `json:"invited,omitempty"`
}

// InvitesTreeResponse is GET /admin/invites/tree: the whole invite forest
// (roots are inviters who were not themselves invited, or whose inviter has
// since been deleted) plus the total number of invite-admitted accounts.
type InvitesTreeResponse struct {
	TotalInvited int               `json:"total_invited"`
	Roots        []*InviteTreeNode `json:"roots"`
}

// InvitesTree dumps the invite forest for launch-growth analysis.
func (c *Client) InvitesTree(ctx context.Context) (*InvitesTreeResponse, error) {
	var out InvitesTreeResponse
	if err := c.get(ctx, "/admin/invites/tree", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// LogoutUser revokes a user's sessions and device tokens.
func (c *Client) LogoutUser(ctx context.Context, handle string) error {
	return c.do(ctx, http.MethodPost, "/admin/users/"+handle+"/logout", nil, nil)
}

// DeleteUser deletes a user.
func (c *Client) DeleteUser(ctx context.Context, handle string) error {
	return c.do(ctx, http.MethodDelete, "/admin/users/"+handle, nil, nil)
}

// DeleteRepo deletes a repo (admin token satisfies the owner-or-admin gate).
func (c *Client) DeleteRepo(ctx context.Context, ns, name string) error {
	return c.do(ctx, http.MethodDelete, "/repos/"+ns+"/"+name, nil, nil)
}

// SetRepoVisibility sets a repo's visibility ("public" or "private").
func (c *Client) SetRepoVisibility(ctx context.Context, ns, name, visibility string) error {
	return c.do(ctx, http.MethodPatch, "/repos/"+ns+"/"+name, map[string]any{"visibility": visibility}, nil)
}

// RenameRepo renames ns/name to newName within its namespace.
func (c *Client) RenameRepo(ctx context.Context, ns, name, newName string) error {
	return c.do(ctx, http.MethodPatch, "/repos/"+ns+"/"+name, map[string]any{"name": newName}, nil)
}

// SetRepoArchived archives ns/name or unarchives it.
func (c *Client) SetRepoArchived(ctx context.Context, ns, name string, archived bool) error {
	return c.do(ctx, http.MethodPatch, "/repos/"+ns+"/"+name, map[string]any{"archived": archived}, nil)
}

// GitHubLink is a repo's GitHub link configuration, as the admin
// github-link endpoints read and write it.
type GitHubLink struct {
	Owner            string `json:"owner"`
	Repo             string `json:"repo"`
	RepoID           int64  `json:"repo_id"`
	InstallationID   int64  `json:"installation_id"`
	MirrorEnabled    bool   `json:"mirror_enabled"`
	AllowMergeCommit bool   `json:"allow_merge_commit"`
	AllowSquashMerge bool   `json:"allow_squash_merge"`
	AllowRebaseMerge bool   `json:"allow_rebase_merge"`
}

// RepoGitHubLink reads ns/name's GitHub link.
func (c *Client) RepoGitHubLink(ctx context.Context, ns, name string) (GitHubLink, error) {
	var out struct {
		Link GitHubLink `json:"github_link"`
	}
	err := c.get(ctx, "/admin/repos/"+ns+"/"+name+"/github-link", &out)
	return out.Link, err
}

// SetRepoGitHubLink replaces ns/name's GitHub link with link.
func (c *Client) SetRepoGitHubLink(ctx context.Context, ns, name string, link GitHubLink) error {
	return c.do(ctx, http.MethodPut, "/admin/repos/"+ns+"/"+name+"/github-link", link, nil)
}

// RestoreRepoMain resets the repo's default branch to sha.
func (c *Client) RestoreRepoMain(ctx context.Context, ns, name, sha string) error {
	return c.do(ctx, http.MethodPost, "/repos/"+ns+"/"+name+"/restore/main", map[string]any{"sha": sha}, nil)
}

// MirrorRetry retries the GitHub mirror for a repo.
func (c *Client) MirrorRetry(ctx context.Context, ns, name string) error {
	return c.do(ctx, http.MethodPost, "/repos/"+ns+"/"+name+"/mirror/retry", nil, nil)
}

// RepoPull advance-only syncs GitHub's branches into the server's bare repo.
// force names branches to overwrite even when divergent; dryRun reports the
// plan without mutating refs.
func (c *Client) RepoPull(ctx context.Context, ns, name string, force []string, dryRun bool) (*adminstate.RepoPullReport, error) {
	var rep adminstate.RepoPullReport
	body := map[string]any{"force": force, "dry_run": dryRun}
	if err := c.do(ctx, http.MethodPost, "/repos/"+ns+"/"+name+"/pull", body, &rep); err != nil {
		return nil, err
	}
	return &rep, nil
}

// ResyncRepo re-pulls GitHub issues for a repo.
func (c *Client) ResyncRepo(ctx context.Context, ns, name string) error {
	return c.do(ctx, http.MethodPost, "/admin/repos/"+ns+"/"+name+"/resync", nil, nil)
}

// ReseedDemo tears down and rebuilds the seeded demo repos on the server, so a
// deploy that changes demo content takes effect without a restart.
func (c *Client) ReseedDemo(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/admin/demo/reseed", nil, nil)
}

// ActivityBackfillResult is what a contribution chart backfill rebuilt.
type ActivityBackfillResult struct {
	Before string `json:"before"`
	Users  int    `json:"users"`
	Rows   int    `json:"rows"`
	Repos  int    `json:"repos"`
}

// BackfillActivity rebuilds the contribution chart's rows for days before
// before (YYYY-MM-DD) from git history, for one user's handle or, with
// user "", everyone.
func (c *Client) BackfillActivity(ctx context.Context, before, user string) (*ActivityBackfillResult, error) {
	var res ActivityBackfillResult
	body := map[string]any{"before": before, "user": user}
	if err := c.do(ctx, http.MethodPost, "/admin/activity/backfill", body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// ActivityCommitsResult is what a commit index run did.
type ActivityCommitsResult struct {
	Repos   int `json:"repos"`
	Rebuilt int `json:"rebuilt"`
	Commits int `json:"commits"`
	Matched int `json:"matched"`
	Rows    int `json:"rows"`
}

// IndexActivityCommits runs the contribution chart's commit index over one
// repo ("ns/name") or, with repo "", every repo. rebuild walks each whole
// history again and replaces its counts.
func (c *Client) IndexActivityCommits(ctx context.Context, repo string, rebuild bool) (*ActivityCommitsResult, error) {
	var res ActivityCommitsResult
	body := map[string]any{"repo": repo, "rebuild": rebuild}
	if err := c.do(ctx, http.MethodPost, "/admin/activity/commits", body, &res); err != nil {
		return nil, err
	}
	return &res, nil
}

// PlanResponse is the server's namespace plan payload. Owner is the account
// the plan is billed to — the user handle for a personal namespace, or the
// org handle itself for an org namespace; OwnerKind is "user" or "org"
// depending on how the requested namespace resolved.
type PlanResponse struct {
	Namespace string `json:"namespace"`
	Owner     string `json:"owner"`
	OwnerKind string `json:"owner_kind"`
	Tier      string `json:"tier"`
}

// GetPlan returns the billing tier for a namespace ("free" if it has no plan
// row). Errors with a namespace_not_found code when the namespace is neither
// a known user nor a known org.
func (c *Client) GetPlan(ctx context.Context, ns string) (*PlanResponse, error) {
	var out PlanResponse
	if err := c.get(ctx, "/admin/namespaces/"+ns+"/plan", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetPlan assigns a billing tier ("free", "pro", "max") to a namespace's plan
// account and returns the resulting plan (including the resolved account).
func (c *Client) SetPlan(ctx context.Context, ns, tier string) (*PlanResponse, error) {
	var out PlanResponse
	if err := c.do(ctx, http.MethodPut, "/admin/namespaces/"+ns+"/plan", map[string]any{"tier": tier}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ClearPlan removes a namespace's staff-managed (manual) plan row, handing it
// back to self-serve: afterwards it reads free and a Stripe checkout can drive
// it again. Errors with plan_stripe_managed when the row follows a Stripe
// subscription (never removed), and namespace_not_found for an unknown
// namespace. Clearing a namespace with no row succeeds as a no-op.
func (c *Client) ClearPlan(ctx context.Context, ns string) (*PlanResponse, error) {
	var out PlanResponse
	if err := c.do(ctx, http.MethodDelete, "/admin/namespaces/"+ns+"/plan", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OrgMember is one membership row in an org namespace. Handle falls back to
// the raw user ULID for deleted users.
type OrgMember struct {
	Handle    string `json:"handle"`
	ULID      string `json:"ulid"`
	Role      string `json:"role"`
	CreatedAt string `json:"created_at,omitempty"`
}

// OrgMembersResponse is the server's org membership payload: the org handle,
// its seat count (a seat = a distinct member), and the membership rows.
type OrgMembersResponse struct {
	Org       string      `json:"org"`
	SeatCount int         `json:"seat_count"`
	Members   []OrgMember `json:"members"`
}

// OrgMembers lists an org's members and seat count. Errors with an
// org_not_found code when the org namespace does not exist.
func (c *Client) OrgMembers(ctx context.Context, org string) (*OrgMembersResponse, error) {
	var out OrgMembersResponse
	if err := c.get(ctx, "/admin/orgs/"+url.PathEscape(org)+"/members", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AddOrgMember adds a user (by GitStack handle) to an org with the given
// role ("owner", "admin", or "member"; empty defaults to member).
func (c *Client) AddOrgMember(ctx context.Context, org, handle, role string) (*OrgMember, error) {
	var out OrgMember
	body := map[string]any{"handle": handle, "role": role}
	if err := c.do(ctx, http.MethodPost, "/admin/orgs/"+url.PathEscape(org)+"/members", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SetOrgMemberRole changes an existing org member's role. The server blocks
// demoting the last owner (last_owner error code).
func (c *Client) SetOrgMemberRole(ctx context.Context, org, handle, role string) (*OrgMember, error) {
	var out OrgMember
	path := "/admin/orgs/" + url.PathEscape(org) + "/members/" + url.PathEscape(handle) + "/role"
	if err := c.do(ctx, http.MethodPut, path, map[string]any{"role": role}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// RemoveOrgMember removes a member from an org. The server blocks removing
// the last owner (last_owner error code).
func (c *Client) RemoveOrgMember(ctx context.Context, org, handle string) error {
	return c.do(ctx, http.MethodDelete, "/admin/orgs/"+url.PathEscape(org)+"/members/"+url.PathEscape(handle), nil, nil)
}

// ReviewAudit fetches one repo's review-record audit: records the review
// store refuses to load, plus refs outside the forge's own namespaces.
func (c *Client) ReviewAudit(ctx context.Context, ns, name string) (*adminstate.ReviewAuditReport, error) {
	var out adminstate.ReviewAuditReport
	if err := c.get(ctx, "/admin/repos/"+ns+"/"+name+"/review-audit", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ReviewAuditAll fetches the review-record audit over every registered repo;
// only repos with findings are listed.
func (c *Client) ReviewAuditAll(ctx context.Context) (*adminstate.ReviewAuditAllReport, error) {
	var out adminstate.ReviewAuditAllReport
	if err := c.get(ctx, "/admin/review-audit", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// PruneInvalidReviewsReport is the server's response to a prune: the
// records it selected (the audit's Invalid list at the time) and the refs
// it deleted, or with DryRun the refs it would have.
type PruneInvalidReviewsReport struct {
	Repo     string               `json:"repo"`
	DryRun   bool                 `json:"dry_run"`
	Findings []store.AuditFinding `json:"findings"`
	Refs     []string             `json:"refs"`
	// Rows are the patchset rows dropped from records that stay ("<R>/<n>"),
	// for the audit's pin findings.
	Rows []string `json:"rows"`
	// Records are the review records deleted where the records are not git
	// refs; on git a deleted record is its meta ref, in Refs.
	Records []string `json:"records,omitempty"`
}

// PruneInvalidReviews deletes the review records the audit flags in one
// repo, and nothing else. dryRun reports the plan without deleting.
func (c *Client) PruneInvalidReviews(ctx context.Context, ns, name string, dryRun bool) (*PruneInvalidReviewsReport, error) {
	var out PruneInvalidReviewsReport
	body := map[string]any{"dry_run": dryRun}
	if err := c.do(ctx, http.MethodPost, "/admin/repos/"+ns+"/"+name+"/prune-invalid-reviews", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// SkipPushReport is the server's answer to a skip-push: the branch's state
// before and the patchsets written, or with DryRun the ones it would write.
type SkipPushReport struct {
	Repo string `json:"repo"`
	gitserver.SkipPushReport
}

// SkipPush force-records one branch of a repo whose review data is in
// Postgres (see gsadmin reviews skip-push). dryRun reports without writing.
func (c *Client) SkipPush(ctx context.Context, ns, name, branch string, dryRun bool) (*SkipPushReport, error) {
	var out SkipPushReport
	body := map[string]any{"branch": branch, "dry_run": dryRun}
	if err := c.do(ctx, http.MethodPost, "/admin/repos/"+ns+"/"+name+"/skip-push", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CheckReviewSummaries compares every review summary with the fold of its
// op log and, with fix, rewrites the ones that drifted (see gsadmin
// reviews check-summaries).
func (c *Client) CheckReviewSummaries(ctx context.Context, fix bool) (*store.SummaryCheck, error) {
	var out store.SummaryCheck
	if err := c.do(ctx, http.MethodPost, "/admin/review-summaries/check", map[string]any{"fix": fix}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BillingSubscription is the wire shape of a namespace's Stripe
// subscription in the admin billing payload. Zero-valued (all empty
// strings, quantity 0) when the namespace has no subscription row.
type BillingSubscription struct {
	ID               string `json:"id"`
	Status           string `json:"status"`
	Quantity         int    `json:"quantity"`
	PriceID          string `json:"price_id"`
	CurrentPeriodEnd string `json:"current_period_end"`
	GraceUntil       string `json:"grace_until"`
}

// BillingEffective is the resolver's view of a namespace's plan state: tier,
// grace, and whether the namespace is currently read-only.
type BillingEffective struct {
	Tier     string `json:"tier"`
	InGrace  bool   `json:"in_grace"`
	ReadOnly bool   `json:"read_only"`
}

// BillingResponse is the server's namespace billing payload: what GitStack
// thinks (tier, managed_by, seats, effective state) plus what Stripe knows
// about the namespace's customer/subscription, if any.
type BillingResponse struct {
	Namespace    string              `json:"namespace"`
	OwnerKind    string              `json:"owner_kind"`
	Tier         string              `json:"tier"`
	ManagedBy    string              `json:"managed_by"`
	CustomerID   string              `json:"customer_id,omitempty"`
	DashboardURL string              `json:"dashboard_url,omitempty"`
	Subscription BillingSubscription `json:"subscription"`
	SeatsCurrent int                 `json:"seats_current"`
	Effective    BillingEffective    `json:"effective"`
}

// GetBilling returns a namespace's billing state: tier, managed_by,
// customer/subscription (empty when the namespace has never checked out),
// seats, and effective plan state. Errors with a namespace_not_found code
// when the namespace is neither a known user nor a known org.
func (c *Client) GetBilling(ctx context.Context, ns string) (*BillingResponse, error) {
	var out BillingResponse
	if err := c.get(ctx, "/admin/namespaces/"+url.PathEscape(ns)+"/billing", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// BillingEvent is one billing_events row as exposed to admins: the payload
// is empty unless includePayload was requested (it can carry customer
// emails).
type BillingEvent struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	ReceivedAt  string          `json:"received_at"`
	ProcessedAt string          `json:"processed_at"`
	Error       string          `json:"error"`
	Payload     json.RawMessage `json:"payload,omitempty"`
}

// ListBillingEvents returns recent Stripe webhook deliveries, newest first,
// up to limit (0 uses the server's default). includePayload requests the
// raw event JSON.
func (c *Client) ListBillingEvents(ctx context.Context, limit int, includePayload bool) ([]BillingEvent, error) {
	q := url.Values{}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if includePayload {
		q.Set("payload", "1")
	}
	path := "/admin/billing/events"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out struct {
		Events []BillingEvent `json:"events"`
	}
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return out.Events, nil
}

// BillingDrift is one field that disagrees between a locally stored
// subscription and Stripe's live view of it.
type BillingDrift struct {
	Namespace    string `json:"namespace"`
	Subscription string `json:"subscription"`
	Field        string `json:"field"`
	Local        string `json:"local"`
	Stripe       string `json:"stripe"`
}

// BillingManualConflict flags a namespace whose plan is manually managed
// while Stripe reports a live paying subscription for it.
type BillingManualConflict struct {
	Namespace string `json:"namespace"`
	Note      string `json:"note"`
}

// BillingReconcileReport is the server's billing reconcile payload.
type BillingReconcileReport struct {
	Checked         int                     `json:"checked"`
	Drift           []BillingDrift          `json:"drift"`
	ManualConflicts []BillingManualConflict `json:"manual_conflicts"`
	Fixed           int                     `json:"fixed"`
}

// ReconcileBilling diffs every locally stored subscription against Stripe's
// live view. With fix=true, a row that disagrees gets its local mirror
// corrected and (unless the namespace is manually managed) its plan
// re-asserted; it never writes to Stripe. HTTP-only: the server needs live
// Stripe credentials to fetch subscriptions.
func (c *Client) ReconcileBilling(ctx context.Context, fix bool) (*BillingReconcileReport, error) {
	var out BillingReconcileReport
	if err := c.do(ctx, http.MethodPost, "/admin/billing/reconcile", map[string]any{"fix": fix}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// WebhookEventStat is one (event_type, status) aggregate in the webhook stats
// payload. AvgLatencySecs/MaxLatencySecs are apply latency in seconds over the
// Processed rows; both are 0 for a bucket with nothing processed yet.
type WebhookEventStat struct {
	EventType      string  `json:"event_type"`
	Status         string  `json:"status"`
	Total          int64   `json:"total"`
	Processed      int64   `json:"processed"`
	AvgLatencySecs float64 `json:"avg_latency_secs"`
	MaxLatencySecs float64 `json:"max_latency_secs"`
}

// WebhookFailureReason is one distinct last_error among failed deliveries in the
// window, with how many deliveries carry it.
type WebhookFailureReason struct {
	Error string `json:"error"`
	Count int64  `json:"count"`
}

// WebhookStatsResponse is the server's inbound-webhook health payload: the
// window and filter echoed back, per-(event_type, status) delivery aggregates,
// and the top failure reasons.
type WebhookStatsResponse struct {
	SinceSecs int64                  `json:"since_secs"`
	Event     string                 `json:"event"`
	Stats     []WebhookEventStat     `json:"stats"`
	Failures  []WebhookFailureReason `json:"failures"`
}

// WebhookStats returns inbound GitHub webhook delivery aggregates over the last
// sinceSecs seconds (0 uses the server's default window): per-(event_type,
// status) counts and apply latency, plus the top limit failure reasons. event
// "" spans every type; a non-empty value (e.g. check_run) restricts to it.
func (c *Client) WebhookStats(ctx context.Context, event string, sinceSecs int64, limit int) (*WebhookStatsResponse, error) {
	q := url.Values{}
	if event != "" {
		q.Set("event", event)
	}
	if sinceSecs > 0 {
		q.Set("since_secs", strconv.FormatInt(sinceSecs, 10))
	}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	path := "/admin/webhooks/stats"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out WebhookStatsResponse
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) Audit(ctx context.Context, f adminstate.AuditFilter) ([]adminstate.AuditEntry, error) {
	q := url.Values{}
	if f.ActorHandle != "" {
		q.Set("actor", f.ActorHandle)
	}
	if f.Target != "" {
		q.Set("target", f.Target)
	}
	if f.Limit > 0 {
		q.Set("limit", strconv.Itoa(f.Limit))
	}
	if f.Offset > 0 {
		q.Set("offset", strconv.Itoa(f.Offset))
	}
	path := "/admin/audit"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	var out struct {
		Audit []adminstate.AuditEntry `json:"audit"`
	}
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return out.Audit, nil
}

// StorageStatus fetches the storage core's state and every repo's, or one
// repo's when repo ("ns/name") is set. Mode is "off" on a server without
// the storage view.
func (c *Client) StorageStatus(ctx context.Context, repo string) (*gitserver.StorageReport, error) {
	path := "/admin/storage"
	if repo != "" {
		path += "?repo=" + url.QueryEscape(repo)
	}
	var out gitserver.StorageReport
	if err := c.get(ctx, path, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StorageCheck checks repo ("ns/name"), or every repo when "", now: a
// rebuild from the truth walked with git fsck (--connectivity-only, or a
// full fsck with full).
func (c *Client) StorageCheck(ctx context.Context, repo string, full bool) ([]gitserver.StorageRepo, error) {
	var out struct {
		Repos []gitserver.StorageRepo `json:"repos"`
	}
	if err := c.do(ctx, http.MethodPost, "/admin/storage/check", map[string]any{"repo": repo, "full": full}, &out); err != nil {
		return nil, err
	}
	return out.Repos, nil
}

// StorageMaintain runs the storage core's maintenance jobs once.
func (c *Client) StorageMaintain(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/admin/storage/maintain", map[string]any{}, nil)
}

// StoragePauseDeletes pauses the storage's deleting jobs and returns the
// pause that stands (an earlier one, if any).
func (c *Client) StoragePauseDeletes(ctx context.Context, reason string) (*gitserver.StoragePause, error) {
	var out gitserver.StoragePause
	if err := c.do(ctx, http.MethodPost, "/admin/storage/pause-deletes", map[string]any{"reason": reason}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StorageResumeDeletes clears the pause and returns the one it cleared.
func (c *Client) StorageResumeDeletes(ctx context.Context) (*gitserver.StoragePause, error) {
	var out gitserver.StoragePause
	if err := c.do(ctx, http.MethodPost, "/admin/storage/resume-deletes", map[string]any{}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StorageBind links the storage's bucket to its database (writing
// whichever of the marker and the binding row is missing) and returns
// what it did. req.Adopt is the bucket's marker id, typed back, to take
// over a marker this database never made; req.Force links a bucket with
// files and no marker.
func (c *Client) StorageBind(ctx context.Context, req gitserver.StorageBindRequest) (*gitserver.StorageBinding, error) {
	var out gitserver.StorageBinding
	if err := c.do(ctx, http.MethodPost, "/admin/storage/bind", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StoragePendingDeletes lists what the deleting jobs would delete now.
func (c *Client) StoragePendingDeletes(ctx context.Context) (*gitserver.StoragePending, error) {
	var out gitserver.StoragePending
	if err := c.get(ctx, "/admin/storage/pending-deletes", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Rewrites lists repo's ("ns/name") history rewrites, newest first.
func (c *Client) Rewrites(ctx context.Context, repo string) ([]gitserver.Rewrite, error) {
	var out struct {
		Rewrites []gitserver.Rewrite `json:"rewrites"`
	}
	err := c.get(ctx, "/admin/rewrites?"+url.Values{"repo": {repo}}.Encode(), &out)
	return out.Rewrites, err
}

// RewriteAction takes a way out of a rewrite of repo: undo, skip (with the
// step) or recover (with no id).
func (c *Client) RewriteAction(ctx context.Context, action, repo, id, step string) (*gitserver.Rewrite, error) {
	var out gitserver.Rewrite
	if err := c.do(ctx, http.MethodPost, "/admin/rewrites/"+action, map[string]any{"repo": repo, "id": id, "step": step}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StorageExplain explains repo ("ns/name"): its state and why, its
// copies, checks, lease, packs and hook log, and every problem with its
// fix. verbose adds the rows, files and log lines behind it (lines caps
// the log lines; 0 is the server's default).
func (c *Client) StorageExplain(ctx context.Context, repo string, verbose bool) (*gitserver.StorageExplain, error) {
	q := url.Values{"repo": {repo}}
	if verbose {
		q.Set("verbose", "1")
	}
	var out gitserver.StorageExplain
	if err := c.get(ctx, "/admin/storage/explain?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StorageDoctor checks every storage invariant across every repo.
func (c *Client) StorageDoctor(ctx context.Context) (*gitserver.StorageDoctor, error) {
	var out gitserver.StorageDoctor
	if err := c.get(ctx, "/admin/storage/doctor", &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// StorageHistory is repo's timeline of versions. since is "" (all), RFC
// 3339, or a duration back from now ("24h"); ref keeps one ref's moves.
func (c *Client) StorageHistory(ctx context.Context, repo, since, ref string) (*gitserver.StorageHistory, error) {
	q := url.Values{"repo": {repo}}
	if since != "" {
		q.Set("since", since)
	}
	if ref != "" {
		q.Set("ref", ref)
	}
	var out gitserver.StorageHistory
	if err := c.get(ctx, "/admin/storage/history?"+q.Encode(), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OIDCRewriteResult is what an OIDC issuer rewrite moved, or would.
type OIDCRewriteResult struct {
	From       string `json:"from"`
	To         string `json:"to"`
	DryRun     bool   `json:"dry_run"`
	Identities int64  `json:"identities"`
	Users      int64  `json:"users"`
	Collisions int64  `json:"collisions"`
	Emails     int64  `json:"emails"`
}

// RewriteOIDCIssuer moves every OIDC identity at the old issuer from to the
// server's configured issuer. confirm must be the server's phrase ("same
// provider, same subjects") unless dryRun.
func (c *Client) RewriteOIDCIssuer(ctx context.Context, from, confirm string, dryRun bool) (*OIDCRewriteResult, error) {
	var out OIDCRewriteResult
	body := map[string]any{"from": from, "confirm": confirm, "dry_run": dryRun}
	if err := c.do(ctx, http.MethodPost, "/admin/oidc/rewrite-issuer", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
