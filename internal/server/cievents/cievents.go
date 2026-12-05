// Package cievents queues the builds a ref move starts on a repo's CI
// integrations (docs/design/2026-10-03-connectors.md, CI without GitHub
// Actions, item 1). Besides a review's tip, which a land, Run checks or gs
// review ci asks for, every CI integration builds:
//
//   - main: the base branch's new tip after every land;
//   - push: a push to a branch the policy's [ci] branches match, never the
//     base branch or a stack branch;
//   - tag: a new tag the policy's [ci] tags match.
//
// Each is a ci_build_requests row (package cirequests), written while the
// operation that moved the ref publishes its BranchesMoved, before anything
// is sent; httpapi's ci-deliver job delivers it.
package cievents

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// ActorPrefix starts the actor of what an integration's token does (a
// push, a comment): "integration:<integration id>".
const ActorPrefix = gitserver.IntegrationActorPrefix

// Integration is the integration actor acts for, "" for a person.
func Integration(actor string) string {
	id, ok := strings.CutPrefix(actor, ActorPrefix)
	if !ok {
		return ""
	}
	return id
}

const zeroCommit = "0000000000000000000000000000000000000000"

// Queue writes build requests for moved refs.
type Queue struct {
	Integrations *integrations.Store
	Requests     *cirequests.Store
	// Settings reads the landing policy from the base branch.
	Settings gitserver.Settings
	// Reads peels an annotated tag to the commit it names, which a tag
	// build builds; nil builds a tag's object as pushed.
	Reads gitserver.Reads
	// Wake, when set, is told a request was queued, so the delivery job
	// runs now rather than at its next interval.
	Wake func()
}

// CIRefsMoved implements gitcallbacks.CIEvents: the main build of a land's
// new base tip, and the push and tag builds the base branch's [ci] table
// asks for. A branch push made by an integration's token never builds on
// that same integration, so a job that pushes a branch cannot start itself
// again; a tag is created once, so tags cannot loop.
func (q *Queue) CIRefsMoved(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved) {
	// An archived repo starts no CI.
	if q == nil || q.Requests == nil || q.Integrations == nil || rec.Archived() {
		return
	}
	base := rec.BaseBranch()
	switch e.Cause {
	case gitserver.CauseLand:
		for _, m := range e.Moves {
			if m.Branch == base && m.New != "" && m.New != zeroCommit {
				q.Enqueue(ctx, rec, cirequests.Request{Event: cirequests.EventMain, Ref: "refs/heads/" + base, SHA: m.New}, "")
			}
		}
	case gitserver.CausePush:
		q.pushBuilds(ctx, rec, e)
	}
}

// pushBuilds queues the push and tag builds of one push.
func (q *Queue) pushBuilds(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved) {
	type move struct{ ref, name, sha string }
	var branches, tags []move
	for _, m := range e.Moves {
		if m.New != zeroCommit && m.Branch != rec.BaseBranch() && !e.StackPush {
			branches = append(branches, move{"refs/heads/" + m.Branch, m.Branch, m.New})
		}
	}
	// A tag builds once, when it is created (main's tag model: a tag
	// never moves, and a deleted one builds nothing). Its object is the
	// commit for a lightweight tag, or the tag object for an annotated one,
	// which peels to its commit.
	for _, t := range e.Tags {
		if t.Old == "" && t.New != "" {
			tags = append(tags, move{"refs/tags/" + t.Name, t.Name, q.tagCommit(ctx, rec, t)})
		}
	}
	if len(branches) == 0 && len(tags) == 0 || q.Settings == nil {
		return
	}
	files, err := q.Settings.ReadConfig(ctx, rec.RepoID(), "refs/heads/"+rec.BaseBranch(), reviewpolicy.ConfigPaths)
	if err != nil {
		log.WarnContext(ctx, "ci: read the landing policy", "repo", rec.QualifiedName(), "err", err)
		return
	}
	f, err := reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], files[checkpolicy.ConfigPath], &rec)
	if err != nil {
		log.WarnContext(ctx, "ci: read the landing policy", "repo", rec.QualifiedName(), "err", err)
		return
	}
	skip := Integration(e.ActorULID)
	for _, b := range branches {
		if f.CIBuildsBranch(b.name) {
			q.Enqueue(ctx, rec, cirequests.Request{Event: cirequests.EventPush, Ref: b.ref, SHA: b.sha}, skip)
		}
	}
	for _, t := range tags {
		if f.CIBuildsTag(t.name) {
			q.Enqueue(ctx, rec, cirequests.Request{Event: cirequests.EventTag, Ref: t.ref, SHA: t.sha}, "")
		}
	}
}

// tagCommit is the commit t names: its object when that is a commit, else
// what the tag peels to.
func (q *Queue) tagCommit(ctx context.Context, rec registry.Repo, t gitserver.TagMove) string {
	if q.Reads == nil {
		return t.New
	}
	rev, err := q.Reads.ResolveRev(ctx, rec.RepoID(), "refs/tags/"+t.Name)
	if err != nil || rev.SHA == "" {
		log.WarnContext(ctx, "ci: peel a tag", "repo", rec.QualifiedName(), "tag", t.Name, "err", err)
		return t.New
	}
	return rev.SHA
}

// Enqueue queues r on every active CI integration of rec but skip, and
// wakes the delivery job.
func (q *Queue) Enqueue(ctx context.Context, rec registry.Repo, r cirequests.Request, skip string) {
	if rec.CIIntegrations == 0 || rec.Archived() {
		return
	}
	ints, err := q.Integrations.ForRepo(ctx, rec.ID)
	if err != nil {
		log.WarnContext(ctx, "ci: list integrations", "repo", rec.QualifiedName(), "err", err)
		return
	}
	queued := false
	for _, in := range ints {
		// A GitHub builder is asked only for checks (a check request);
		// GitHub Actions builds these events through the mirror.
		if in.Job != integrations.JobCI || in.Status != integrations.StatusActive || in.ID == skip || in.Kind == checks.KindGitHub {
			continue
		}
		r.RepoID, r.IntegrationID = rec.ID, in.ID
		if _, _, err := q.Requests.Enqueue(ctx, r); err != nil {
			log.WarnContext(ctx, "ci: queue a build", "repo", rec.QualifiedName(), "integration", in.ID, "event", r.Event, "err", err)
			continue
		}
		queued = true
	}
	if queued && q.Wake != nil {
		q.Wake()
	}
}
