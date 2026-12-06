// Package connect is the seam between GitStack's core and the outside
// services it talks to (docs/design/2026-10-03-connectors.md). An area gets
// an interface here once two implementations ship. CI is the first: GitHub
// Actions (connect/githubactions) and Buildkite (connect/buildkite).
// Issue trackers are the second (Tracker, tracker.go): GitHub
// (connect/githubissues) now, GitStack's own next, and every tracker runs
// the same cases in connect/trackertest.
//
// Each CI service is code that implements CI, reviewed and shipped like
// any other change. Users never write request templates, URLs or payload
// mappings: a connector sends its credentials only to its own service's
// fixed host, checks its service's own signature on what comes back, and
// maps its service's states to checks.Outcome once, in tested code.
package connect

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// CI is one CI service. Core calls only this: the land gate asks for the
// checks it is missing (Request), results come back through Webhook,
// Poll recovers the deliveries that never came, and Cancel stops a build
// no one needs any more.
type CI interface {
	// Kind is the connector's stable name ("github", "buildkite"), the
	// prefix a pinned policy name uses and the kind of its integrations.
	Kind() string
	// Label is the service's name as people read it ("Buildkite").
	Label() string
	// Setup is the fields the connect form asks for.
	Setup() []Field
	// Validate checks settings and secrets with the service before
	// anything is saved, and returns what the integration stores: its
	// normalized settings and its remote id (the service's name for what
	// it points at).
	Validate(ctx context.Context, settings, secrets map[string]string) (Validated, error)
	// CheckNames is the checks the integration reports, nil when it
	// cannot say in advance (GitHub Actions: the workflows decide). A name
	// ending in "/*" covers every name under it (Buildkite's
	// "<pipeline>/*", one check per keyed step). The land gate asks an
	// integration to build a tip only for a missing required check it
	// reports.
	CheckNames(in Integration) []string
	// Request asks the service to build one commit. It must be safe to
	// call twice for the same tip: it finds an existing run first.
	Request(ctx context.Context, in Integration, tip Tip) (Run, error)
	// Webhook verifies one inbound delivery and turns it into check
	// updates. in comes from the URL the delivery was sent to and the
	// secret that verified it, never from the payload.
	Webhook(ctx context.Context, in Integration, r *http.Request) ([]CheckUpdate, error)
	// Poll reads a run's current state, for deliveries that never came.
	Poll(ctx context.Context, in Integration, run Run) ([]CheckUpdate, error)
	// Rerun asks the service to run run's check again: only its failed
	// parts with failedOnly (GitHub Actions' failed jobs, Buildkite's
	// failed jobs), else all of it. It answers the run the service started
	// or restarted, which is running. Auto-revert asks before it reverts
	// a red land, and Run checks and gs review ci ask for a tip whose
	// newest run failed or was cancelled.
	Rerun(ctx context.Context, in Integration, run Run, failedOnly bool) (Run, error)
	// RequestChecks sends one check request to the builder: the checks
	// req lists, on req.Target (docs/design/2026-12-05-policy-star-checks.md,
	// Request and result). Like Request it must be safe to call twice for
	// the same request: it finds the run req started first. The run's
	// results come back carrying req.ID (CheckUpdate.Request).
	RequestChecks(ctx context.Context, in Integration, req CheckRequest) (Run, error)
	// CancelChecks asks the builder to stop what req started; run is what
	// RequestChecks answered (its ExternalID may be ""), and req.Delivery
	// is the cancel's own delivery id. A run that already finished is no
	// error: there is nothing to stop.
	CancelChecks(ctx context.Context, in Integration, req CheckRequest, run Run) error
	// Cancel stops run, a build GitStack started, and answers it as it
	// stands after (Outcome cancelled while it stops, when the service
	// says so at once). A run that already finished is ErrNotRunning:
	// there is nothing to stop. A connector never cancels a run GitStack
	// did not start. Cancel checks (a review's) and a newer main build
	// (a superseded one) ask.
	Cancel(ctx context.Context, in Integration, run Run) (Run, error)
}

