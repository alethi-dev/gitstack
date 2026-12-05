package server

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The owner dashboard summarizes every repository the viewer works in, so its
// per-repo git reads must stay cheap on a warm page view. The git side's
// RepoFacts costs each repo one for-each-ref and answers Unchanged while the
// branch and gitstack refs still hash to the fingerprint the caller holds;
// the facts built from its answer are cached in repoFactsCache by repo id,
// so an unchanged repo is never re-read. A moved ref simply misses and the
// stale entry is replaced. This mirrors the tip-keyed op chain cache behind
// Signals on git.

// repoFactsCacheMaxEntries and repoFactsCacheMaxBytes bound the facts
// cache, by entries (one per repo) and by the bytes they hold (estimated,
// repoFacts.size); the oldest-inserted entry is evicted first.
const (
	repoFactsCacheMaxEntries = 2048
	repoFactsCacheMaxBytes   = 64 << 20
)

// dashboardRepoParallelism caps concurrent per-repo reads so a viewer with
// many repos doesn't fork an unbounded number of git processes at once.
const dashboardRepoParallelism = 8

// repoFacts is the viewer-independent, git-derived summary of one repo that
// the dashboard needs. Values are shared through the cache: treat them as
// read-only.
type repoFacts struct {
	// LastPush is the committer time of the newest branch tip; zero for a
	// repo with no branches.
	LastPush time.Time
	// Stacks holds every branch with open reviews, by branch name.
	Stacks []stackFacts
	// Uncovered maps a branch to its commits above the top manifest review
	// (the repo-home "not in review" segment), for branches that have one.
	Uncovered map[string]uncoveredFacts
	// Policy is the repo's required-check policy (the [checks] table of
	// .gitstack/policy.toml, else .gitstack/checks.toml, on the base branch).
	// Only loaded when the repo has open reviews.
	Policy checkpolicy.Policy
	// Landing is the whole landing policy Policy came from, for the
	// approval rules; nil (read as the default policy) when not loaded.
	Landing *reviewpolicy.File
	// TouchesPolicy marks the open reviews that change an owner-controlled
	// .gitstack file, which need an owner's LGTM to land.
	TouchesPolicy map[string]bool
	// ChangedFiles are the open reviews' changed files, listed when the
	// landing policy has path rules; a review missing from it is held to
	// the strictest rule.
	ChangedFiles map[string][]string
	// PolicyChanges are what the open reviews change for policy.star, read
	// when the base has one, else for the reviews that change an
	// owner-controlled file (gitserver.RepoFacts.PolicyChanges); a review
	// missing from it reads as policy_unavailable.
	PolicyChanges map[string]gitserver.PolicyChange
	// landingDegraded: a read behind Landing or TouchesPolicy failed and
	// the facts assumed the blocked answer. They are not cached, so a
	// transient failure clears on the next view.
	landingDegraded bool
	// lines are the git side's per-branch lines the facts were built
	// from, for the repo home's segments and stack descriptions.
	lines []gitserver.StackSummary
}

// size estimates the bytes f holds, for the cache's bound: a flat cost
// per review and branch, and the change facts, the part that grows with
// what the reviews change.
func (f *repoFacts) size() int {
	n := 1024
	for _, st := range f.Stacks {
		n += 256 + 1024*len(st.Reviews)
	}
	n += 256 * (len(f.lines) + len(f.Uncovered) + len(f.TouchesPolicy))
	for _, files := range f.ChangedFiles {
		for _, p := range files {
			n += 16 + len(p)
		}
	}
	for _, pc := range f.PolicyChanges {
		n += pc.Size() + len(pc.NewScript)
	}
	return n
}

// landingPolicy is the landing policy the facts were read under.
func (f *repoFacts) landingPolicy() reviewpolicy.File {
	if f == nil || f.Landing == nil {
		return reviewpolicy.DefaultFile()
	}
	return *f.Landing
}

// changedFiles is a review's changed files as the facts listed them; ok is
// false when they were not listed.
func (f *repoFacts) changedFiles(reviewID string) ([]string, bool) {
	if f == nil {
		return nil, false
	}
	files, ok := f.ChangedFiles[reviewID]
	return files, ok
}

// policyChange is what a review changes for policy.star as the facts read
// it; ok is false when they did not.
func (f *repoFacts) policyChange(reviewID string) (gitserver.PolicyChange, bool) {
	if f == nil {
		return gitserver.PolicyChange{}, false
	}
	pc, ok := f.PolicyChanges[reviewID]
	return pc, ok
}

