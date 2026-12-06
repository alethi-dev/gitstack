// Package cievents queues the builds a ref move starts on a repo's CI
// integrations (docs/design/2026-10-03-connectors.md, CI without GitHub
// Actions, item 1): main, the base branch's new tip after every land.
// Pushes to other branches and tags run only the checks policy.star's
// push(p) names; the retired [ci] table no longer starts builds.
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
	// Settings reads the landing policy from the base branch, and Reads
	// the repo, for what a push asks of the policy.
	Settings gitserver.Settings
	Reads    gitserver.Reads
	// Wake, when set, is told a request was queued, so the delivery job
	// runs now rather than at its next interval.
	Wake func()
}

// CIRefsMoved implements gitcallbacks.CIEvents: the main build of a land's
// new base tip.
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
	}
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
