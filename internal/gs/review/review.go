// Package review owns the `gs review` CLI verb. Each subverb maps to an
// endpoint on the review-centric server (design §6). The CLI's job is flag
// parsing + the HTTP call + human-readable formatting; all the policy lives
// on the server.
package review

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/clierr"
	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/gshttp"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// workdir returns opts.Workdir, falling back to os.Getwd() when unset.
func workdir(opts Options) (string, error) {
	if opts.Workdir != "" {
		return opts.Workdir, nil
	}
	return os.Getwd()
}

// Options is the merged option set for every `gs review subcommands` subverb.
// Only the fields relevant to the chosen subverb are read.
type Options struct {
	RepoName string

	// Workdir is the client checkout root used for manifest reads/writes.
	// Empty means os.Getwd() — the CLI wires this from reviewAction.
	Workdir string

	// Mode flags — exactly one of these must be set.
	Create       bool
	Split        bool
	Retitle      bool
	Merge        bool
	Reorder      bool
	Submit       bool
	CI           bool // run CI on a review's tip (gs review ci)
	ChecksRun    bool // start the required checks on a review's tip (gs checks run)
	ChecksRerun  bool // rerun the checks that failed or errored on a review's tip (gs checks rerun)
	Stack        bool // when combined with Submit, Rebase or LGTM
	Abandon      bool
	Rebase       bool
	Show         bool
	Diff         bool
	Comments     bool
	Comment      bool // create a new comment / open a thread
	LGTM         bool
	NoLGTM       bool
	Reply        bool
	Resolve      bool
	Reviewers    bool
	AddReviewer  bool
	RemoveReview bool

	// RequestChanges asks for changes on the pull request a PR-synced
	// review mirrors (gs review request-changes), with Message as its text.
	RequestChanges bool

	// Subverb arguments.
	ReviewID   string
	ReviewID2  string // for --merge (second id)
	ReviewIDs  []string
	Title      string
	NewTitle   string
	MergeKind  string
	Range      string // commit range for --create
	At         string // commit sha for --split
	Onto       string
	Branch     string
	Patchset   int
	Filter     string
	Unresolved bool
	Reason     string
	Message    string
	SkipChecks bool
	// CICancel (gs review ci --cancel) cancels the CI on the review's tip;
	// on a contributor's lane it withdraws the approval too.
	CICancel bool
	// AllowCIChanges (gs review ci --allow-ci-changes) approves a lane's CI
	// even though its change touches files CI setup reads.
	AllowCIChanges bool
	// CITip (gs review ci --allow-ci-changes --tip) names the tip whose CI
	// files gs printed, short or full, in place of the one gs recorded,
	// for when gs could not save it.
	CITip string
	// NoWait makes a submit the server refuses because its checks have not
	// passed yet return at once instead of waiting for them.
	NoWait   bool
	ThreadID string
	Reviewer string
	// ReviewerScope is "stack" (the review's whole stack, the default for
	// gs review reviewers) or "review" (--only: that review alone).
	ReviewerScope string
	// ResetReviewers (gs review reviewers --reset) drops the review's own
	// additions and removals, so it requests its stack's reviewers again.
	ResetReviewers bool

	// Fixes lists the issue references the stack fixes (used by Create). They merge
	// into the branch manifest's stack-scoped fixes list; the server closes
	// each issue once every review on the branch is landed or abandoned.
	Fixes []string

	// SkipPushHint suppresses runCreate's "next: gs push" line — set by the
	// CLI when it is about to push automatically right after the create.
	SkipPushHint bool

	// Created, when set, receives the review a Create made, for callers
	// that report it (--json).
	Created *CreateResult

	// Render carries the resolved output flags (--plain/--no-color/...) so
	// colored output honors them. The zero value means auto-detect (TTY).
	Render render.Options

	// Anchor fields (used by Comment). Empty AnchorFile → review-level
	// anchor (no file, no line). AnchorFile set, AnchorLine empty →
	// file-level. Both set → line-level. AnchorCommit is optional and
	// only used when AnchorFile is set; without it the anchor names the
	// tip of the patchset (Patchset, else the latest), as the review page
	// does. AnchorSide "old" puts the line on the diff's base (a removed
	// line): AnchorCommit then names the base, and without it the anchor
	// names the base the review page draws the patchset's diff against.
	AnchorFile   string
	AnchorLine   string // "N" or "N:M"
	AnchorCommit string
	AnchorSide   string // "", "new" or "old"

	Stdout io.Writer
}

// CreateResult is the review a Create made.
type CreateResult struct {
	ReviewID string
	Position int
	// URL is the review's web page.
	URL string
}

