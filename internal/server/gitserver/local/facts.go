package local

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// factsParallelism caps concurrent per-repo reads so a batch over many
// repos doesn't fork an unbounded number of git processes at once.
const factsParallelism = 8

// RepoFacts implements gitserver.ReviewReads. Each repo costs one
// for-each-ref over its branch and gitstack refs; everything else is read
// only when that listing's fingerprint differs from the caller's.
func (s *Server) RepoFacts(ctx context.Context, reqs []gitserver.RepoFactsRequest) ([]gitserver.RepoFacts, error) {
	// One span for the batch, and one per repo only where facts are
	// computed: a dashboard view reads every repo, and most are unchanged.
	ctx, endSpan := tracing.Start(ctx, "gitserver.RepoFacts", attribute.Int("repos", len(reqs)))
	defer endSpan()
	out := make([]gitserver.RepoFacts, len(reqs))
	// Every repo's records version in one query, not one each.
	repos := make([]gitserver.RepoID, len(reqs))
	for i, req := range reqs {
		repos[i] = req.Repo
	}
	versions := s.recordsVersions(ctx, repos)
	pre := s.prefetchFacts(ctx, reqs, versions)
	// Every repo's cache checked in one read too (the storage core's).
	s.primeReads(ctx, repos)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(factsParallelism)
	for i, req := range reqs {
		version := ""
		if versions != nil {
			version = versions[i]
		}
		g.Go(func() error {
			out[i] = s.repoFacts(gctx, req, version, pre[i])
			return nil
		})
	}
	_ = g.Wait()
	unchanged := 0
	for _, f := range out {
		if f.Unchanged {
			unchanged++
		}
	}
	trace.SpanFromContext(ctx).SetAttributes(attribute.Int("unchanged", unchanged))
	return out, nil
}

// factsRecords is a repo's open records and stack descriptions, read for
// many repos at once (prefetchFacts) before their facts are computed.
type factsRecords struct {
	open  []store.Record
	descs map[string]*store.BranchDescription
	ready map[string]string
}

// prefetchFacts reads, in one query each, the open records, the stack
// descriptions and the ready lines of every repo whose facts will be computed: each repo whose
// records version is not the one in its caller's fingerprint (or that has
// no fingerprint). Facts computed only because the git refs moved read
// their own. It is all nil when the versions are unknown or the reads
// fail; each repo then reads its own, as before.
func (s *Server) prefetchFacts(ctx context.Context, reqs []gitserver.RepoFactsRequest, versions []string) []*factsRecords {
	out := make([]*factsRecords, len(reqs))
	admin := store.RepoAdmins()
	if admin == nil || versions == nil {
		return out
	}
	var idx []int
	var srs []store.Repo
	for i, req := range reqs {
		if req.Fingerprint != "" && strings.HasSuffix(req.Fingerprint, "|"+versions[i]) {
			continue
		}
		bare, err := s.path(req.Repo)
		if err != nil {
			continue
		}
		idx = append(idx, i)
		srs = append(srs, store.Repo{ID: req.Repo.ID, Bare: bare})
	}
	if len(srs) == 0 {
		return out
	}
	ctx, endSpan := tracing.Start(ctx, "facts.prefetch", attribute.Int("repos", len(srs)))
	defer endSpan()
	open, err := admin.OpenRecords(ctx, srs)
	if err != nil || len(open) != len(srs) {
		log.DebugContext(ctx, "facts: read each repo's own records", "err", err)
		return out
	}
	descs, err := admin.BranchDescriptionsOf(ctx, srs)
	if err != nil || len(descs) != len(srs) {
		log.DebugContext(ctx, "facts: read each repo's own descriptions", "err", err)
		return out
	}
	ready, err := admin.ReadyLinesOf(ctx, srs)
	if err != nil || len(ready) != len(srs) {
		log.DebugContext(ctx, "facts: read each repo's own ready lines", "err", err)
		return out
	}
	for j, i := range idx {
		out[i] = &factsRecords{open: open[j], descs: descs[j], ready: ready[j]}
	}
	return out
}