// stackFacts is one branch's open reviews, bottom-up.
type stackFacts struct {
	Branch string
	// Description is the first line of the stack description, "" when unset.
	Description string
	Reviews     []*store.Review
	// ReadyLine is the review id the stack's ready line names, "" when it
	// has none; Ready flags each of Reviews, bottom first, as at or below
	// it (store.ReadyFlags).
	ReadyLine string
}

// ready flags each of the stack's reviews as ready (store.ReadyFlags).
func (sf stackFacts) ready() []bool {
	return store.ReadyFlags(sf.Reviews, sf.ReadyLine)
}

// uncoveredFacts is a branch's uncovered segment plus who owns the branch.
type uncoveredFacts struct {
	Segment views.UncoveredCommitSegment
	// TipAt is the committer time of the branch tip.
	TipAt time.Time
	// AuthorULID is the author of the branch's review stack (from the
	// manifest's reviews); "" when it could not be resolved.
	AuthorULID string
}

type repoFactsEntry struct {
	// fingerprint is the git side's, sent back to learn whether the
	// facts are still current.
	fingerprint string
	// extras are the registry fields the facts also depend on (base
	// branch, mirror link): a change re-reads the repo.
	extras string
	facts  *repoFacts
	// size is facts.size(), counted against repoFactsCacheMaxBytes.
	size int
}

type repoFactsCacheStore struct {
	mu      sync.Mutex
	entries map[gitserver.RepoID]repoFactsEntry
	order   []gitserver.RepoID
	bytes   int
}

var repoFactsCache = &repoFactsCacheStore{entries: map[gitserver.RepoID]repoFactsEntry{}}

func (c *repoFactsCacheStore) get(repo gitserver.RepoID) (repoFactsEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[repo]
	return e, ok
}

func (c *repoFactsCacheStore) put(repo gitserver.RepoID, e repoFactsEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.entries[repo]; ok {
		c.bytes -= old.size
	} else {
		c.order = append(c.order, repo)
	}
	c.entries[repo] = e
	c.bytes += e.size
	for (len(c.entries) > repoFactsCacheMaxEntries || c.bytes > repoFactsCacheMaxBytes) && len(c.order) > 0 {
		victim := c.order[0]
		c.order = c.order[1:]
		c.bytes -= c.entries[victim].size
		delete(c.entries, victim)
	}
}

// repoFactsExtras keys the registry fields the check policy depends on.
func repoFactsExtras(rec *registry.Repo) string {
	return rec.BaseBranch() + "|" + strconv.FormatBool(rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled)
}

// loadRepoFactsBatch returns the facts of each of recs (nil at its index
// with the read error when its facts can't be read), recomputing a repo's
// only when its branch or gitstack refs moved. All repos go to the git side
// in one RepoFacts call.
func (s *Server) loadRepoFactsBatch(ctx context.Context, recs []registry.Repo) ([]*repoFacts, []error) {
	reqs := make([]gitserver.RepoFactsRequest, len(recs))
	held := make([]repoFactsEntry, len(recs))
	for i := range recs {
		rec := &recs[i]
		repo := rec.RepoID()
		reqs[i] = gitserver.RepoFactsRequest{Repo: repo, BaseBranch: rec.BaseBranch()}
		if e, ok := repoFactsCache.get(repo); ok && e.extras == repoFactsExtras(rec) {
			held[i] = e
			reqs[i].Fingerprint = e.fingerprint
		}
	}
	out := make([]*repoFacts, len(recs))
	errs := make([]error, len(recs))
	res, err := s.reviews().RepoFacts(ctx, reqs)
	if err != nil {
		for i := range errs {
			errs[i] = err
		}
		return out, errs
	}
	for i, rf := range res {
		rec := &recs[i]
		switch {
		case rf.Err != nil:
			errs[i] = rf.Err
		case rf.Unchanged && held[i].facts != nil:
			out[i] = held[i].facts
		default:
			facts := repoFactsFrom(ctx, rf, rec)
			if !facts.landingDegraded {
				repoFactsCache.put(reqs[i].Repo, repoFactsEntry{fingerprint: rf.Fingerprint, extras: repoFactsExtras(rec), facts: facts, size: facts.size()})
			}
			out[i] = facts
		}
	}
	return out, errs
}

// loadRepoFacts is loadRepoFactsBatch for one repo.
func (s *Server) loadRepoFacts(ctx context.Context, rec *registry.Repo) (*repoFacts, error) {
	facts, errs := s.loadRepoFactsBatch(ctx, []registry.Repo{*rec})
	return facts[0], errs[0]
}

