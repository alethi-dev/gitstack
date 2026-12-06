package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The review reads wrap the review store, projection and manifest code
// that the app used to call with a repo path. Each keeps the git process
// count of the code it replaced: the batched and fingerprinted ones
// (RepoFacts, Signals, ReviewIndex) are what keep a warm dashboard or
// search to one git process per repo.

var _ gitserver.ReviewReads = (*Server)(nil)

// Review implements gitserver.ReviewReads. It reads no git, so it opens
// no read view, which would sync the repo's cache only to name the folder
// that keys the review data handle: it names the folder instead
// (repolock.Dir). The land handler reads its target this
// way.
func (s *Server) Review(ctx context.Context, repo gitserver.RepoID, reviewID string) (gitserver.ReviewRecord, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Review", attribute.String("repo", repo.String()))
	defer endSpan()
	load := func(bare string) (gitserver.ReviewRecord, error) {
		rev, err := loadReview(ctx, repo, bare, reviewID)
		if errors.Is(err, store.ErrNotFound) {
			return gitserver.ReviewRecord{}, gitserver.ErrReviewNotFound
		}
		if err != nil {
			return gitserver.ReviewRecord{}, err
		}
		return gitserver.ReviewRecord{Review: *rev.Review, Version: rev.Version}, nil
	}
	p, err := s.path(repo)
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	dir, err := repolock.Dir(repolock.Repo{ID: repo.ID, Bare: p})
	if err != nil {
		return gitserver.ReviewRecord{}, gitserver.ErrRepoNotFound
	}
	return load(dir)
}

// loadReview reads reviewID's record and version through a handle of its
// own, for a read that holds none. ErrNotFound (wrapped) when there is no
// such review.
func loadReview(ctx context.Context, repo gitserver.RepoID, bare, reviewID string) (store.Record, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return store.Record{}, err
	}
	defer h.Close()
	rev, version, err := h.LoadReview(ctx, reviewID)
	if err != nil {
		return store.Record{}, err
	}
	return store.Record{Review: rev, Version: version}, nil
}

// listReviewRecords is Handle.ListReviewRecords through a handle of its
// own, for a read that holds none.
func listReviewRecords(ctx context.Context, repo gitserver.RepoID, bare string, f store.Filter) ([]store.Record, error) {
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return h.ListReviewRecords(ctx, f)
}

// ListReviews implements gitserver.ReviewReads.
func (s *Server) ListReviews(ctx context.Context, repo gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ListReviews", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]gitserver.ReviewRecord, error) {
		recs, err := listReviewRecords(ctx, repo, bare, filter)
		if err != nil {
			return nil, err
		}
		return reviewRecords(recs), nil
	})
}

func reviewRecords(recs []store.Record) []gitserver.ReviewRecord {
	if recs == nil {
		return nil
	}
	out := make([]gitserver.ReviewRecord, len(recs))
	for i, r := range recs {
		out[i] = gitserver.ReviewRecord{Review: *r.Review, Version: r.Version}
	}
	return out
}

// Signals implements gitserver.ReviewReads.
func (s *Server) Signals(ctx context.Context, repo gitserver.RepoID, reviewIDs []string) (map[string]gitserver.ReviewSignals, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Signals", attribute.String("repo", repo.String()))
	defer endSpan()
	return readReviews(ctx, s, repo, func(h *store.Handle) (map[string]gitserver.ReviewSignals, error) {
		states, err := projection.SignalStates(ctx, h, reviewIDs)
		if err != nil {
			return nil, err
		}
		return toReviewSignals(states), nil
	})
}

// SignalsOf implements gitserver.ReviewReads: every repo's summaries in
// one query (store.RepoAdmin.ReviewSummariesOf), or each repo's own read
// when that cannot be made.
func (s *Server) SignalsOf(ctx context.Context, reqs []gitserver.SignalsRequest) ([]map[string]gitserver.ReviewSignals, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.SignalsOf", attribute.Int("repos", len(reqs)))
	defer endSpan()
	out := make([]map[string]gitserver.ReviewSignals, len(reqs))
	if len(reqs) == 0 {
		return out, nil
	}
	if admin := store.RepoAdmins(); admin != nil {
		srs := make([]store.Repo, len(reqs))
		ids := make([][]string, len(reqs))
		ok := true
		for i, req := range reqs {
			bare, err := s.path(req.Repo)
			if err != nil {
				ok = false
				break
			}
			srs[i], ids[i] = store.Repo{ID: req.Repo.ID, Bare: bare}, req.ReviewIDs
		}
		if ok {
			sums, err := admin.ReviewSummariesOf(ctx, srs, ids)
			if err == nil && len(sums) == len(reqs) {
				for i := range reqs {
					out[i] = toReviewSignals(projection.SummarySignals(sums[i]))
				}
				return out, nil
			}
			log.DebugContext(ctx, "signals: read each repo's own", "err", err)
		}
	}
	for i, req := range reqs {
		sigs, err := s.Signals(ctx, req.Repo, req.ReviewIDs)
		if err != nil {
			return nil, err
		}
		out[i] = sigs
	}
	return out, nil
}