// repoFacts is one repo's facts; version is its records version when the
// batch read it already, "" to read it here, and pre its records when the
// batch read them, nil to read them here.
func (s *Server) repoFacts(ctx context.Context, req gitserver.RepoFactsRequest, version string, pre *factsRecords) gitserver.RepoFacts {
	var facts gitserver.RepoFacts
	err := s.readRepo(ctx, req.Repo, func(bare string) error {
		facts = repoFactsIn(ctx, bare, req, version, pre)
		return facts.Err
	})
	if err != nil {
		return gitserver.RepoFacts{Repo: req.Repo, Err: err}
	}
	return facts
}

// repoFactsIn is repoFacts in the bare repo at bare. A failure is the
// facts' Err.
func repoFactsIn(ctx context.Context, bare string, req gitserver.RepoFactsRequest, version string, pre *factsRecords) gitserver.RepoFacts {
	facts := gitserver.RepoFacts{Repo: req.Repo}
	snap, err := readRefSnapshot(ctx, bare)
	if err != nil {
		facts.Err = err
		return facts
	}
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.RepoFacts{Repo: req.Repo, Err: err}
	}
	defer h.Close()
	facts.Fingerprint = snap.fingerprint + "|" + req.BaseBranch
	// The snapshot hashes the git refs; the records' and descriptions'
	// version joins it.
	if version == "" {
		if version, err = h.RecordsVersion(ctx); err != nil {
			return gitserver.RepoFacts{Repo: req.Repo, Err: err}
		}
	}
	facts.Fingerprint += "|" + version
	if req.Fingerprint != "" && req.Fingerprint == facts.Fingerprint {
		facts.Unchanged = true
		return facts
	}
	cctx, endCompute := tracing.Start(ctx, "facts.compute", attribute.String("repo", req.Repo.String()),
		attribute.Int("refs", snap.refs), attribute.Int("gitstack_refs", snap.gitstackRefs))
	err = computeFacts(cctx, h, bare, req.BaseBranch, snap, pre, &facts)
	trace.SpanFromContext(cctx).SetAttributes(attribute.Int("open_reviews", len(facts.OpenReviews)))
	endCompute()
	if err != nil {
		return gitserver.RepoFacts{Repo: req.Repo, Err: err}
	}
	return facts
}

// refSnapshot is one for-each-ref over a repo's branch and gitstack refs.
type refSnapshot struct {
	// heads maps branch name to tip SHA.
	heads map[string]string
	// manifests maps branch name to its stack manifest blob.
	manifests map[string]string
	// fingerprint hashes every listed ref and its target.
	fingerprint string
	// refs counts every listed ref; gitstackRefs the ones under
	// refs/gitstack/.
	refs, gitstackRefs int
}

// readRefSnapshot lists refs/heads/, refs/lanes/ and refs/gitstack/ in one
// git process.
// Only %(objectname) is asked for: an atom that resolves the object would
// make for-each-ref fail outright on a ref whose object was pruned.
func readRefSnapshot(ctx context.Context, bare string) (refSnapshot, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"for-each-ref", "--format=%(objectname) %(refname)", "refs/heads/", refs.LaneRefPrefix, "refs/gitstack/")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return refSnapshot{}, fmt.Errorf("for-each-ref: %w: %s", err, strings.TrimSpace(errb.String()))
	}
	sum := sha256.Sum256(out.Bytes())
	snap := refSnapshot{
		heads:       map[string]string{},
		manifests:   map[string]string{},
		fingerprint: hex.EncodeToString(sum[:]),
	}
	for line := range strings.SplitSeq(out.String(), "\n") {
		sha, ref, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		snap.refs++
		// Owner branches and lanes alike, by stack key.
		if st, kind, ok, perr := refs.ParseStackRef(ref); ok && kind == stackref.TipRef {
			if perr == nil {
				snap.heads[st.Key()] = sha
			}
			continue
		}
		snap.gitstackRefs++
		if st, kind, ok, perr := refs.ParseStackRef(ref); ok && kind == stackref.ManifestRef && perr == nil {
			snap.manifests[st.Key()] = sha
		}
	}
	return snap, nil
}