// repoFactsFrom builds the dashboard's facts from the git side's summary:
// open reviews grouped into stacks bottom-up, uncovered segments, and the
// landing policy parsed under rec. A policy that could not be read is
// reviewpolicy.UnavailableFile (every review not approved, required checks
// that can't pass); an invalid checks.toml fails the checks closed but keeps
// the approval rules. Either, or a failed policy-file check (which the git
// side reports as touching one), marks the facts degraded so they are not
// cached and the next view retries.
func repoFactsFrom(ctx context.Context, rf gitserver.RepoFacts, rec *registry.Repo) *repoFacts {
	facts := &repoFacts{LastPush: rf.LastPushAt, lines: rf.Stacks}
	byBranch := map[string][]*store.Review{}
	for i := range rf.OpenReviews {
		rv := &rf.OpenReviews[i].Review
		byBranch[rv.BranchName] = append(byBranch[rv.BranchName], rv)
	}
	descs := map[string]string{}
	readyLines := map[string]string{}
	for _, l := range rf.Stacks {
		descs[l.Branch] = l.Description
		readyLines[l.Branch] = l.ReadyLine
	}
	for branch, reviews := range byBranch {
		sort.Slice(reviews, func(i, j int) bool { return reviews[i].PositionInStack < reviews[j].PositionInStack })
		facts.Stacks = append(facts.Stacks, stackFacts{
			Branch: branch, Reviews: reviews,
			Description: strings.TrimSpace(firstLineOf(descs[branch])),
			ReadyLine:   readyLines[branch],
		})
	}
	sort.Slice(facts.Stacks, func(i, j int) bool { return facts.Stacks[i].Branch < facts.Stacks[j].Branch })
	if len(rf.Stacks) > 0 {
		facts.Uncovered = map[string]uncoveredFacts{}
	}
	for _, l := range rf.Stacks {
		if l.Uncovered == nil {
			continue
		}
		facts.Uncovered[l.Branch] = uncoveredFacts{
			Segment: views.UncoveredCommitSegment{
				BranchName:  l.Branch,
				BaseSHA:     l.Uncovered.BaseSHA,
				TipSHA:      l.Uncovered.TipSHA,
				ShortSHA:    shortSHAForUI(l.Uncovered.TipSHA),
				CommitCount: l.Uncovered.Commits,
			},
			TipAt:      l.Uncovered.TipTime,
			AuthorULID: l.Author,
		}
	}
	if len(rf.OpenReviews) == 0 {
		return facts
	}
	var f reviewpolicy.File
	if rf.ConfigErr != nil {
		f = reviewpolicy.UnavailableFile(rf.ConfigErr)
		facts.landingDegraded = true
	} else {
		var err error
		f, err = reviewpolicy.FileFromConfig(rf.Config, rec)
		if err != nil {
			log.WarnContext(ctx, "dashboard checks policy invalid", "repo", rec.QualifiedName(), "err", err)
			f.Checks = checkpolicy.Policy{Enabled: true}
			facts.landingDegraded = true
		}
	}
	facts.Policy = f.Checks
	facts.Landing = &f
	facts.TouchesPolicy = rf.TouchesConfig
	facts.ChangedFiles = rf.ChangedFiles
	facts.PolicyChanges = rf.PolicyChanges
	if rf.Partial {
		facts.landingDegraded = true
	}
	return facts
}

func firstLineOf(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// loadRepoFactsAll loads facts for recs, keyed by qualified name. A repo
// whose facts can't be read is logged and left out, so one corrupt repo
// never blanks the whole dashboard.
func (s *Server) loadRepoFactsAll(ctx context.Context, recs []registry.Repo) map[string]*repoFacts {
	facts, errs := s.loadRepoFactsBatch(ctx, recs)
	out := make(map[string]*repoFacts, len(recs))
	for i := range recs {
		if errs[i] != nil {
			logRepoFactsErr(ctx, &recs[i], errs[i])
			continue
		}
		out[recs[i].QualifiedName()] = facts[i]
	}
	return out
}

// logRepoFactsErr logs why a repo's facts could not be read.
func logRepoFactsErr(ctx context.Context, rec *registry.Repo, err error) {
	if errors.Is(err, gitserver.ErrRepoNotFound) {
		log.WarnContext(ctx, "dashboard repo path", "repo", rec.QualifiedName(), "err", err)
		return
	}
	log.WarnContext(ctx, "dashboard repo facts", "repo", rec.QualifiedName(), "err", err)
}