// Run dispatches to the chosen subverb.
func Run(ctx context.Context, cfg *config.Config, opts Options) error {
	if opts.Stdout == nil {
		opts.Stdout = os.Stdout
	}
	c := &client{cfg: cfg}
	switch {
	case opts.Create:
		return runCreate(ctx, c, opts)
	case opts.Split:
		return runSplit(ctx, c, opts)
	case opts.Retitle:
		return runRetitle(ctx, c, opts)
	case opts.Merge:
		return runMerge(ctx, c, opts)
	case opts.Reorder:
		return runReorder(ctx, c, opts)
	case opts.Submit:
		if opts.Stack {
			return runSubmitStack(ctx, c, opts)
		}
		return runSubmit(ctx, c, opts)
	case opts.CI:
		return runCI(ctx, c, opts)
	case opts.ChecksRun:
		return runChecksRun(ctx, c, opts)
	case opts.ChecksRerun:
		return runChecksRerun(ctx, c, opts)
	case opts.Abandon:
		return runAbandon(ctx, c, opts)
	case opts.Rebase:
		return runRebase(ctx, c, opts)
	case opts.Show:
		return runShow(ctx, c, opts)
	case opts.Diff:
		return runDiff(ctx, c, opts)
	case opts.Comments:
		return runComments(ctx, c, opts)
	case opts.Comment:
		return runComment(ctx, c, opts)
	case opts.LGTM:
		return runLGTM(ctx, c, opts)
	case opts.NoLGTM:
		return runNoLGTM(ctx, c, opts)
	case opts.RequestChanges:
		return runRequestChanges(ctx, c, opts)
	case opts.Reply:
		return runReply(ctx, c, opts)
	case opts.Resolve:
		return runResolve(ctx, c, opts)
	case opts.Reviewers:
		return runReviewers(ctx, c, opts)
	case opts.AddReviewer:
		return runAddReviewer(ctx, c, opts)
	case opts.RemoveReview:
		return runRemoveReviewer(ctx, c, opts)
	case opts.ResetReviewers:
		return runResetReviewers(ctx, c, opts)
	}
	return fmt.Errorf("gs review: no subverb selected")
}

// --- HTTP client glue -------------------------------------------------------

type client struct {
	cfg *config.Config
}

