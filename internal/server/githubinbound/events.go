package githubinbound

import (
	"encoding/json"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

type ghUser struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	AvatarURL string `json:"avatar_url"`
}

type ghLabel struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

type ghIssuePayload struct {
	Number      int       `json:"number"`
	ID          int64     `json:"id"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	StateReason string    `json:"state_reason"`
	User        ghUser    `json:"user"`
	Labels      []ghLabel `json:"labels"`
	Comments    int       `json:"comments"`
	HTMLURL     string    `json:"html_url"`
	CreatedAt   string    `json:"created_at"`
	UpdatedAt   string    `json:"updated_at"`
	ClosedAt    string    `json:"closed_at"`
}

type ghRepoRef struct {
	ID int64 `json:"id"`
}

// parseRepoStats reads the star count and visibility a payload reports for
// its repository. Every repo-scoped event (push, issues, pull_request, star,
// check_run, ...) carries the full repository object; ok is false for one
// that carries no repository or omits either field.
func parseRepoStats(body []byte) (repoID int64, stats githubapp.RepoStats, ok bool) {
	var p struct {
		Repository *struct {
			ID      int64 `json:"id"`
			Stars   *int  `json:"stargazers_count"`
			Private *bool `json:"private"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, githubapp.RepoStats{}, false
	}
	repo := p.Repository
	if repo == nil || repo.ID == 0 || repo.Stars == nil || repo.Private == nil {
		return 0, githubapp.RepoStats{}, false
	}
	return repo.ID, githubapp.RepoStats{Stars: *repo.Stars, Public: !*repo.Private}, true
}

// zeroSHA is git's all-zero object name, sent as a push event's "after" when a
// branch is deleted.
const zeroSHA = "0000000000000000000000000000000000000000"

// parseInstallationEvent pulls the installation id out of an `installation` or
// `installation_repositories` webhook. The id is all we need: any change to an
// installation (added/removed repos, newly-accepted permissions, suspend) can
// alter what a minted token is allowed to do, so the cached token must be
// dropped regardless of the specific action.
func parseInstallationEvent(body []byte) (installationID int64, err error) {
	var p struct {
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, err
	}
	return p.Installation.ID, nil
}

// OrgMemberEvent is an `organization` webhook about one member of a GitHub
// org: member_added (they joined) or member_removed. GitHub sends no
// organization action for a role change; a demotion is caught by the
// hourly sweep, the next sign-in or install, and import. Role is the role
// GitHub gives them ("admin" or "member"); on member_removed it is the one
// they had.
type OrgMemberEvent struct {
	Action         string
	InstallationID int64
	OrgID          int64
	OrgLogin       string
	UserID         int64
	UserLogin      string
	Role           string
}

// parseOrgMemberEvent pulls the member out of an `organization` webhook.
// ok is false for an action that names no member (member_invited, renamed,
// deleted) or a body with no member's id.
func parseOrgMemberEvent(body []byte) (ev OrgMemberEvent, ok bool, err error) {
	var p struct {
		Action     string `json:"action"`
		Membership *struct {
			Role string `json:"role"`
			User struct {
				Login string `json:"login"`
				ID    int64  `json:"id"`
			} `json:"user"`
		} `json:"membership"`
		Organization struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"organization"`
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return OrgMemberEvent{}, false, err
	}
	if p.Action != "member_added" && p.Action != "member_removed" {
		return OrgMemberEvent{}, false, nil
	}
	if p.Membership == nil || p.Membership.User.ID == 0 {
		return OrgMemberEvent{}, false, nil
	}
	return OrgMemberEvent{
		Action: p.Action, InstallationID: p.Installation.ID,
		OrgID: p.Organization.ID, OrgLogin: p.Organization.Login,
		UserID: p.Membership.User.ID, UserLogin: p.Membership.User.Login,
		Role: p.Membership.Role,
	}, true, nil
}

// parseProtectionEvent pulls the installation id and repository out of a
// `repository_ruleset`, `branch_protection_rule`, or
// `branch_protection_configuration` webhook. owner and repo
// are "" for an organization ruleset, which carries no repository.
func parseProtectionEvent(body []byte) (installationID int64, owner, repo string, err error) {
	var p struct {
		Installation struct {
			ID int64 `json:"id"`
		} `json:"installation"`
		Repository *struct {
			Name  string `json:"name"`
			Owner struct {
				Login string `json:"login"`
			} `json:"owner"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, "", "", err
	}
	if p.Repository != nil {
		owner, repo = p.Repository.Owner.Login, p.Repository.Name
	}
	return p.Installation.ID, owner, repo, nil
}