// SetupReader is a connector that can tell a check that failed only while
// setting up (installing tools, starting services) from a real failure,
// for auto-revert (internal/server/autorevert/setup.go). FailedInSetup
// reports true only when every failed part of run's check positively says
// so; anything it does not recognize is a real failure. A run it can't
// read for good (no such build, not one GitStack started) is an *Error,
// which the caller counts as a real failure too.
type SetupReader interface {
	FailedInSetup(ctx context.Context, in Integration, run Run) (bool, error)
}

// Field is one setting the connect form asks for.
type Field struct {
	// Key is the setting's name in Integration.Settings, or in
	// Integration.Secrets when Secret.
	Key   string
	Label string
	// Help is one short line under the field.
	Help        string
	Placeholder string
	// Secret: the value is sealed with the integration's secrets and never
	// shown again.
	Secret bool
}

// Validated is what Validate accepted.
type Validated struct {
	Settings map[string]string
	RemoteID string
}

// RemoteNamer is a connector whose remote id is not fit to show everyone
// who reads the repo: a webhook's is its URL, whose path or query may
// carry a secret. RemoteName is what names the integration for people
// instead (in a comment's author, a land refusal, an error); the owner's
// settings page still shows the remote id.
type RemoteNamer interface {
	RemoteName(remoteID string) string
}

// Integration is what a connector needs of one integration: its repo, its
// settings and its opened secrets.
type Integration struct {
	ID   string
	Kind string
	Repo registry.Repo
	// Settings are the connect form's plain fields.
	Settings map[string]string
	// Secrets are the sealed ones, opened, plus WebhookSecret.
	Secrets map[string]string
}

// WebhookSecret is the Secrets key of the signing secret GitStack makes
// for each integration's webhook and shows the owner to give the service.
const WebhookSecret = "webhook_secret"

// Tip is a commit to build and what the service shows about it.
type Tip struct {
	SHA string
	// Event is why it builds: "review" (a review's tip), "main" (the base
	// branch after a land), "push" (a branch the policy's [ci] branches
	// match) or "tag" (a new tag [ci] tags match). "" is review.
	Event string
	// Ref is the full ref the event is about: the review's or pushed
	// branch, the base branch, or refs/tags/<tag>.
	Ref string
	// Delivery is the request's id, the same on every attempt, so a
	// builder can tell a retry from a new request.
	Delivery string
	// Branch is the branch the service records the build on: the
	// review's or pushed branch, the base branch, or the tag's name.
	Branch   string
	ReviewID string
	Title    string
	// AuthorName and AuthorEmail are the review author's, "" when
	// unknown.
	AuthorName, AuthorEmail string
	// Stack is the stack the review is in: its branch.
	Stack string
}

// Check request targets (CheckRequest.Target.Kind): the tip at a stack's
// ready line (batch checks), one review's range (per-review checks), or a
// ref update push(p) covers.
const (
	TargetBatch  = "batch"
	TargetReview = "review"
	TargetPush   = "push"
)

// ValidTarget reports whether kind is a check request target.
func ValidTarget(kind string) bool {
	return kind == TargetBatch || kind == TargetReview || kind == TargetPush
}

// Check request events: a request's send, and its cancel.
const (
	EventChecks = "checks"
	EventCancel = "cancel"
)

// Limits on a check request and the results that answer it
// (docs/design/2026-12-05-policy-star-checks.md, Timeouts and limits).
const (
	MaxRequestChecks = 100
	MaxCheckLabels   = 20
	MaxLabelBytes    = 40
)

// CheckSpec is one check a request asks for, with the labels it may
// report; any other label is dropped.
type CheckSpec struct {
	Name   string   `json:"name"`
	Labels []string `json:"labels"`
}