// LandedReviewsOf implements gitserver.ReviewReads: every repo's landed
// reviews in one query (store.RepoAdmin.LandedRecordsOf), or each repo's
// own list when that cannot be made.
func (s *Server) LandedReviewsOf(ctx context.Context, reqs []gitserver.LandedRequest) ([][]gitserver.ReviewRecord, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.LandedReviewsOf", attribute.Int("repos", len(reqs)))
	defer endSpan()
	out := make([][]gitserver.ReviewRecord, len(reqs))
	if len(reqs) == 0 {
		return out, nil
	}
	if admin := store.RepoAdmins(); admin != nil {
		srs := make([]store.Repo, len(reqs))
		shas := make([]string, len(reqs))
		ok := true
		for i, req := range reqs {
			bare, err := s.path(req.Repo)
			if err != nil {
				ok = false
				break
			}
			srs[i], shas[i] = store.Repo{ID: req.Repo.ID, Bare: bare}, req.SHA
		}
		if ok {
			recs, err := admin.LandedRecordsOf(ctx, srs, shas)
			if err == nil && len(recs) == len(reqs) {
				for i := range reqs {
					out[i] = reviewRecords(recs[i])
				}
				return out, nil
			}
			log.DebugContext(ctx, "landed reviews: read each repo's own", "err", err)
		}
	}
	for i, req := range reqs {
		recs, err := s.ListReviews(ctx, req.Repo, store.Filter{Status: store.StatusLanded, LandedCommitSHA: req.SHA})
		if err != nil {
			return nil, err
		}
		out[i] = recs
	}
	return out, nil
}

// toReviewSignals is states as the contract's signals.
func toReviewSignals(states map[string]projection.Signals) map[string]gitserver.ReviewSignals {
	out := make(map[string]gitserver.ReviewSignals, len(states))
	for id, st := range states {
		out[id] = gitserver.ReviewSignals{LGTMs: st.LGTMs, OpenThreads: st.OpenThreads}
	}
	return out
}

// ReviewActivity implements gitserver.ReviewReads.
func (s *Server) ReviewActivity(ctx context.Context, repo gitserver.RepoID, reviewIDs []string) (map[string]store.OpActivity, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReviewActivity", attribute.String("repo", repo.String()))
	defer endSpan()
	return readReviews(ctx, s, repo, func(h *store.Handle) (map[string]store.OpActivity, error) {
		return h.ReviewsActivity(ctx, reviewIDs)
	})
}

// Approvals implements gitserver.ReviewReads.
func (s *Server) Approvals(ctx context.Context, repo gitserver.RepoID, reviewIDs []string) (map[string][]projection.Approval, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Approvals", attribute.String("repo", repo.String()))
	defer endSpan()
	return readReviews(ctx, s, repo, func(h *store.Handle) (map[string][]projection.Approval, error) {
		return projection.Approvals(ctx, h, reviewIDs)
	})
}

