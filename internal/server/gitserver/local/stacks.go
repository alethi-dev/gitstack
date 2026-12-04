package local

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Stacks is the in-process git side of gitserver.Stacks. Each operation
// takes the repo's lock (repolock) itself, exactly where the app handler
// it replaced took it, and holds it from its first git read through its
// last ref write. It reaches the app only through cb: ApproveLand mid-land,
// ResolveIdentity for the commits it writes on a user's behalf, and
// Publish for the branch moves the app mirrors.
type Stacks struct {
	srv    *Server
	commit config.CommitConfig
	cb     gitserver.Callbacks
	limits config.LimitsConfig
}

// StacksConfig is the server configuration the stack operations use.
type StacksConfig struct {
	// Commit is the server's commit identity and signing setup for the
	// commits a land or server rebase writes.
	Commit config.CommitConfig
	// Limits holds the lane caps an API commit into a lane passes, as a
	// push does; zero caps nothing.
	Limits config.LimitsConfig
}

var _ gitserver.Stacks = (*Stacks)(nil)

// NewStacks returns the stack operations over the repos under root.
func NewStacks(root string, cfg StacksConfig, cb gitserver.Callbacks) *Stacks {
	var opts []Option
	if cb != nil {
		opts = append(opts, WithPublisher(cb))
	}
	return &Stacks{srv: New(root, opts...), commit: cfg.Commit, cb: cb, limits: cfg.Limits}
}

// authorizeStack asks the app whether actor may change the stack key
// (gitserver.Callbacks.AuthorizeStack), behind the HTTP layer's own gate.
func (st *Stacks) authorizeStack(ctx context.Context, repo gitserver.RepoID, actor, key string) *gitserver.StackError {
	if st.cb == nil || actor == "" {
		return nil
	}
	v, err := st.cb.AuthorizeStack(ctx, repo, actor, key)
	if err != nil {
		return internalErr("authorize", err)
	}
	if v.Allow {
		return nil
	}
	return stackErr(403, v.Code, v.Message, nil)
}

// authorizeReviews is authorizeStack for the stacks of the reviews ids,
// read through h. It runs after the operation's catch-up, so a review an
// unrecorded push carried has its record by then. An unknown review is
// left to the operation to refuse; any other failure to read one refuses
// here, so a record that cannot be read never skips the check.
func (st *Stacks) authorizeReviews(ctx context.Context, repo gitserver.RepoID, h *store.Handle, actor string, ids ...string) *gitserver.StackError {
	if st.cb == nil || actor == "" {
		return nil
	}
	for _, id := range ids {
		rev, _, err := h.LoadReview(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return internalErr("authorize", err)
		}
		if e := st.authorizeStack(ctx, repo, actor, rev.BranchName); e != nil {
			return e
		}
	}
	return nil
}

// stackErr builds a refusal.
func stackErr(status int, code, msg string, details map[string]any) *gitserver.StackError {
	return &gitserver.StackError{Status: status, Code: code, Message: msg, Details: details}
}

// internalErr is a 500 refusal classified by code; the message is logged
// by the app, never shown.
//
// Text a review record cannot store (ops.ErrInvalidText), which the
// operations refuse up front (textErr), is a 400 invalid_text here too, so
// a write that reaches the store with it never answers 500.
func internalErr(code string, err error) *gitserver.StackError {
	if errors.Is(err, ops.ErrInvalidText) {
		return stackErr(400, ops.ErrCodeInvalidText, ops.TextRefusal(err), nil)
	}
	if errors.Is(err, store.ErrUnavailable) {
		return &gitserver.StackError{Status: 503, Code: gitserver.CodeReviewStorageUnavailable, Message: err.Error()}
	}
	return &gitserver.StackError{Status: 500, Code: code, Message: err.Error()}
}

// textErr refuses, as 400 invalid_text naming the field, text a review
// record cannot store: a NUL character or text that is not valid UTF-8.
// The operations check what a request would write before they write
// anything, so a refusal leaves nothing half done.
func textErr(fields map[string]string) *gitserver.StackError {
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		check := ops.CheckString(name, fields[name])
		if name == "title" {
			check = ops.CheckTitle(fields[name])
		}
		if err := check; err != nil {
			return stackErr(400, ops.ErrCodeInvalidText, ops.TextRefusal(err), nil)
		}
	}
	return nil
}

// fromLandErr carries a landing engine refusal across unchanged.
func fromLandErr(e *landing.LandErr) *gitserver.StackError {
	return &gitserver.StackError{Status: e.Status, Code: e.Code, Message: e.Msg, Details: e.Details}
}

// landCommitIdentity is the fallback author and committer of the commits a
// land or server rebase writes, as the app has always used.
var landCommitIdentity = gitcmd.Identity{
	AuthorName:     "gitstack-server",
	AuthorEmail:    "server@gitstack",
	CommitterName:  "gitstack-server",
	CommitterEmail: "server@gitstack",
}

