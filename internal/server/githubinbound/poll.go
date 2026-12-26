package githubinbound

import (
	"context"
	"errors"
	"sort"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// IssueProvider is the subset of githubapp.Provider the poller needs (issues,
// CI checks, and pull-request reconciliation).
type IssueProvider interface {
	ListIssues(ctx context.Context, link registry.GitHubLink, since string) ([]githubapp.GitHubIssue, error)
	ListChecksForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]githubapp.GitHubCheck, error)
	ListStatusesForRef(ctx context.Context, link registry.GitHubLink, ref string) ([]githubapp.GitHubCheck, error)
	ListPullRequests(ctx context.Context, link registry.GitHubLink, since string) ([]githubapp.GitHubPullRequest, error)
	ListPRReviews(ctx context.Context, link registry.GitHubLink, prNumber int) ([]githubapp.GitHubPRReview, error)
	ListPRReviewComments(ctx context.Context, link registry.GitHubLink, prNumber int) ([]githubapp.GitHubPRReviewComment, error)
}

type Poller struct {
	prov        IssueProvider
	store       Store
	materialize func(ctx context.Context, ns, name string, number int) error
	branchSync  func(ctx context.Context, rec registry.Repo, full bool) error
	checkChange func(ctx context.Context, rec registry.Repo, commitSHAs []string)
	backfill    *BackfillCounter
}

func NewPoller(prov IssueProvider, store Store) *Poller {
	return &Poller{prov: prov, store: store}
}

// WithBackfillCounter attaches the counter the reconcile backstop increments
// whenever it lands a terminal check the webhook path missed. Nil-safe: a
// Poller without one still reconciles, it just does not count. The serve node
// wires it so the count surfaces in the server_health emitter.
func (p *Poller) WithBackfillCounter(c *BackfillCounter) *Poller {
	p.backfill = c
	return p
}

// BackfillTotal is the running number of reconcile backfills observed since
// process start, read by the server_health collector. Nil-safe.
func (p *Poller) BackfillTotal() uint64 {
	return p.backfill.Load()
}

// WithMaterializer attaches a nil-safe PR materializer used by the backfill
// path so an imported repo's open PRs project synthetic reviews. The HTTP
// wiring sets this once the Materializer exists.
func (p *Poller) WithMaterializer(materialize func(ctx context.Context, ns, name string, number int) error) *Poller {
	p.materialize = materialize
	return p
}

// WithBranchSync attaches a nil-safe callback that advances the bare repo's
// branches from GitHub. It runs at the end of Sync and Resync so a branch that
// drifted (a dropped push webhook, a stale import, a branch pushed with no PR
// opened against it) self-heals on the poll cycle, complementing the
// real-time push handler. full is set for Resync, an operator's repair, which
// must skip nothing. The HTTP wiring sets it.
func (p *Poller) WithBranchSync(fn func(ctx context.Context, rec registry.Repo, full bool) error) *Poller {
	p.branchSync = fn
	return p
}

// WithCheckChange attaches a nil-safe callback SyncChecksForRef calls with the
// commits whose check rows it inserted or moved (status, conclusion, or
// details link), so open pages can hear what the backstop changed. A cycle
// that re-pulls the same state calls nothing. The HTTP wiring sets it.
func (p *Poller) WithCheckChange(fn func(ctx context.Context, rec registry.Repo, commitSHAs []string)) *Poller {
	p.checkChange = fn
	return p
}

// issueLabels converts the provider's labels to the projection's.
func issueLabels(in []githubapp.GitHubLabel) []Label {
	if len(in) == 0 {
		return nil
	}
	out := make([]Label, 0, len(in))
	for _, l := range in {
		out = append(out, Label{Name: l.Name, Color: l.Color})
	}
	return out
}