func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.Server+"/api/v1"+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := gshttp.Client().Do(req)
	if err != nil {
		return gshttp.WrapConnErr(err, c.cfg.Server, method+" "+path)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode >= 400 {
		return apiError(res.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// apiError turns a non-2xx response into a human-readable error: it surfaces
// the server's {"error":{"message"}} envelope instead of dumping raw JSON, and
// nudges the user to re-auth on a 401.
func apiError(status int, raw []byte) error {
	msg := strings.TrimSpace(string(raw))
	apiErr := &apiResponseError{status: status}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				ReviewID    string `json:"review_id"`
				MirrorStale bool   `json:"mirror_stale"`
				MirrorSHA   string `json:"mirror_sha"`
				ForgeSHA    string `json:"forge_sha"`
				// MirrorPush and MirrorError come with mirror_stale and say
				// why no push is on its way: "failed" (with the push's
				// error) or "none".
				MirrorPush  string `json:"mirror_push"`
				MirrorError string `json:"mirror_error"`
				CIRunnable  bool   `json:"ci_runnable"`
				// Approval-policy details on no_lgtm, reviewers_pending,
				// owners_approval_required, policy_invalid and
				// policy_blocked.
				WaitingOn []string `json:"waiting_on"`
				// CanRemoveReviewers: a reviewers_pending refusal's
				// caller may remove the reviewers it waits on (a repo
				// admin); absent from servers before it.
				CanRemoveReviewers bool `json:"can_remove_reviewers"`
				// RequiredAction is the server's next step, which
				// policy_blocked and policy_invalid name.
				RequiredAction string `json:"required_action"`
				// ConflictingFiles names the files a behind_base land
				// could not replay onto the moved base.
				ConflictingFiles []string `json:"conflicting_files"`
				// Checks and TipSHA name the checks a checks refusal is
				// about and the tip they are for.
				Checks []string `json:"checks"`
				TipSHA string   `json:"tip_sha"`
				// Patchset is the latest patchset a tip_moved refusal
				// names, and Files the CI setup files a ci_files_changed
				// refusal lists.
				Patchset int                   `json:"patchset"`
				Files    []reviewclient.CIFile `json:"files"`
				// ReadyRaised: the land request moved the stack's ready
				// line up to this review before the refusal.
				ReadyRaised string `json:"ready_raised"`
				// AuthURL is where a github_user_auth_required refusal
				// sends the user to connect GitHub, relative to the server.
				AuthURL string `json:"auth_url"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		// Prefer the human message, with the machine code in parens for support
		// and scripting. Fall back to whichever is present, else the raw body.
		// The message can quote what a user wrote (a title, a branch).
		code, message := envelope.Error.Code, render.Safe(envelope.Error.Message)
		apiErr.code = code
		apiErr.reviewID = envelope.Error.Details.ReviewID
		apiErr.mirrorStale = envelope.Error.Details.MirrorStale
		apiErr.mirrorSHA = envelope.Error.Details.MirrorSHA
		apiErr.forgeSHA = envelope.Error.Details.ForgeSHA
		apiErr.mirrorPush = envelope.Error.Details.MirrorPush
		apiErr.mirrorPushErr = envelope.Error.Details.MirrorError
		apiErr.ciRunnable = envelope.Error.Details.CIRunnable
		apiErr.waitingOn = envelope.Error.Details.WaitingOn
		apiErr.canRemoveReviewers = envelope.Error.Details.CanRemoveReviewers
		apiErr.requiredAction = render.SafeLine(envelope.Error.Details.RequiredAction)
		apiErr.conflictingFiles = envelope.Error.Details.ConflictingFiles
		apiErr.checks = envelope.Error.Details.Checks
		apiErr.tipSHA = envelope.Error.Details.TipSHA
		apiErr.patchset = envelope.Error.Details.Patchset
		apiErr.ciFiles = envelope.Error.Details.Files
		apiErr.readyRaised = envelope.Error.Details.ReadyRaised
		apiErr.authURL = render.SafeLine(envelope.Error.Details.AuthURL)
		switch {
		case code == reviewclient.CodeReviewStorageUnavailable:
			msg = reviewclient.ReviewStorageUnavailableMsg
		case clierr.IsTokenCode(code) && message != "":
			// A scoped token's refusal: what the token may do, and what
			// to do instead. Not a session to sign in again to, so it
			// skips the 401 advice below.
			m, hint := clierr.TokenRefusal(code, message)
			apiErr.message = (&clierr.Error{Msg: m, Hint: hint}).Error()
			return apiErr
		case message != "" && code != "":
			msg = fmt.Sprintf("%s (%s)", message, code)
		case message != "":
			msg = message
		case code != "":
			msg = code
		}
		// When the server names a specific review (e.g. which one lacks an LGTM
		// in a stack submit), lead with it so the user knows where to look.
		if rid := envelope.Error.Details.ReviewID; rid != "" && msg != "" {
			msg = rid + ": " + msg
		}
	}
	if status == http.StatusUnauthorized && config.IsScopedToken(os.Getenv(config.TokenEnv)) {
		// A revoked scoped token: gs login cannot help.
		m, hint := clierr.TokenRejected()
		apiErr.message = (&clierr.Error{Msg: m, Hint: hint}).Error()
		return apiErr
	}
	if status == http.StatusUnauthorized {
		if msg == "" {
			msg = "unauthorized"
		}
		apiErr.message = fmt.Sprintf("%s - run `gs login` if your session expired", msg)
		return apiErr
	}
	if msg == "" {
		msg = fmt.Sprintf("server returned %d", status)
	}
	apiErr.message = msg
	return apiErr
}

type apiResponseError struct {
	status                  int
	code, message, reviewID string
	// readyRaised is the review a refused land request moved the stack's
	// ready line up to, "" when it did not move it.
	readyRaised string
	// mirrorStale (with the two SHAs) is a checks_missing enrichment: the
	// GitHub mirror never received the branch tip, so CI cannot report.
	mirrorStale         bool
	mirrorSHA, forgeSHA string
	// mirrorPushErr is the failure of the last push of the branch to
	// GitHub: the refusal's mirror_error.
	mirrorPushErr string
	// mirrorPush is the server's word on a mirror_stale refusal that no push
	// is on its way: "failed" or "none".
	mirrorPush string
	// ciRunnable is a checks_missing enrichment: CI never runs on the
	// boundary tip by itself, but gs review ci can run it. Only servers
	// before 0.22.0 send it (0.22.0 asks the builders itself and answers
	// checks_started); drop it once buildinfo.MinServer is 0.22.0 or newer.
	ciRunnable bool
	// waitingOn names the requested reviewers a reviewers_pending refusal
	// is waiting on.
	waitingOn []string
	// canRemoveReviewers: the caller may remove those reviewers, so the
	// refusal can offer it.
	canRemoveReviewers bool
	// requiredAction is the refusal's required_action detail.
	requiredAction string
	// conflictingFiles are the files a behind_base refusal could not replay
	// onto the moved base.
	conflictingFiles []string
	// checks names the required checks a checks refusal is about, and
	// tipSHA the boundary tip they are for (checks_started).
	checks []string
	tipSHA string
	// patchset is the latest patchset a tip_moved refusal names (0 when
	// it names none), and ciFiles the files a ci_files_changed refusal
	// lists.
	patchset int
	ciFiles  []reviewclient.CIFile
	// authURL is the server path where a github_user_auth_required
	// refusal's user connects GitHub.
	authURL string
}

func (e *apiResponseError) Error() string { return e.message }

// ErrorCode implements clierr.Coder: the server's code, or one derived
// from the status.
func (e *apiResponseError) ErrorCode() string { return clierr.APICode(e.status, e.code) }

// --- shared types used by reads and social ----------------------------------

type aggregateView struct {
	ReviewID         string              `json:"review_id"`
	Repo             string              `json:"repo"`
	BranchName       string              `json:"branch_name"`
	BaseBranch       string              `json:"base_branch"`
	PositionInStack  int                 `json:"position_in_stack"`
	StackSize        int                 `json:"stack_size"`
	Title            string              `json:"title"`
	Status           string              `json:"status"`
	DefaultMergeKind string              `json:"default_merge_kind"`
	Reviewers        []identityView      `json:"reviewers"`
	Patchsets        []aggregatePatchset `json:"patchsets"`
	Comments         []aggregateComment  `json:"comments"`
	// Origin is "github-pr" for a review that mirrors a GitHub pull
	// request, whose number OriginRef is.
	Origin    string `json:"origin"`
	OriginRef string `json:"origin_ref"`
	// Checks is the required-check state of the latest patchset's tip;
	// nil from servers that predate it.
	Checks *aggregateChecks `json:"checks"`
	// Capabilities (the CI part) and the stack's Manifest say where a
	// contributor's lane stands on CI approval.
	Capabilities reviewclient.CICapabilities `json:"capabilities"`
	Manifest     *manifest.Manifest          `json:"manifest"`
}

// laneCI is the review's CI approval state, as reviewclient reads it.
func (a *aggregateView) laneCI() *reviewclient.ReviewCI {
	ci := &reviewclient.ReviewCI{ReviewID: a.ReviewID, BranchName: a.BranchName, Status: a.Status,
		Capabilities: a.Capabilities, Manifest: a.Manifest}
	for _, ps := range a.Patchsets {
		ci.Patchsets = append(ci.Patchsets, reviewclient.Patchset{Num: ps.Num, TipSHA: ps.TipSHA})
	}
	if a.Checks != nil {
		ci.Checks = &struct {
			State string `json:"state"`
		}{a.Checks.State}
	}
	return ci
}

type aggregateChecks struct {
	State    string `json:"state"`
	Required []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"required"`
}

type identityView struct {
	ULID   string `json:"ulid"`
	Handle string `json:"handle"`
	Name   string `json:"name"`
}

type aggregatePatchset struct {
	Num          int          `json:"num"`
	Kind         string       `json:"kind"`
	BaseSHA      string       `json:"base_sha"`
	TipSHA       string       `json:"tip_sha"`
	CommitSHAs   []string     `json:"commit_shas"`
	CreatedAt    string       `json:"created_at"`
	BranchPushID string       `json:"branch_push_id"`
	PushedBy     identityView `json:"pushed_by"`
}

type aggregateComment struct {
	CommentID string         `json:"comment_id"`
	ParentID  string         `json:"parent_id"`
	Body      string         `json:"body"`
	Author    identityView   `json:"author"`
	Anchor    commentAnchor  `json:"anchor"`
	Display   *commentAnchor `json:"display"`
	Thread    struct {
		Resolved bool `json:"resolved"`
	} `json:"thread"`
}

// commentAnchor is the part of a comment's anchor, or of its display
// position on the viewed patchset, that says where it sits.
type commentAnchor struct {
	Kind      string `json:"kind"`
	Status    string `json:"status"`
	File      string `json:"file"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	Side      string `json:"side"`
}

// --- shared helpers used by multiple concerns -------------------------------

// currentBranch is manifest.CurrentBranch for the process's working
// directory, with review's wording for ErrNoBranch. Called by: runCreate,
// runReorder, runSubmitStack, runRebase, runRebaseStack.
func currentBranch(ctx context.Context) (string, error) {
	wd, err := os.Getwd()
	if err != nil {
		wd = "."
	}
	b, err := manifest.CurrentBranch(ctx, wd)
	if errors.Is(err, manifest.ErrNoBranch) {
		return "", errors.New("not on a branch - pass --branch explicitly")
	}
	return b, err
}
