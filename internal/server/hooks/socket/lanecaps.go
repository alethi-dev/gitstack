package socket

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// checkLaneCaps refuses a lane push that would take the lane's owner past the
// repo's lane caps (config.LimitsConfig): more open lanes than LaneMaxStacks,
// or more unlanded storage than LaneMaxBytes. Lane objects count against the
// contributor, so a lane cannot grow a repo its owner pays for without bound.
//
// A lane is open while it has a tip and either an open review or no
// review at all (a branch pushed with no stack yet, or one whose first
// push is still being recorded). A lane whose reviews have all landed or
// been abandoned frees its slot, and its objects stop counting. Storage is
// the disk usage reachable from the open lanes' tips (this push's new tip
// in place of its old one) and from no branch.
//
// It runs under the repo's lease, which the push holds until its
// receive-pack exits, so two pushes can never both pass on a count that
// sees neither. The caps are the lane owner's, whoever pushes.
// A delete and an owner branch are never measured. A measurement git or
// the review store cannot make refuses the push: the caps are a limit.
func (s *server) checkLaneCaps(ctx context.Context, req Request, b Batch, h *store.Handle) *refusal {
	st := b.Stack()
	if !st.IsLane() || b.Branch == nil || b.Branch.New == zeroSHA || s.cfg == nil {
		return nil
	}
	limits := s.cfg.Limits
	if limits.LaneMaxStacks <= 0 && limits.LaneMaxBytes <= 0 {
		return nil
	}
	open, err := openLaneTips(ctx, h, req.RepoPath, st.Lane)
	if err != nil {
		log.WarnContext(ctx, "pre-receive: read open lanes", "repo", req.RepoPath, "lane", st.Key(), "err", err)
		return &refusal{code: "lane_caps", msg: "remote: error: your lanes in this repository could not be counted; push again in a moment\n"}
	}
	_, exists := open[st.Key()]
	if n := limits.LaneMaxStacks; n > 0 && !exists && len(open) >= n {
		return &refusal{code: "lane_stacks", msg: fmt.Sprintf(
			"remote: error: you have %d open %s in this repository, the most one contributor may have.\n"+laneCapRemedy,
			len(open), map[bool]string{true: "lane", false: "lanes"}[len(open) == 1])}
	}
	if limits.LaneMaxBytes > 0 {
		open[st.Key()] = b.Branch.New
		used, err := laneDiskUsage(ctx, req, open)
		if err != nil {
			log.WarnContext(ctx, "pre-receive: measure lane storage", "repo", req.RepoPath, "lane", st.Key(), "err", err)
			return &refusal{code: "lane_caps", msg: "remote: error: your lanes' storage could not be measured; push again in a moment\n"}
		}
		if used > limits.LaneMaxBytes {
			return &refusal{code: "lane_storage", msg: fmt.Sprintf(
				"remote: error: your open lanes in this repository would hold %s of unlanded changes.\n"+
					"remote: Lane storage is capped at %s per contributor; make the change smaller, or:\n"+laneCapRemedy,
				mib(used), mib(limits.LaneMaxBytes))}
		}
	}
	return nil
}

// laneCapRemedy is what a contributor at a lane cap can do. Only a
// maintainer lands a lane.
const laneCapRemedy = "remote: Abandon the reviews of one of your lanes (gs review abandon) to free it.\n" +
	"remote: Or ask a maintainer to land one.\n"

// openLaneTips is owner's open lanes in the repo at bare (see
// checkLaneCaps), stack key to tip.
func openLaneTips(ctx context.Context, h *store.Handle, bare, owner string) (map[string]string, error) {
	out, err := gitOutput(ctx, bare, nil, "for-each-ref", "--format=%(objectname) %(refname)", refs.LaneRefPrefix+owner+"/")
	if err != nil {
		return nil, err
	}
	tips := map[string]string{}
	for line := range strings.Lines(string(out)) {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		if st, kind, isStack, perr := refs.ParseStackRef(ref); isStack && kind == stackref.TipRef && perr == nil {
			tips[st.Key()] = sha
		}
	}
	if len(tips) == 0 {
		return tips, nil
	}
	keys := make([]string, 0, len(tips))
	for k := range tips {
		keys = append(keys, k)
	}
	recs, err := store.ListReviews(ctx, h, store.Filter{Branches: keys})
	if err != nil {
		return nil, err
	}
	hasReview, hasOpen := map[string]bool{}, map[string]bool{}
	for _, r := range recs {
		hasReview[r.BranchName] = true
		if r.Status == store.StatusOpen {
			hasOpen[r.BranchName] = true
		}
	}
	for k := range tips {
		if hasReview[k] && !hasOpen[k] {
			delete(tips, k)
		}
	}
	return tips, nil
}

// laneDiskUsage is the disk usage reachable from tips and from no branch,
// read through the push's quarantine so its new objects count.
func laneDiskUsage(ctx context.Context, req Request, tips map[string]string) (int64, error) {
	args := []string{"rev-list", "--objects", "--disk-usage"}
	for _, sha := range tips {
		args = append(args, sha)
	}
	args = append(args, "--not", "--branches")
	out, err := gitOutput(ctx, req.RepoPath, req.GitEnv, args...)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
}

// mib formats n bytes as MiB for a refusal.
func mib(n int64) string {
	return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MiB"
}