// Target is what a check request asks a builder to check.
type Target struct {
	// Kind is TargetBatch, TargetReview or TargetPush.
	Kind string `json:"kind"`
	// Review and Base are a per-review target's review and the commit
	// its range starts from (base..SHA).
	Review string `json:"review,omitempty"`
	Base   string `json:"base,omitempty"`
	SHA    string `json:"sha"`
	// Stack is the stack's branch, for batch and review targets.
	Stack string `json:"stack,omitempty"`
	// Ref and Before are a push target's ref and old commit.
	Ref    string `json:"ref,omitempty"`
	Before string `json:"before,omitempty"`
}

// CheckRequest is one request to one builder.
type CheckRequest struct {
	// ID is the request's id (a ULID), which every result answering it
	// names.
	ID string
	// Delivery is this send's id, the same on every attempt; a cancel has
	// its own.
	Delivery string
	Target   Target
	Checks   []CheckSpec
	// Deadline is when a listed check that has not reported is an error.
	Deadline time.Time
	// Branch is the branch the service records the run on (Buildkite;
	// GitHub dispatches on the request's own branch instead,
	// githubapp.CheckRequestBranch). The run builds Target.SHA either way.
	Branch string
	// RunBranch, when set, is the branch a GitHub builder dispatches on in
	// place of the request's own: the repo's default branch, for a push of
	// it that GitHub's copy holds at Target.SHA. The caller decides.
	RunBranch string
	// Title and AuthorName are what the service shows about it, "" when
	// unknown.
	Title, AuthorName string
}

// CheckNames is the names of the checks req lists, in order.
func (req CheckRequest) CheckNames() []string {
	out := make([]string, 0, len(req.Checks))
	for _, c := range req.Checks {
		out = append(out, c.Name)
	}
	return out
}

// Run is one build on the service.
type Run struct {
	// ExternalID is the service's id for the run (a Buildkite build
	// number), what Poll reads it by.
	ExternalID string
	URL        string
	// CheckName and Outcome are the check the run reports and its state
	// when Request answered.
	CheckName string
	Outcome   checks.Outcome
	// Existing: Request found a run for the tip and started nothing.
	Existing bool
	// CommitSHA is the commit the run builds, and Ref the ref it builds
	// it for, when known.
	CommitSHA string
	Ref       string
	// StartedAt and CompletedAt are RFC 3339, "" when not yet.
	StartedAt, CompletedAt string
	// UpdatedAt orders this state of the run against the service's later
	// reports of it (CheckUpdate.UpdatedAt), on the service's own clock;
	// "" is now.
	UpdatedAt string
}

// CheckUpdate is a check's state on a commit as the service reported it.
type CheckUpdate struct {
	CommitSHA   string
	CheckName   string
	Outcome     checks.Outcome
	URL         string
	ExternalID  string
	StartedAt   string
	CompletedAt string
	// UpdatedAt orders reports of one check (RFC 3339); "" is now.
	UpdatedAt string
	// Request is the check request the run answers (RequestChecks), ""
	// for a run GitStack did not start with one; RequestCheck is the
	// listed check this update reports, "" for none.
	Request, RequestCheck string
}

// ErrUnsupported: the connector does not do this (GitHub Actions results
// arrive through the GitHub App's own webhook, not Webhook).
var ErrUnsupported = errors.New("connect: not supported by this connector")

// ErrNotRunning: Cancel found the run finished, so it stopped nothing.
var ErrNotRunning = errors.New("connect: the run is not running")

// ErrSignature is an inbound delivery whose signature does not verify, or
// whose timestamp is outside the window.
var ErrSignature = errors.New("connect: delivery signature does not verify")

// Error is a refusal from the service, with what to tell the person.
type Error struct {
	// Message says what went wrong, in words for the person who set the
	// integration up.
	Message string
	// Broken: the service refused the integration's credentials, so it
	// stays broken until someone connects it again.
	Broken bool
	// Field names the setup field at fault, "" for none.
	Field string
}

func (e *Error) Error() string { return e.Message }

// Registry is the connectors a server runs, by kind.
type Registry map[string]CI

// Get is the connector of kind, false when the server has none.
func (r Registry) Get(kind string) (CI, bool) {
	c, ok := r[kind]
	return c, ok && c != nil
}