// commitOptions is the server's commit identity and signing, with the git
// author overridden to the acting user (the app's ResolveIdentity): a
// revert is the reverting user's. A land overrides it again per review
// (reviewAuthors). The committer stays the server: the user wrote the
// change, the server performed it. actorULID "" is a system actor, whose
// commits carry the server's own identity.
func (st *Stacks) commitOptions(ctx context.Context, actorULID string) (gitcmd.CommitOptions, error) {
	opts, _, err := st.commitAuthor(ctx, actorULID)
	return opts, err
}

// commitAuthor is commitOptions, and the user its commits are authored
// as: actorULID when the app named them, "" when the commits carry the
// server's own identity.
func (st *Stacks) commitAuthor(ctx context.Context, actorULID string) (gitcmd.CommitOptions, string, error) {
	opts := gitcmd.CommitOptions{
		Identity: gitcmd.Identity{
			AuthorName:     st.commit.AuthorName,
			AuthorEmail:    st.commit.AuthorEmail,
			CommitterName:  st.commit.CommitterName,
			CommitterEmail: st.commit.CommitterEmail,
		}.WithFallback(landCommitIdentity),
		Signing: st.commit.Signing,
	}
	// The server's synthetic actors have no user to sign as; their
	// commits carry the server's own identity.
	if actorULID == "" || st.cb == nil || refs.Synthetic(actorULID) {
		return opts, "", nil
	}
	id, err := st.cb.ResolveIdentity(ctx, actorULID)
	if err != nil {
		return opts, "", fmt.Errorf("resolve identity: %w", err)
	}
	if id.Name == "" || id.Email == "" {
		return opts, "", nil
	}
	opts.Identity.AuthorName = id.Name
	opts.Identity.AuthorEmail = id.Email
	return opts, actorULID, nil
}

// reviewAuthors are the authors of the squash lands of reviews, by review
// id: each review's author as the app names them (ResolveIdentity). A
// review by one of the server's synthetic actors, or whose author the app
// cannot name (a deleted account), is left out, and its squash is
// authored as the land's own identity (commitOptions).
func (st *Stacks) reviewAuthors(ctx context.Context, reviews []*store.Review) map[string]landing.Author {
	if st.cb == nil {
		return nil
	}
	authors := map[string]landing.Author{}
	byUser := map[string]landing.Author{}
	for _, rev := range reviews {
		ulid := rev.AuthorULID
		if ulid == "" || refs.Synthetic(ulid) {
			continue
		}
		a, ok := byUser[ulid]
		if !ok {
			id, err := st.cb.ResolveIdentity(ctx, ulid)
			if err != nil {
				log.WarnContext(ctx, "land: review author", "review", rev.ReviewID, "author", ulid, "err", err)
			}
			a = landing.Author{Name: id.Name, Email: id.Email}
			byUser[ulid] = a
		}
		if a.Name != "" && a.Email != "" {
			authors[rev.ReviewID] = a
		}
	}
	return authors
}

// publish hands ev to the app. The in-process app handles it synchronously
// and never fails; a failure is logged and dropped, as the push path does,
// until the network split brings an outbox.
func (st *Stacks) publish(ctx context.Context, ev gitserver.Event) {
	if st.cb == nil {
		return
	}
	if err := st.cb.Publish(ctx, ev); err != nil {
		log.WarnContext(ctx, "publish event", "repo", ev.Header().Repo, "err", err)
	}
}

// publishMoves publishes the branches an operation moved, with cause
// deciding what the app does about them (mirror them, retire stale CI
// requests). It returns the event's id, "" when there is no app to publish
// to.
//
// h is the operation's handle. The app's callbacks run before this returns
// and read the repo's CI requests back through the git side (cirun.Sweep),
// so h is lent to them for the call: their handles are views of it, not a
// second Open inside the operation.
func (st *Stacks) publishMoves(ctx context.Context, h *store.Handle, repo gitserver.RepoID, cause gitserver.Cause, actor string, moves []gitserver.BranchMove) string {
	ev := gitserver.BranchesMoved{
		EventHeader: eventHeader(repo),
		Cause:       cause,
		ActorULID:   actor,
		Moves:       moves,
	}
	lent, end := store.Lend(ctx, h)
	st.publish(lent, ev)
	end()
	if st.cb == nil {
		return ""
	}
	return ev.ID
}

// publishServerCommits tells the app which commits an operation wrote
// authored as a person (gitserver.ServerCommits). Callers publish it before
// the operation's moves, so the app has recorded the commits by the time
// anything kicked by a move counts them.
func (st *Stacks) publishServerCommits(ctx context.Context, repo gitserver.RepoID, commits []gitserver.ServerCommit) {
	if len(commits) == 0 {
		return
	}
	st.publish(ctx, gitserver.ServerCommits{EventHeader: eventHeader(repo), Commits: commits})
}

func eventHeader(repo gitserver.RepoID) gitserver.EventHeader {
	id, err := ulid.New()
	if err != nil {
		id = fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return gitserver.EventHeader{ID: id, Repo: repo, At: time.Now().UTC()}
}