func computeFacts(ctx context.Context, h *store.Handle, bare, baseBranch string, snap refSnapshot, pre *factsRecords, facts *gitserver.RepoFacts) error {
	if len(snap.heads) == 0 {
		return nil
	}
	sctx, endStep := tracing.Start(ctx, "facts.last_push")
	last, err := newestBranchTipTime(sctx, bare)
	endStep()
	if err != nil {
		return err
	}
	facts.LastPushAt = last

	var open []store.Record
	if pre != nil {
		open = pre.open
	} else {
		sctx, endStep = tracing.Start(ctx, "facts.open_reviews")
		open, err = h.ListReviewRecords(sctx, store.Filter{Status: store.StatusOpen})
		endStep()
		if err != nil {
			return fmt.Errorf("list open reviews: %w", err)
		}
	}
	facts.OpenReviews = reviewRecords(open)
	authors := map[string]string{}
	lines := map[string]*gitserver.StackSummary{}
	line := func(branch string) *gitserver.StackSummary {
		if l, ok := lines[branch]; ok {
			return l
		}
		l := &gitserver.StackSummary{Branch: branch}
		lines[branch] = l
		return l
	}
	for _, r := range open {
		authors[r.Review.ReviewID] = r.Review.AuthorULID
		line(r.Review.BranchName)
	}
	// The live branches' manifests are read in one cat-file batch, and the
	// stack descriptions of the branches with open reviews or a live head
	// (the repo home titles a stack row with one even when none of its
	// reviews is open) in one read through the handle.
	var manifestBranches, blobs []string
	for branch, blob := range snap.manifests {
		if snap.heads[branch] != "" {
			manifestBranches = append(manifestBranches, branch)
			blobs = append(blobs, blob)
		}
	}
	wantDesc := func(branch string) bool {
		_, listed := lines[branch]
		return listed || snap.heads[branch] != ""
	}
	var all map[string]*store.BranchDescription
	if pre != nil {
		all = pre.descs
	} else {
		sctx, endStep = tracing.Start(ctx, "facts.descriptions")
		all, err = h.BranchDescriptions(sctx)
		endStep()
		if err != nil {
			return fmt.Errorf("stack descriptions: %w", err)
		}
	}
	descs := map[string]*store.BranchDescription{}
	for branch, d := range all {
		if wantDesc(branch) {
			descs[branch] = d
		}
	}
	var bodies [][]byte
	if len(blobs) > 0 {
		sctx, endStep = tracing.Start(ctx, "facts.blobs", attribute.Int("blobs", len(blobs)))
		bodies, err = catBlobs(sctx, bare, blobs)
		endStep()
		if err != nil {
			return err
		}
	}
	uctx, endUncovered := tracing.Start(ctx, "facts.uncovered", attribute.Int("branches", len(manifestBranches)))
	loadUncovered(uctx, h, bare, snap, manifestBranches, blobs, bodies, authors, line)
	endUncovered()
	for branch, d := range descs {
		line(branch).Description = d.Description
	}
	// The ready lines, for the dashboards that show other people only
	// the reviews ready for them. Only a branch with open reviews has any
	// to show.
	var readyLines map[string]string
	if pre != nil {
		readyLines = pre.ready
	} else {
		sctx, endStep = tracing.Start(ctx, "facts.ready_lines")
		readyLines, err = h.ReadyLines(sctx)
		endStep()
		if err != nil {
			return fmt.Errorf("ready lines: %w", err)
		}
	}
	for branch, id := range readyLines {
		if l, ok := lines[branch]; ok {
			l.ReadyLine = id
		}
	}
	for _, l := range lines {
		facts.Stacks = append(facts.Stacks, *l)
	}
	sort.Slice(facts.Stacks, func(i, j int) bool { return facts.Stacks[i].Branch < facts.Stacks[j].Branch })
	if len(open) > 0 {
		lctx, endLanding := tracing.Start(ctx, "facts.landing", attribute.Int("open_reviews", len(open)))
		loadLandingFacts(lctx, bare, baseBranch, open, func(branch string) string { return snap.heads[branch] }, facts)
		endLanding()
	}
	return nil
}