// SyncIssues reconciles the local issue projection for one repo and returns the
// number of issues upserted. Because the list is watermark-incremental, that
// count is the repo's recent issue activity: zero means nothing changed since
// the last sync, which the reconcile scheduler uses to back off a quiet repo.
// A full re-list forced to fill in label colors (labelColorsMissing) still
// counts only issues updated past the stored watermark, so it does not read
// as activity.
func (p *Poller) SyncIssues(ctx context.Context, rec registry.Repo) (int, error) {
	if !rec.GitHubLink.Configured() {
		return 0, nil
	}
	since, err := p.store.MaxIssueUpdatedAt(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return 0, err
	}
	watermark := since
	if since != "" && p.labelColorsMissing(ctx, rec) {
		since = ""
	}
	issues, err := p.prov.ListIssues(ctx, rec.GitHubLink, since)
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, gi := range issues {
		if gi.IsPullRequest {
			continue
		}
		in := Issue{
			Namespace: rec.Namespace, Name: rec.Name, Number: gi.Number, GitHubID: gi.ID,
			Title: gi.Title, Body: gi.Body, State: gi.State, StateReason: gi.StateReason,
			AuthorLogin:     gi.AuthorLogin,
			AuthorAvatarURL: gi.AuthorAvatarURL, Labels: issueLabels(gi.Labels), CommentsCount: gi.CommentsCount,
			HTMLURL: gi.HTMLURL, CreatedAt: gi.CreatedAt, UpdatedAt: gi.UpdatedAt, ClosedAt: gi.ClosedAt,
		}
		if in.State == "" {
			in.State = "open"
		}
		if err := p.store.UpsertIssue(ctx, in); err != nil {
			return changed, err
		}
		if watermark == "" || gi.UpdatedAt > watermark {
			changed++
		}
	}
	return changed, nil
}

// LabelColorFiller is a Store that can tell whether a repo's issues still
// hold labels stored before label colors were kept.
type LabelColorFiller interface {
	IssueLabelsMissingColor(ctx context.Context, ns, name string) (bool, error)
}

// labelColorsMissing reports whether the repo's issues still hold labels
// stored before colors were kept. The incremental sync never lists an
// issue GitHub has not changed since, so such labels stayed grey; one full
// sync stores their colors (GitHub always sends a label's color), after
// which this answers false and syncs are incremental again.
func (p *Poller) labelColorsMissing(ctx context.Context, rec registry.Repo) bool {
	f, ok := p.store.(LabelColorFiller)
	if !ok {
		return false
	}
	missing, err := f.IssueLabelsMissingColor(ctx, rec.Namespace, rec.Name)
	if err != nil {
		log.WarnContext(ctx, "github issues: label color check failed", "repo", rec.QualifiedName(), "err", err)
		return false
	}
	return missing
}

// SyncChecksForRef re-derives one ref's CI state from GitHub truth and upserts
// it, backstopping dropped webhooks. It reconciles BOTH surfaces GitHub exposes
// for a commit: check-runs (GitHub Actions and Checks-API apps) and commit
// statuses (the older statuses API, e.g. external CI). The webhook path ingests
// both, so the backstop must too, or a status left pending by a dropped delivery
// would never self-heal (check-runs alone never mention it).
func (p *Poller) SyncChecksForRef(ctx context.Context, rec registry.Repo, ref string) error {
	if !rec.GitHubLink.Configured() || ref == "" {
		return nil
	}
	checks, err := p.prov.ListChecksForRef(ctx, rec.GitHubLink, ref)
	if err != nil {
		return err
	}
	statuses, serr := p.prov.ListStatusesForRef(ctx, rec.GitHubLink, ref)
	// Upsert every surface we fetched cleanly, even if the other errored; the
	// status error is surfaced but must not drop the check-run reconciliation.
	changed := map[string]bool{}
	uerr := p.upsertChecks(ctx, rec, checks, changed)
	if serr == nil {
		if e := p.upsertChecks(ctx, rec, statuses, changed); e != nil {
			uerr = errors.Join(uerr, e)
		}
	}
	if len(changed) > 0 && p.checkChange != nil {
		shas := make([]string, 0, len(changed))
		for sha := range changed {
			shas = append(shas, sha)
		}
		sort.Strings(shas)
		p.checkChange(ctx, rec, shas)
	}
	// Prune orphans only when BOTH surfaces were fetched and upserted cleanly.
	// The prune keep-set is the union of check-runs and statuses GitHub still
	// reports; pruning on a partial fetch could delete a live row whose source
	// errored this cycle. gh_checks is unique on (commit, check_name) across
	// kinds, so a single name keep-set is authoritative for both.
	if serr == nil && uerr == nil {
		if perr := p.pruneOrphanChecks(ctx, rec, checks, statuses); perr != nil {
			uerr = errors.Join(uerr, perr)
		}
	}
	return errors.Join(uerr, serr)
}

