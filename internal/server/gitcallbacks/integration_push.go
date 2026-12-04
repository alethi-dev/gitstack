package gitcallbacks

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
)

// A push by an integration's token (docs/design/2026-10-03-connectors.md,
// CI without GitHub Actions, item 3): its pusher is
// gitserver.IntegrationActorPrefix + the integration's id, and what it may
// write is its token's scopes, in the integration's own repo only:
//
//   - tags: create a tag; never move or delete one;
//   - branches: create or move a branch one of the token's patterns
//     matches; never the base branch, a stack branch, or a delete.
//
// Anything else (a manifest, a lane, a note) is refused. After these
// rules the push passes the namespace's plan gates like any owner push.

const zeroRef = "0000000000000000000000000000000000000000"

// integrationPushAccess decides a push by integration id's token: nil
// when its scopes allow every ref, else the refusal.
func (c *Callbacks) integrationPushAccess(ctx context.Context, ns, name string, req gitserver.PushAuthorization, id string) *gitserver.Verdict {
	if c.d.Integrations == nil || c.d.Repos == nil {
		return refuse("push_refused", "remote: error: integration pushes are not enabled on this server\n")
	}
	rec, ok := c.d.Repos.Get(ctx, ns, name)
	if !ok || rec == nil {
		return refuse("push_refused", "remote: error: the repository could not be read; retry in a moment\n")
	}
	in, found, err := c.d.Integrations.Get(ctx, id)
	if err != nil {
		return refuse("push_refused", "remote: error: the integration could not be read; retry in a moment\n")
	}
	if !found || in.RepoID != rec.ID {
		return refuse("push_refused", "remote: error: this token does not belong to "+ns+"/"+name+"\n")
	}
	tok, found, err := c.d.Integrations.TokenOf(ctx, id, integrations.TokenFetch)
	if err != nil || !found {
		return refuse("push_refused", "remote: error: the integration's token could not be read; retry in a moment\n")
	}
	for _, u := range req.Updates {
		if msg := integrationRefRule(tok, rec.BaseBranch(), req.StackBranches, u); msg != "" {
			return refuse("token_scope", "remote: error: "+msg+"\n")
		}
	}
	return nil
}

// integrationRefRule is why tok may not make update u, "" when it may.
func integrationRefRule(tok integrations.Token, base string, stacks []string, u gitserver.RefUpdate) string {
	if tag, ok := strings.CutPrefix(u.Ref, "refs/tags/"); ok {
		switch {
		case !tok.Has(integrations.ScopeTags):
			return "this token may not create tags (it lacks the tags scope)"
		case u.Old != zeroRef || u.New == zeroRef:
			return fmt.Sprintf("a token only creates tags; %s exists or is being deleted", tag)
		}
		return ""
	}
	if branch, ok := strings.CutPrefix(u.Ref, "refs/heads/"); ok {
		switch {
		case !tok.Has(integrations.ScopeBranches):
			return "this token may not push branches (it lacks the branches scope)"
		case branch == base:
			return base + " moves only through a land"
		case slices.Contains(stacks, branch):
			return branch + " carries a stack of reviews; a token never pushes it"
		case u.New == zeroRef:
			return "a token never deletes a branch"
		case !tok.MayPushBranch(branch):
			return fmt.Sprintf("this token may push only branches matching %s", strings.Join(tok.Branches, ", "))
		}
		return ""
	}
	return "a token may push only tags and branches, not " + u.Ref
}