// loadLandingFacts reads the landing policy files, which open reviews
// change an owner-controlled file, when the policy has path rules, each
// open review's changed files, and what they change for policy.star
// (policyChangesOf). Every failure fails toward "blocked":
// an unreadable policy is reported in ConfigErr, a failed diff counts as
// touching a policy file (an owner's LGTM needed), and a review whose
// files can't be listed is held to the strictest path rule. Either marks the facts
// Partial, so the caller does not cache them and the next view retries.
func loadLandingFacts(ctx context.Context, bare, baseBranch string, open []store.Record, baseTip func(branch string) string, facts *gitserver.RepoFacts) {
	sctx, endStep := tracing.Start(ctx, "facts.config")
	facts.Config, facts.ConfigErr = readConfig(sctx, bare, baseBranch)
	endStep()
	if facts.ConfigErr != nil {
		log.WarnContext(ctx, "dashboard landing policy unreadable", "repo", bare, "err", facts.ConfigErr)
		facts.Partial = true
	}
	// Memoized per patchset in reviewpolicy, so a push only diffs the
	// reviews it changed.
	sctx, endStep = tracing.Start(ctx, "facts.touches_config")
	facts.TouchesConfig = map[string]bool{}
	for _, r := range open {
		touches, err := reviewpolicy.ReviewTouchesOwnersFile(sctx, bare, r.Review)
		if err != nil {
			log.WarnContext(ctx, "dashboard policy-file check; assuming it touches one", "review", r.Review.ReviewID, "err", err)
			touches = true
			facts.Partial = true
		}
		facts.TouchesConfig[r.Review.ReviewID] = touches
	}
	endStep()
	if facts.ConfigErr == nil && reviewpolicy.NeedsChangedFiles(facts.Config[reviewpolicy.PolicyPath]) {
		sctx, endStep = tracing.Start(ctx, "facts.changed_files")
		files, ok := changedFilesOfReviews(sctx, bare, recordReviews(open), func(*store.Review) bool { return true })
		endStep()
		facts.ChangedFiles = files
		if !ok {
			facts.Partial = true
		}
	}
	if facts.ConfigErr == nil {
		sctx, endStep = tracing.Start(ctx, "facts.policy_changes")
		changes, ok := policyChangesOf(sctx, bare, facts.Config[policyscript.Path] != nil, facts.TouchesConfig, recordReviews(open), baseTip)
		endStep()
		facts.PolicyChanges = changes
		if !ok {
			facts.Partial = true
		}
	}
}

// readConfig reads the landing policy files on baseBranch.
func readConfig(ctx context.Context, bare, baseBranch string) (gitserver.ConfigFiles, error) {
	bodies, err := reviewpolicy.ReadConfigAt(ctx, bare, "refs/heads/"+baseBranch)
	if err != nil {
		return nil, err
	}
	cfg := gitserver.ConfigFiles{}
	for i, p := range reviewpolicy.ConfigPaths {
		if bodies[i] != nil {
			cfg[p] = bodies[i]
		}
	}
	return cfg, nil
}

// loadUncovered finds, for every live branch with a stack manifest, the
// commits pushed above its top manifest review: the same segment the repo
// home and the uncovered-diff page show. bodies are the manifests (blobs)
// of branches, read in one cat-file batch by the caller; only a branch whose
// tip moved past its top review costs a rev-list. A manifest that cannot be read or names a pruned tip leaves its
// branch without a segment and reports why in UncoveredErr, never failing
// the repo.
func loadUncovered(ctx context.Context, h *store.Handle, bare string, snap refSnapshot, branches, blobs []string, bodies [][]byte, authors map[string]string, line func(string) *gitserver.StackSummary) {
	revLists := 0
	defer func() { trace.SpanFromContext(ctx).SetAttributes(attribute.Int("rev_lists", revLists)) }()
	for i, branch := range branches {
		if bodies[i] == nil {
			line(branch).UncoveredErr = fmt.Errorf("manifest blob %s missing", blobs[i])
			continue
		}
		var m manifest.Manifest
		if err := json.Unmarshal(bodies[i], &m); err != nil {
			line(branch).UncoveredErr = fmt.Errorf("parse manifest: %w", err)
			continue
		}
		if len(m.Reviews) == 0 {
			continue
		}
		line(branch).Stacked = true
		base := strings.TrimSpace(m.Reviews[len(m.Reviews)-1].TipSHA)
		tip := snap.heads[branch]
		if base == "" || base == tip {
			continue
		}
		revLists++
		count, tipAt, subject, err := commitsAbove(ctx, bare, base, tip)
		if err != nil {
			// A manifest naming a pruned or foreign tip hides only this
			// branch's segment, never the whole repo.
			log.WarnContext(ctx, "dashboard uncovered commits", "branch", branch, "err", err)
			line(branch).UncoveredErr = err
			continue
		}
		if count == 0 {
			continue
		}
		l := line(branch)
		l.Uncovered = &gitserver.Segment{BaseSHA: base, TipSHA: tip, Commits: count, Subject: subject, TipTime: tipAt}
		for _, row := range m.Reviews {
			if a := authors[row.ReviewID]; a != "" {
				l.Author = a
				break
			}
		}
		if l.Author == "" {
			// Every review of the stack already landed or was abandoned:
			// the top one still names who carved it.
			if rv, _, err := h.LoadReview(ctx, m.Reviews[len(m.Reviews)-1].ReviewID); err == nil {
				l.Author = rv.AuthorULID
			}
		}
	}
}

