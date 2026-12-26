package gitcallbacks

import (
	"context"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// A push with a scoped token (docs/design/2026-12-24-scoped-tokens.md):
// its pusher is the token's user, and PushAuthorization.TokenID names the
// token. Before the user's own access check (refAccess), the token's
// rule decides each ref:
//
//   - refs/heads/<b> and refs/gitstack/branches/<b>/manifest are allowed
//     when one of the token's patterns matches <b> and <b> is not the
//     repo's base branch: created, moved, force-moved or deleted;
//   - everything else is refused: other branches, the base branch, tags,
//     lanes, notes, any other refs/gitstack/* ref.
//
// Every refusal's message starts with the machine tag scopedRefusalTag,
// which gs reads to explain it.

// scopedRefusalTag starts the first line of a scoped token's push refusal,
// as gs-plan-readonly: starts a read-only namespace's. No "remote: "
// prefix: git adds one per line when it relays the hook's stderr.
const scopedRefusalTag = "gs-token-scope: "

// scopedPushAccess decides a push made with the scoped token req.TokenID:
// nil when the token may make every ref update, else the refusal.
func (c *Callbacks) scopedPushAccess(ctx context.Context, ns, name string, req gitserver.PushAuthorization) *gitserver.Verdict {
	repo := ns + "/" + name
	if c.d.ScopedTokens == nil || c.d.Repos == nil {
		return refuse("token_scope", scopedRefusalTag+"scoped tokens are not enabled on this server\n")
	}
	tok, found, err := c.d.ScopedTokens.Get(ctx, req.TokenID)
	if err != nil {
		return refuse("push_refused", "remote: error: the token could not be read; retry in a moment\n")
	}
	switch {
	case !found:
		return refuse("token_scope", scopedRefusalTag+"this token was revoked\n")
	case tok.UserULID != req.PusherULID:
		return refuse("token_scope", scopedRefusalTag+"this token does not belong to the pusher\n")
	case tok.Expired(time.Now()):
		return refuse("token_expired", scopedRefusalTag+"this token expired on "+tok.Expires().Format("2006-01-02")+"\n")
	}
	rec, ok := c.d.Repos.Get(ctx, ns, name)
	if !ok || rec == nil {
		return refuse("push_refused", "remote: error: the repository could not be read; retry in a moment\n")
	}
	if rec.ID == "" || rec.ID != tok.RepoID {
		return refuse("token_scope", scopedRefusalTag+"this token does not reach "+repo+"\n")
	}
	if !tok.Has(scopedtokens.ScopePush) {
		return refuse("token_scope", scopedRefusalTag+"this token may only read "+repo+"\n")
	}
	for _, u := range req.Updates {
		if msg := scopedRefRule(tok, repo, rec.BaseBranch(), u); msg != "" {
			return refuse("token_scope", scopedRefusalTag+msg+"\n")
		}
	}
	return nil
}

// scopedRefRule is why tok may not make update u on repo, whose base
// branch is base; "" when it may. The ref is read with stackref.ParseRef,
// never by its prefix alone, so a manifest is judged by the branch it
// belongs to.
func scopedRefRule(tok scopedtokens.Token, repo, base string, u gitserver.RefUpdate) string {
	allowed := "this token may push only " + strings.Join(tok.Branches, ", ") + " on " + repo
	st, _, ok, err := stackref.ParseRef(u.Ref)
	switch {
	case !ok || err != nil || st.IsLane():
		return allowed + ", not " + u.Ref
	case st.Branch == base:
		return allowed + ", not " + base + " (the base branch, which changes only through a land)"
	case !tok.MatchesBranch(st.Branch):
		return allowed + ", not " + st.Branch
	}
	return ""
}

// auditScopedPush records what a push made with a scoped token moved,
// with the token's id, as integration pushes are recorded.
func (c *Callbacks) auditScopedPush(e gitserver.BranchesMoved) {
	if c.d.Audit == nil || e.ActorToken == "" {
		return
	}
	// Every ref the push updated, as "<ref> <old> <new>", manifests and
	// deletes (an all-zero new id) included.
	refsMoved := []string{}
	for _, u := range e.TokenUpdates {
		refsMoved = append(refsMoved, u.Ref+" "+u.Old+" "+u.New)
	}
	if err := c.d.Audit.Write(context.Background(), adminstate.AuditRecord{
		ActorULID: e.ActorULID, Action: "token.push", TargetType: "scoped_token", TargetID: e.ActorToken,
		Args: map[string]any{"repo": e.Repo.String(), "repo_id": e.Repo.ID, "refs": refsMoved, "stack": e.StackPush},
	}); err != nil {
		log.Warn("audit a scoped token's push", "repo", e.Repo.String(), "err", err)
	}
}