// Stack implements gitserver.ReviewReads. The description is optional
// garnish: one that fails to load is logged and reported in
// DescriptionErr rather than failing the stack.
func (s *Server) Stack(ctx context.Context, repo gitserver.RepoID, branch string) (gitserver.StackView, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Stack", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.StackView, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return gitserver.StackView{}, err
		}
		defer h.Close()
		out := gitserver.StackView{Branch: branch}
		if d, _, err := h.LoadBranchDescription(ctx, branch); err == nil {
			out.Description = d.Description
		} else if !errors.Is(err, store.ErrNotFound) {
			log.WarnContext(ctx, "ui branch stack description", "branch", branch, "err", err)
			out.DescriptionErr = err
		}
		m, head, err := branchManifest(ctx, bare, branch)
		if err != nil {
			return gitserver.StackView{}, err
		}
		out.BranchSHA = head
		if m == nil {
			return out, nil
		}
		out.Manifest = m
		// Records name the repo they were written in; a namespace rename does
		// not rewrite them, and the stack has always left such records out.
		recs, err := h.ListReviewRecords(ctx, store.Filter{Repo: repo.String(), Branch: branch})
		if err != nil {
			return gitserver.StackView{}, err
		}
		byID := make(map[string]store.Record, len(recs))
		for _, r := range recs {
			byID[r.Review.ReviewID] = r
		}
		for _, row := range m.Reviews {
			r, ok := byID[row.ReviewID]
			if !ok {
				continue
			}
			out.Reviews = append(out.Reviews, gitserver.ReviewRecord{Review: *r.Review, Version: r.Version})
			if out.BaseBranch == "" {
				out.BaseBranch = r.Review.BaseBranch
			}
		}
		out.Uncovered, err = uncoveredSegment(ctx, bare, head, m)
		if err != nil {
			return gitserver.StackView{}, err
		}
		revs := make([]store.Review, len(out.Reviews))
		for i, r := range out.Reviews {
			revs[i] = r.Review
		}
		if out.ReadyThrough, err = readyThroughOf(ctx, h, branch, revs); err != nil {
			return gitserver.StackView{}, err
		}
		return out, nil
	})
}

// readyThroughOf is branch's ready line resolved against revs, the stack's
// reviews in manifest order: the line's review when it is open among them,
// "" (nothing ready) otherwise.
func readyThroughOf(ctx context.Context, rd store.Reader, branch string, revs []store.Review) (string, error) {
	line, err := readyLineOf(ctx, rd, branch)
	if err != nil {
		return "", err
	}
	return resolveReadyLine(line, revs), nil
}

// resolveReadyLine is line, a stack's stored ready line, resolved against
// revs, the stack's reviews in order: line when it names one of the open
// ones, else "".
func resolveReadyLine(line string, revs []store.Review) string {
	if line == "" {
		return ""
	}
	var open []string
	for _, r := range revs {
		if r.Status == store.StatusOpen {
			open = append(open, r.ReviewID)
		}
	}
	return store.ReadyThrough(open, line)
}

// readyLineOf is branch's stored ready line; "" for a branch no stack key
// names (a record from before stack keys), which has none.
func readyLineOf(ctx context.Context, rd store.Reader, branch string) (string, error) {
	if refs.ValidStackKey(branch) != nil {
		return "", nil
	}
	return rd.ReadyLine(ctx, branch)
}

// ReadyReviews implements gitserver.ReviewReads.
func (s *Server) ReadyReviews(ctx context.Context, repo gitserver.RepoID, branch string) (gitserver.ReadyStack, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReadyReviews", attribute.String("repo", repo.String()))
	defer endSpan()
	if err := refs.ValidStackKey(branch); err != nil {
		return gitserver.ReadyStack{}, &gitserver.Refusal{Code: "bad_request", Message: err.Error()}
	}
	return readBare(ctx, s, repo, func(bare string) (gitserver.ReadyStack, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return gitserver.ReadyStack{}, err
		}
		defer h.Close()
		stack, ready, err := store.ReadyReviews(ctx, h, bare, repo.String(), branch)
		if err != nil {
			return gitserver.ReadyStack{}, err
		}
		from, at, err := h.ReadyLineLowered(ctx, branch)
		if err != nil {
			return gitserver.ReadyStack{}, err
		}
		out := gitserver.ReadyStack{Branch: branch, Ready: ready, Reviews: make([]store.Review, len(stack)), LoweredFrom: from, LoweredAt: at}
		for i, r := range stack {
			out.Reviews[i] = *r
		}
		return out, nil
	})
}

// branchManifest reads branch's manifest and the branch head. A branch
// without a head or without a manifest ref has no manifest: a pure branch
// delete (post-land cleanup) leaves the manifest ref behind for the next
// push to overwrite, so it is ignored once the head is gone.
func branchManifest(ctx context.Context, bare, branch string) (*manifest.Manifest, string, error) {
	if branch == "" {
		return nil, "", nil
	}
	head, found, err := revParseVerify(ctx, bare, refs.StackTipRef(branch))
	if err != nil || !found {
		return nil, "", err
	}
	ref, err := refs.ManifestRef(branch)
	if err != nil {
		return nil, head, nil
	}
	blob, found, err := revParseVerify(ctx, bare, ref)
	if err != nil || !found {
		return nil, head, err
	}
	body, err := gitBytes(ctx, bare, "cat-file", "-p", blob)
	if err != nil {
		return nil, head, err
	}
	var m manifest.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, head, err
	}
	return &m, head, nil
}