// commitsAbove counts the commits in base..tip and returns the tip's
// committer time and subject.
func commitsAbove(ctx context.Context, bare, base, tip string) (int, time.Time, string, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"rev-list", "--format=%ct %s", "--end-of-options", base+".."+tip).Output()
	if err != nil {
		return 0, time.Time{}, "", fmt.Errorf("rev-list %s..%s: %w", base, tip, err)
	}
	count := 0
	var tipAt time.Time
	subject := ""
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(line, "commit ") {
			count++
			continue
		}
		if count == 1 && tipAt.IsZero() {
			ct, subj, _ := strings.Cut(line, " ")
			if at, ok := unixTime(ct); ok {
				tipAt = at
				subject = strings.TrimSpace(subj)
			}
		}
	}
	return count, tipAt, subject, nil
}

// catBlobs reads the given blobs in one cat-file --batch. A missing object
// leaves a nil body at its index.
func catBlobs(ctx context.Context, bare string, shas []string) ([][]byte, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "--batch")
	cmd.Stdin = strings.NewReader(strings.Join(shas, "\n") + "\n")
	var errb bytes.Buffer
	cmd.Stderr = &errb
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("cat-file --batch: %w", err)
	}
	br := bufio.NewReader(stdout)
	out := make([][]byte, len(shas))
	var readErr error
	for i := range shas {
		header, err := br.ReadString('\n')
		if err != nil {
			readErr = fmt.Errorf("cat-file --batch header: %w: %s", err, strings.TrimSpace(errb.String()))
			break
		}
		fields := strings.Fields(header)
		if len(fields) == 2 && fields[1] == "missing" {
			continue
		}
		if len(fields) != 3 {
			readErr = fmt.Errorf("cat-file --batch: unexpected header %q", header)
			break
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil {
			readErr = fmt.Errorf("cat-file --batch size %q: %w", fields[2], err)
			break
		}
		body := make([]byte, size+1) // trailing newline
		if _, err := io.ReadFull(br, body); err != nil {
			readErr = fmt.Errorf("cat-file --batch body: %w", err)
			break
		}
		out[i] = body[:size]
	}
	if readErr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, readErr
	}
	if err := cmd.Wait(); err != nil {
		return nil, errors.Join(fmt.Errorf("cat-file --batch: %w", err), errors.New(strings.TrimSpace(errb.String())))
	}
	return out, nil
}

// newestBranchTipTime is the committer time of the most recently committed
// branch tip: the repo's "last push" as far as git can tell.
func newestBranchTipTime(ctx context.Context, bare string) (time.Time, error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"for-each-ref", "--sort=-committerdate", "--count=1", "--format=%(committerdate:unix)", "refs/heads/").Output()
	if err != nil {
		return time.Time{}, fmt.Errorf("newest branch tip: %w", err)
	}
	raw := strings.TrimSpace(string(out))
	if raw == "" {
		return time.Time{}, nil
	}
	secs, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse committer date %q: %w", raw, err)
	}
	return time.Unix(secs, 0).UTC(), nil
}