// pruneOrphanChecks deletes local rows for each fetched commit whose check_name
// GitHub no longer reports across check-runs and statuses. It closes the gap the
// upsert-by-name path leaves: a check that was renamed or removed (so GitHub
// stops returning its old name) can never be overwritten and would otherwise
// linger, e.g. a stale pending row pinning the tip as forever-pending.
func (p *Poller) pruneOrphanChecks(ctx context.Context, rec registry.Repo, sets ...[]githubapp.GitHubCheck) error {
	keep := map[string]map[string]bool{} // commitSHA -> names GitHub still reports
	for _, set := range sets {
		for _, gc := range set {
			if gc.CommitSHA == "" || gc.CheckName == "" {
				continue
			}
			names := keep[gc.CommitSHA]
			if names == nil {
				names = map[string]bool{}
				keep[gc.CommitSHA] = names
			}
			names[gc.CheckName] = true
		}
	}
	var errs []error
	for sha, names := range keep {
		want := make([]string, 0, len(names))
		for n := range names {
			want = append(want, n)
		}
		if err := p.store.PruneChecksNotIn(ctx, rec.Namespace, rec.Name, sha, want); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// upsertChecks writes each fetched check/status into the local projection,
// skipping rows GitHub returned without a commit SHA or name. Before each write
// it reads the local row, to note whether this is a backfill -- a terminal
// result the webhook path missed -- so the miss rate is measurable
// (noteBackfill), and to mark the commit in changed (nil-safe) when the write
// inserts or moves the row.
func (p *Poller) upsertChecks(ctx context.Context, rec registry.Repo, checks []githubapp.GitHubCheck, changed map[string]bool) error {
	for _, gc := range checks {
		if gc.CommitSHA == "" || gc.CheckName == "" {
			continue
		}
		in := Check{
			Namespace: rec.Namespace, Name: rec.Name, CommitSHA: gc.CommitSHA, CheckName: gc.CheckName,
			GitHubID: gc.ID, Kind: gc.Kind, Status: gc.Status, Conclusion: gc.Conclusion,
			DetailsURL: gc.DetailsURL, StartedAt: gc.StartedAt, CompletedAt: gc.CompletedAt, UpdatedAt: gc.UpdatedAt,
			FromFork: gc.FromFork,
		}
		prev, found, err := p.store.GetCheck(ctx, rec.Namespace, rec.Name, in.CommitSHA, in.CheckName)
		if err != nil {
			log.WarnContext(ctx, "github inbound: check precheck read failed",
				"repo", rec.QualifiedName(), "check", in.CheckName, "err", err)
		} else {
			p.noteBackfill(ctx, rec, in, prev, found)
		}
		if err := p.store.UpsertCheck(ctx, in); err != nil {
			return err
		}
		// A failed read counts as a change: a spare refresh beats a missed one.
		if changed != nil && (err != nil || !found || checkMoved(prev, in)) {
			changed[in.CommitSHA] = true
		}
	}
	return nil
}

// noteBackfill counts (and logs) a reconcile backfill when the poll is about to
// land a terminal check the webhook path missed, given the prior local row:
// only a genuine backfill counts, terminal incoming over an absent or
// still-non-terminal local row.
func (p *Poller) noteBackfill(ctx context.Context, rec registry.Repo, in, prev Check, found bool) {
	if !isBackfill(in, prev, found) {
		return
	}
	p.backfill.Incr()
	log.InfoContext(ctx, "github inbound: reconcile backfilled a webhook-missed check",
		"repo", rec.QualifiedName(), "check", in.CheckName, "commit", in.CommitSHA,
		"staleness", checkStaleness(prev, found))
}

// checkMoved reports whether writing in over prev changes what a page shows
// for the check, or whether it counts for a required check.
func checkMoved(prev, in Check) bool {
	return prev.Status != in.Status || prev.Conclusion != in.Conclusion || prev.DetailsURL != in.DetailsURL || prev.FromFork != in.FromFork
}

// SyncPullRequests reconciles the local PR projection with GitHub for one repo,
// incrementally: it lists PRs newer than the local watermark, upserts each,
// fetches and upserts that PR's formal reviews and inline review comments, then
// calls the poller's materializer (WithMaterializer; nil-safe) so the synthetic
// review is created/advanced.
func (p *Poller) SyncPullRequests(ctx context.Context, rec registry.Repo) (int, error) {
	if !rec.GitHubLink.Configured() {
		return 0, nil
	}
	since, err := p.store.MaxPullRequestUpdatedAt(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return 0, err
	}
	return p.syncPullRequests(ctx, rec, since)
}

// syncPullRequests lists PRs updated at/after `since` ("" = a full re-sync that
// ignores the watermark) and upserts each with its reviews/comments, then
// materializes it. A per-PR materialize failure is logged and the loop
// continues, so one unprocessable PR cannot strand the rest of the batch. It
// returns the number of PRs upserted (the repo's recent PR activity).
func (p *Poller) syncPullRequests(ctx context.Context, rec registry.Repo, since string) (int, error) {
	prs, err := p.prov.ListPullRequests(ctx, rec.GitHubLink, since)
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, gp := range prs {
		in := PullRequest{
			Namespace: rec.Namespace, Name: rec.Name, Number: gp.Number, GitHubID: gp.ID,
			Title: gp.Title, Body: gp.Body, State: gp.State, Merged: gp.Merged, Draft: gp.Draft,
			AuthorLogin: gp.AuthorLogin, AuthorID: gp.AuthorID, AuthorAvatarURL: gp.AuthorAvatarURL, Labels: gp.Labels,
			HeadRef: gp.HeadRef, HeadSHA: gp.HeadSHA, HeadRepoFullName: gp.HeadRepoFullName,
			BaseRef: gp.BaseRef, BaseSHA: gp.BaseSHA, CommentsCount: gp.CommentsCount,
			ReviewCommentsCount: gp.ReviewCommentsCount, HTMLURL: gp.HTMLURL,
			CreatedAt: gp.CreatedAt, UpdatedAt: gp.UpdatedAt, ClosedAt: gp.ClosedAt, MergedAt: gp.MergedAt,
		}
		for _, u := range gp.RequestedReviewers {
			if u.ID != 0 || u.Login != "" {
				in.RequestedReviewers = append(in.RequestedReviewers, PRReviewer{ID: u.ID, Login: u.Login})
			}
		}
		if in.State == "" {
			in.State = "open"
		}
		if err := p.store.UpsertPullRequest(ctx, in); err != nil {
			return changed, err
		}
		if since == "" || gp.UpdatedAt > since {
			changed++
		}
		reviews, err := p.prov.ListPRReviews(ctx, rec.GitHubLink, gp.Number)
		if err != nil {
			return changed, err
		}
		for _, gr := range reviews {
			if err := p.store.UpsertPRReview(ctx, PRReview{
				Namespace: rec.Namespace, Name: rec.Name, GitHubID: gr.ID, PRNumber: gr.PRNumber,
				State: gr.State, Body: gr.Body, AuthorLogin: gr.AuthorLogin, AuthorID: gr.AuthorID,
				AuthorAvatarURL: gr.AuthorAvatarURL, CommitSHA: gr.CommitSHA, HTMLURL: gr.HTMLURL,
				SubmittedAt: gr.SubmittedAt, UpdatedAt: gr.SubmittedAt,
			}); err != nil {
				return changed, err
			}
		}
		comments, err := p.prov.ListPRReviewComments(ctx, rec.GitHubLink, gp.Number)
		if err != nil {
			return changed, err
		}
		for _, gc := range comments {
			if err := p.store.UpsertPRReviewComment(ctx, PRReviewComment{
				Namespace: rec.Namespace, Name: rec.Name, GitHubID: gc.ID, PRNumber: gc.PRNumber,
				ReviewGitHubID: gc.ReviewID, InReplyToID: gc.InReplyToID, Body: gc.Body,
				AuthorLogin: gc.AuthorLogin, AuthorAvatarURL: gc.AuthorAvatarURL, Path: gc.Path,
				Line: gc.Line, Side: gc.Side, CommitSHA: gc.CommitSHA, DiffHunk: gc.DiffHunk,
				HTMLURL: gc.HTMLURL, Origin: "github", CreatedAt: gc.CreatedAt, UpdatedAt: gc.UpdatedAt,
			}); err != nil {
				return changed, err
			}
		}
		if p.materialize != nil {
			if err := p.materialize(ctx, rec.Namespace, rec.Name, gp.Number); err != nil {
				log.WarnContext(ctx, "github inbound: pr materialize failed",
					"repo", rec.QualifiedName(), "pr", gp.Number, "err", err)
			}
		}
	}
	return changed, nil
}

// Sync reconciles one repo against GitHub: issues then pull requests (with the
// poller's configured materializer). Both run even if the first errors; the
// combined error is returned. It also returns the number of issues + PRs
// upserted, the repo's recent activity signal that the reconcile scheduler uses
// to keep active repos hot and back quiet ones off. branchSync is a side effect
// and does not contribute to the count. Synchronous — EnqueueBackfill calls it
// from a goroutine, the reconcile poll calls it per repo.
func (p *Poller) Sync(ctx context.Context, rec registry.Repo) (int, error) {
	var errs []error
	changed := 0
	if n, err := p.SyncIssues(ctx, rec); err != nil {
		errs = append(errs, err)
	} else {
		changed += n
	}
	if n, err := p.SyncPullRequests(ctx, rec); err != nil {
		errs = append(errs, err)
	} else {
		changed += n
	}
	if p.branchSync != nil {
		if err := p.branchSync(ctx, rec, false); err != nil {
			errs = append(errs, err)
		}
	}
	return changed, errors.Join(errs...)
}

// EnqueueBackfill fires a full Sync asynchronously (best-effort), mirroring the
// Mirror.Enqueue pattern. Call after import.
func (p *Poller) EnqueueBackfill(ctx context.Context, rec registry.Repo) {
	if p == nil || !rec.GitHubLink.Configured() {
		return
	}
	go func() {
		if _, err := p.Sync(context.Background(), rec); err != nil {
			log.WarnContext(ctx, "github inbound backfill failed", "repo", rec.QualifiedName(), "err", err)
		}
	}()
}

// Resync re-pulls one repo's issues and pull requests synchronously, using the
// poller's configured materializer, and returns the first error. It is the
// synchronous sibling of EnqueueBackfill: the admin resync endpoint calls it so
// failures surface in the HTTP response, and so an operator can repair a repo
// whose inbound sync drifted (a dropped webhook, a stale import) without a
// destructive delete + re-import.
func (p *Poller) Resync(ctx context.Context, rec registry.Repo) error {
	if _, err := p.SyncIssues(ctx, rec); err != nil {
		return err
	}
	if !rec.GitHubLink.Configured() {
		return nil
	}
	// Full re-sync (since=""): a manual repair must re-materialize every open PR,
	// including a backlog that was upserted but never materialized. The
	// incremental MAX(updated_at) watermark used by SyncPullRequests would skip
	// exactly those already-known PRs (e.g. ones older than a recently-merged PR).
	if _, err := p.syncPullRequests(ctx, rec, ""); err != nil {
		return err
	}
	if p.branchSync != nil {
		return p.branchSync(ctx, rec, true)
	}
	return nil
}