// uncoveredSegment is the run of commits on the branch (at head) above the
// manifest's top review, nil when there is none.
func uncoveredSegment(ctx context.Context, bare, head string, m *manifest.Manifest) (*gitserver.Segment, error) {
	if m == nil || len(m.Reviews) == 0 {
		return nil, nil
	}
	return segmentAbove(ctx, bare, m.Reviews[len(m.Reviews)-1].TipSHA, head)
}

// ReviewIndex implements gitserver.ReviewReads. Its fingerprint is the
// repo's RecordsVersion, which moves on every record and description write
// and not on a push's manifest, so an unchanged index costs nothing more.
func (s *Server) ReviewIndex(ctx context.Context, repo gitserver.RepoID, fingerprint, version string) (gitserver.ReviewIndex, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReviewIndex", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.ReviewIndex, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			return gitserver.ReviewIndex{}, err
		}
		defer h.Close()
		if version == "" {
			if version, err = h.RecordsVersion(ctx); err != nil {
				return gitserver.ReviewIndex{}, err
			}
		}
		idx := gitserver.ReviewIndex{Fingerprint: version}
		if fingerprint != "" && fingerprint == idx.Fingerprint {
			idx.Unchanged = true
			return idx, nil
		}
		// Search reads none of the patchsets.
		recs, err := h.ListReviewRecords(ctx, store.Filter{NoPatchsets: true})
		if err != nil {
			return gitserver.ReviewIndex{}, err
		}
		idx.Reviews = reviewRecords(recs)
		// A description that fails to load only costs its matches: the read
		// leaves it out.
		descs, err := h.BranchDescriptions(ctx)
		if err != nil {
			return gitserver.ReviewIndex{}, err
		}
		idx.Descriptions = make(map[string]string, len(descs))
		for branch, d := range descs {
			idx.Descriptions[branch] = d.Description
		}
		return idx, nil
	})
}

// ReviewIndexVersions implements gitserver.ReviewReads: the repos'
// RecordsVersions in one query (recordsVersions).
func (s *Server) ReviewIndexVersions(ctx context.Context, repos []gitserver.RepoID) ([]string, error) {
	if v := s.recordsVersions(ctx, repos); v != nil {
		return v, nil
	}
	return make([]string, len(repos)), nil
}

// recordsVersions reads each of repos' RecordsVersion, the review index's
// fingerprint and part of the repo facts', in one query for them all
// (store.RepoAdmin.RecordsVersions) rather than one per repo. It is nil
// when that read cannot be made; each repo's reader then reads its own.
func (s *Server) recordsVersions(ctx context.Context, repos []gitserver.RepoID) []string {
	admin := store.RepoAdmins()
	if admin == nil || len(repos) == 0 {
		return nil
	}
	srs := make([]store.Repo, len(repos))
	for i, repo := range repos {
		bare, err := s.path(repo)
		if err != nil {
			return nil
		}
		srs[i] = store.Repo{ID: repo.ID, Bare: bare}
	}
	versions, err := admin.RecordsVersions(ctx, srs)
	if err != nil || len(versions) != len(repos) {
		log.DebugContext(ctx, "records versions: read each repo's own", "err", err)
		return nil
	}
	return versions
}

// revParseVerify resolves ref, a full ref name. found is false with a nil
// error when the ref does not exist, or when ref is not a ref name at all
// (gitserver.ValidRefName): a branch from a request is held to that
// before git sees it, so git reads it as a ref and never as a revision
// expression (a history search, a reflog). Any other failure (a missing
// or corrupt repo) is an error, never mistaken for "absent".
func revParseVerify(ctx context.Context, bare, ref string) (sha string, found bool, err error) {
	if !gitserver.ValidRefName(ref) {
		return "", false, nil
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "rev-parse", "--verify", "--quiet", "--end-of-options", ref)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	if runErr == nil {
		return strings.TrimSpace(stdout.String()), true, nil
	}
	// `rev-parse --verify --quiet` exits 1 with no output when the ref is
	// absent; any other exit code is a real failure worth surfacing.
	var exitErr *exec.ExitError
	if errors.As(runErr, &exitErr) && exitErr.ExitCode() == 1 {
		return "", false, nil
	}
	return "", false, fmt.Errorf("git rev-parse %s: %w: %s", ref, runErr, strings.TrimSpace(stderr.String()))
}

func gitBytes(ctx context.Context, bare string, args ...string) ([]byte, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), nil
}

// unixTime parses a git %ct value.
func unixTime(raw string) (time.Time, bool) {
	secs, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(secs, 0).UTC(), true
}