// pushEvent is the part of a GitHub push webhook the receiver acts on.
type pushEvent struct {
	RepoID int64
	Ref    string
	// Before is the ref's tip before the push: for a deletion, the tip GitHub
	// just deleted.
	Before string
	After  string
	// Deleted is GitHub's own deletion flag; After is also zeroSHA then.
	Deleted bool
	// Sender is the login of the account that pushed: a person, or an
	// App's bot ("<slug>[bot]").
	Sender string
}

// parsePushEvent extracts the repo id, pushed ref, old and new tips,
// deletion flag and sender from a GitHub push webhook payload.
func parsePushEvent(body []byte) (pushEvent, error) {
	var p struct {
		Ref        string    `json:"ref"`
		Before     string    `json:"before"`
		After      string    `json:"after"`
		Deleted    bool      `json:"deleted"`
		Repository ghRepoRef `json:"repository"`
		Sender     struct {
			Login string `json:"login"`
		} `json:"sender"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return pushEvent{}, err
	}
	return pushEvent{RepoID: p.Repository.ID, Ref: p.Ref, Before: p.Before, After: p.After, Deleted: p.Deleted, Sender: p.Sender.Login}, nil
}

func parseIssueEvent(body []byte) (int64, Issue, error) {
	var p struct {
		Action     string         `json:"action"`
		Issue      ghIssuePayload `json:"issue"`
		Repository ghRepoRef      `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, Issue{}, err
	}
	labels := make([]Label, 0, len(p.Issue.Labels))
	for _, l := range p.Issue.Labels {
		labels = append(labels, Label{Name: l.Name, Color: l.Color})
	}
	issue := Issue{
		Number: p.Issue.Number, GitHubID: p.Issue.ID, Title: p.Issue.Title, Body: p.Issue.Body,
		State: p.Issue.State, StateReason: p.Issue.StateReason,
		AuthorLogin: p.Issue.User.Login, AuthorAvatarURL: p.Issue.User.AvatarURL,
		Labels: labels, CommentsCount: p.Issue.Comments, HTMLURL: p.Issue.HTMLURL,
		CreatedAt: p.Issue.CreatedAt, UpdatedAt: p.Issue.UpdatedAt, ClosedAt: p.Issue.ClosedAt,
		Deleted: p.Action == "deleted",
	}
	if issue.State == "" {
		issue.State = "open"
	}
	return p.Repository.ID, issue, nil
}

type ghCommentPayload struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"`
	User      ghUser `json:"user"`
	HTMLURL   string `json:"html_url"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

func parseIssueCommentEvent(body []byte) (int64, IssueComment, error) {
	var p struct {
		Action string `json:"action"`
		Issue  struct {
			Number int `json:"number"`
		} `json:"issue"`
		Comment    ghCommentPayload `json:"comment"`
		Repository ghRepoRef        `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, IssueComment{}, err
	}
	c := IssueComment{
		GitHubID: p.Comment.ID, IssueNumber: p.Issue.Number, Body: p.Comment.Body,
		AuthorLogin: p.Comment.User.Login, AuthorAvatarURL: p.Comment.User.AvatarURL,
		HTMLURL: p.Comment.HTMLURL, Origin: "github", CreatedAt: p.Comment.CreatedAt,
		UpdatedAt: p.Comment.UpdatedAt, Deleted: p.Action == "deleted",
	}
	return p.Repository.ID, c, nil
}

type ghPRRef struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
}

type ghPullRequestPayload struct {
	Number         int       `json:"number"`
	ID             int64     `json:"id"`
	Title          string    `json:"title"`
	Body           string    `json:"body"`
	State          string    `json:"state"`
	Merged         bool      `json:"merged"`
	Draft          bool      `json:"draft"`
	User           ghUser    `json:"user"`
	Labels         []ghLabel `json:"labels"`
	Head           ghPRRef   `json:"head"`
	Base           ghPRRef   `json:"base"`
	Comments       int       `json:"comments"`
	ReviewComments int       `json:"review_comments"`
	HTMLURL        string    `json:"html_url"`
	CreatedAt      string    `json:"created_at"`
	UpdatedAt      string    `json:"updated_at"`
	ClosedAt       string    `json:"closed_at"`
	MergedAt       string    `json:"merged_at"`
	// RequestedReviewers is the PR's full current list of requested users.
	// The review_requested and review_request_removed actions arrive as
	// ordinary pull_request events carrying it, so every pull_request
	// event refreshes the list.
	RequestedReviewers []ghUser `json:"requested_reviewers"`
}

// requestedReviewers converts a payload's pull_request.requested_reviewers.
// Team requests (requested_teams) are deliberately ignored: GitStack has no
// teams to map a GitHub team onto, so a team request reaches no one's queue
// until GitHub expands it into user requests. Entries naming no one are
// dropped.
func requestedReviewers(in []ghUser) []PRReviewer {
	var out []PRReviewer
	for _, u := range in {
		if u.ID == 0 && u.Login == "" {
			continue
		}
		out = append(out, PRReviewer{ID: u.ID, Login: u.Login})
	}
	return out
}

// parsePullRequestAction is a pull_request event's action ("" when the
// body does not say).
func parsePullRequestAction(body []byte) string {
	var p struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(body, &p)
	return p.Action
}

// parsePullRequestPush is the head move a pull_request event reports, for
// the materializer to record who pushed (gitserver.PullRequestPush): the
// sender with the first head for "opened", the sender with the before and
// after heads for "synchronize". nil for every other action: a "reopened"
// can come after pushes the PR was closed for, which no event named.
func parsePullRequestPush(body []byte) *gitserver.PullRequestPush {
	var p struct {
		Action      string `json:"action"`
		Before      string `json:"before"`
		After       string `json:"after"`
		Sender      ghUser `json:"sender"`
		PullRequest struct {
			Head struct {
				SHA string `json:"sha"`
			} `json:"head"`
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(body, &p); err != nil || p.Sender.ID == 0 {
		return nil
	}
	switch p.Action {
	case "opened":
		return &gitserver.PullRequestPush{SenderID: p.Sender.ID, Opened: true, After: p.PullRequest.Head.SHA}
	case "synchronize":
		after := p.After
		if after == "" {
			after = p.PullRequest.Head.SHA
		}
		return &gitserver.PullRequestPush{SenderID: p.Sender.ID, Before: p.Before, After: after}
	}
	return nil
}

func parsePullRequestEvent(body []byte) (int64, PullRequest, error) {
	var p struct {
		Action      string               `json:"action"`
		PullRequest ghPullRequestPayload `json:"pull_request"`
		Repository  ghRepoRef            `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, PullRequest{}, err
	}
	labels := make([]string, 0, len(p.PullRequest.Labels))
	for _, l := range p.PullRequest.Labels {
		labels = append(labels, l.Name)
	}
	pr := PullRequest{
		Number: p.PullRequest.Number, GitHubID: p.PullRequest.ID,
		Title: p.PullRequest.Title, Body: p.PullRequest.Body, State: p.PullRequest.State,
		Merged: p.PullRequest.Merged, Draft: p.PullRequest.Draft,
		AuthorLogin: p.PullRequest.User.Login, AuthorID: p.PullRequest.User.ID,
		AuthorAvatarURL:     p.PullRequest.User.AvatarURL,
		Labels:              labels,
		HeadRef:             p.PullRequest.Head.Ref,
		HeadSHA:             p.PullRequest.Head.SHA,
		HeadRepoFullName:    p.PullRequest.Head.Repo.FullName,
		BaseRef:             p.PullRequest.Base.Ref,
		BaseSHA:             p.PullRequest.Base.SHA,
		CommentsCount:       p.PullRequest.Comments,
		ReviewCommentsCount: p.PullRequest.ReviewComments,
		HTMLURL:             p.PullRequest.HTMLURL,
		CreatedAt:           p.PullRequest.CreatedAt, UpdatedAt: p.PullRequest.UpdatedAt,
		ClosedAt: p.PullRequest.ClosedAt, MergedAt: p.PullRequest.MergedAt,
		Deleted:            p.Action == "deleted",
		RequestedReviewers: requestedReviewers(p.PullRequest.RequestedReviewers),
	}
	if pr.State == "" {
		pr.State = "open"
	}
	return p.Repository.ID, pr, nil
}

// parseReviewEventReviewers extracts pull_request.requested_reviewers and
// pull_request.updated_at from a pull_request_review webhook body. A
// submitted review takes its author off GitHub's requested list, and GitHub
// sends no pull_request event for that, so the review event is the prompt
// signal that a requested reviewer has reviewed. ok is false when the
// payload carries no requested_reviewers field at all, so an absent field
// never reads as "nobody is requested".
func parseReviewEventReviewers(body []byte) (reviewers []PRReviewer, updatedAt string, ok bool) {
	var p struct {
		PullRequest struct {
			UpdatedAt          string    `json:"updated_at"`
			RequestedReviewers *[]ghUser `json:"requested_reviewers"`
		} `json:"pull_request"`
	}
	if err := json.Unmarshal(body, &p); err != nil || p.PullRequest.RequestedReviewers == nil {
		return nil, "", false
	}
	return requestedReviewers(*p.PullRequest.RequestedReviewers), p.PullRequest.UpdatedAt, true
}

func parsePullRequestReviewEvent(body []byte) (int64, PRReview, error) {
	var p struct {
		Action string `json:"action"`
		Review struct {
			ID          int64  `json:"id"`
			State       string `json:"state"`
			Body        string `json:"body"`
			User        ghUser `json:"user"`
			CommitID    string `json:"commit_id"`
			HTMLURL     string `json:"html_url"`
			SubmittedAt string `json:"submitted_at"`
		} `json:"review"`
		PullRequest struct {
			Number int `json:"number"`
		} `json:"pull_request"`
		Repository ghRepoRef `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, PRReview{}, err
	}
	rev := PRReview{
		GitHubID: p.Review.ID, PRNumber: p.PullRequest.Number, State: p.Review.State,
		Body: p.Review.Body, AuthorLogin: p.Review.User.Login, AuthorID: p.Review.User.ID,
		AuthorAvatarURL: p.Review.User.AvatarURL, CommitSHA: p.Review.CommitID, HTMLURL: p.Review.HTMLURL,
		SubmittedAt: p.Review.SubmittedAt, UpdatedAt: p.Review.SubmittedAt,
		Deleted: p.Action == "deleted",
	}
	return p.Repository.ID, rev, nil
}

func parsePullRequestReviewCommentEvent(body []byte) (int64, PRReviewComment, error) {
	var p struct {
		Action  string `json:"action"`
		Comment struct {
			ID        int64  `json:"id"`
			ReviewID  int64  `json:"pull_request_review_id"`
			InReplyTo int64  `json:"in_reply_to_id"`
			Body      string `json:"body"`
			User      ghUser `json:"user"`
			Path      string `json:"path"`
			Line      int    `json:"line"`
			Side      string `json:"side"`
			CommitID  string `json:"commit_id"`
			DiffHunk  string `json:"diff_hunk"`
			HTMLURL   string `json:"html_url"`
			CreatedAt string `json:"created_at"`
			UpdatedAt string `json:"updated_at"`
		} `json:"comment"`
		PullRequest struct {
			Number int `json:"number"`
		} `json:"pull_request"`
		Repository ghRepoRef `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, PRReviewComment{}, err
	}
	c := PRReviewComment{
		GitHubID: p.Comment.ID, PRNumber: p.PullRequest.Number,
		ReviewGitHubID: p.Comment.ReviewID, InReplyToID: p.Comment.InReplyTo,
		Body: p.Comment.Body, AuthorLogin: p.Comment.User.Login, AuthorAvatarURL: p.Comment.User.AvatarURL,
		Path: p.Comment.Path, Line: p.Comment.Line, Side: p.Comment.Side,
		CommitSHA: p.Comment.CommitID, DiffHunk: p.Comment.DiffHunk, HTMLURL: p.Comment.HTMLURL,
		Origin: "github", CreatedAt: p.Comment.CreatedAt, UpdatedAt: p.Comment.UpdatedAt,
		Deleted: p.Action == "deleted",
	}
	return p.Repository.ID, c, nil
}

func parseCheckRunEvent(body []byte) (int64, Check, error) {
	var p struct {
		CheckRun struct {
			ID          int64  `json:"id"`
			Name        string `json:"name"`
			HeadSHA     string `json:"head_sha"`
			Status      string `json:"status"`
			Conclusion  string `json:"conclusion"`
			HTMLURL     string `json:"html_url"`
			StartedAt   string `json:"started_at"`
			CompletedAt string `json:"completed_at"`
			// App made the run: a GitHub Actions run's suite can't say
			// where it ran, so the receiver looks up its workflow run.
			App struct {
				Slug string `json:"slug"`
			} `json:"app"`
			// CheckSuite is where GitHub ran another app's run: a branch
			// of the repo, or none for a fork's commit
			// (CheckSuiteRef.FromFork).
			CheckSuite *githubapp.CheckSuiteRef `json:"check_suite"`
		} `json:"check_run"`
		Repository ghRepoRef `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, Check{}, err
	}
	updated := p.CheckRun.CompletedAt
	if updated == "" {
		updated = p.CheckRun.StartedAt
	}
	ck := Check{
		CommitSHA: p.CheckRun.HeadSHA, CheckName: p.CheckRun.Name, GitHubID: p.CheckRun.ID,
		Kind: "check_run", Status: p.CheckRun.Status, Conclusion: p.CheckRun.Conclusion,
		DetailsURL: p.CheckRun.HTMLURL, StartedAt: p.CheckRun.StartedAt,
		CompletedAt: p.CheckRun.CompletedAt, UpdatedAt: updated,
	}
	switch suite := p.CheckRun.CheckSuite; {
	case suite == nil:
		// No suite at all says nothing about where it ran: from a fork.
		ck.FromFork = true
	case p.CheckRun.App.Slug == "github-actions":
		// A fork's Actions suite carries the fork's branch name and no
		// pull requests; Receiver.applyCheck asks its workflow run. A
		// suite with no id can't be asked: from a fork.
		ck.ActionsSuiteID = suite.ID
		ck.FromFork = suite.ID == 0
	default:
		ck.FromFork = suite.FromFork(p.Repository.ID)
	}
	return p.Repository.ID, ck, nil
}

func parseStatusEvent(body []byte) (int64, Check, error) {
	var p struct {
		ID         int64     `json:"id"`
		SHA        string    `json:"sha"`
		Context    string    `json:"context"`
		State      string    `json:"state"`
		TargetURL  string    `json:"target_url"`
		UpdatedAt  string    `json:"updated_at"`
		Repository ghRepoRef `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, Check{}, err
	}
	status := "completed"
	if p.State == "pending" || p.State == "" {
		status = "in_progress"
	}
	return p.Repository.ID, Check{
		CommitSHA: p.SHA, CheckName: p.Context, GitHubID: p.ID, Kind: "status",
		Status: status, Conclusion: p.State, DetailsURL: p.TargetURL, UpdatedAt: p.UpdatedAt,
	}, nil
}

// parseRepositoryMoved pulls a renamed or transferred repository out of a
// `repository` webhook: its id and its owner and name now. ok is false for
// any other action, or a body whose full name is not a GitHub repository's.
func parseRepositoryMoved(body []byte) (repoID int64, owner, repo string, ok bool, err error) {
	var p struct {
		Action     string `json:"action"`
		Repository struct {
			ID       int64  `json:"id"`
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return 0, "", "", false, err
	}
	if p.Action != "renamed" && p.Action != "transferred" {
		return 0, "", "", false, nil
	}
	owner, repo, cut := strings.Cut(p.Repository.FullName, "/")
	if p.Repository.ID == 0 || !cut || githubapp.ValidateRepoRef(owner, repo) != nil {
		return 0, "", "", false, nil
	}
	return p.Repository.ID, owner, repo, true, nil
}
