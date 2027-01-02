package local

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// What a rewrite changes, for its page: one rewrite, and its commits. The
// new history is read from the store set aside for it while it waits, and
// from the repo once it is applied.

// GetRewrite implements gitserver.Rewrites.
func (s *Server) GetRewrite(ctx context.Context, repo gitserver.RepoID, id string) (gitserver.Rewrite, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.GetRewrite")
	defer endSpan()
	var none gitserver.Rewrite
	p, admin, _, err := s.rewriteParts(repo)
	if err != nil {
		return none, err
	}
	raw, err := findRewrite(ctx, admin, store.Repo{ID: repo.ID, Bare: p}, id)
	if err != nil {
		return none, err
	}
	rw, err := toRewrite(raw)
	if err != nil {
		return rw, err
	}
	if !rewriteWaits(raw) {
		allowed, err := admin.AllowedFiles(ctx, store.Repo{ID: repo.ID, Bare: p}, id)
		rw.Allowed = toRemovedFiles(allowed)
		return rw, err
	}
	rw.Moved, err = readBare(ctx, s, repo, func(dir string) ([]string, error) {
		now, _, err := refsAndHead(ctx, dir)
		return rewrite.Moved(now, raw.Refs), err
	})
	return rw, err
}

// rewriteWaits is whether rw can still be confirmed.
func rewriteWaits(rw store.Rewrite) bool {
	return rw.State == store.RewriteVerified && !rewriteExpired(rw.CreatedAt)
}

// viewNewHistory opens rw's new history for a read; nil when nothing serves
// it, because the rewrite was dropped or taken back.
func (s *Server) viewNewHistory(ctx context.Context, sw repolock.Switcher, repo gitserver.RepoID, rw store.Rewrite) (repolock.View, error) {
	switch {
	case rewriteWaits(rw):
		v, err := sw.OpenStaged(ctx, rw.NewStore)
		if err != nil {
			return nil, readErr(err)
		}
		return v, nil
	case rw.State == store.RewriteSwitched || rw.State == store.RewriteDone:
		return s.viewRepo(ctx, repo)
	}
	return nil, nil
}

// viewRewrite opens the repo joined with the history that a waiting rewrite
// would give it: a bare repo with no refs, which borrows the objects of both.
// That is what it takes to diff a commit with the one that replaces it.
func (s *Server) viewRewrite(ctx context.Context, repo gitserver.RepoID, id string) (repolock.View, error) {
	p, admin, sw, err := s.rewriteParts(repo)
	if err != nil {
		return nil, err
	}
	rw, err := findRewrite(ctx, admin, store.Repo{ID: repo.ID, Bare: p}, id)
	if err != nil {
		return nil, err
	}
	if !rewriteWaits(rw) {
		return nil, refuseRewrite(gitserver.RewriteNotFound, "no rewrite waits by that id")
	}
	v := &joinedView{}
	if v.now, err = s.viewRepo(ctx, repo); err != nil {
		return nil, err
	}
	if v.next, err = sw.OpenStaged(ctx, rw.NewStore); err != nil {
		v.Close()
		return nil, readErr(err)
	}
	if err := v.join(ctx); err != nil {
		v.Close()
		return nil, err
	}
	return v, nil
}

// RewriteFiles implements gitserver.Rewrites.
func (s *Server) RewriteFiles(ctx context.Context, repo gitserver.RepoID, id string, limit int) ([]gitserver.RewrittenFileChange, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.RewriteFiles")
	defer endSpan()
	rw, err := s.GetRewrite(ctx, repo, id)
	if err != nil {
		return nil, err
	}
	v, err := s.viewRewrite(ctx, repo, id)
	if err != nil {
		return nil, err
	}
	defer v.Close()
	type pair struct{ old, new string }
	var tip pair
	if rw.Report.Files = rw.Report.Files[:min(limit, len(rw.Report.Files))]; len(rw.Report.Files) > 0 && rw.Report.Files[0].Old == "" {
		head, err := readBare(ctx, s, repo, func(dir string) (string, error) {
			_, head, err := refsAndHead(ctx, dir)
			return head, err
		})
		if err != nil {
			return nil, err
		}
		for _, r := range rw.Report.Refs {
			if r.Name == "refs/heads/"+head {
				tip = pair{r.Old, r.New}
			}
		}
	}
	changes := map[pair]map[string]gitserver.FileChange{{}: nil}
	var out []gitserver.RewrittenFileChange
	for _, f := range rw.Report.Files {
		at := pair{f.Old, f.New}
		if f.Old == "" {
			at = tip
		}
		byPath, read := changes[at]
		if !read {
			list, err := cachedFileList(ctx, v.Dir(), at.old, at.new)
			if err != nil {
				return nil, err
			}
			byPath = make(map[string]gitserver.FileChange, len(list))
			for _, c := range list {
				byPath[c.Path] = c
			}
			changes[at] = byPath
		}
		// The source of a rename is listed with the file it became.
		if c, ok := byPath[f.Path]; ok {
			out = append(out, gitserver.RewrittenFileChange{FileChange: c, Old: at.old, New: at.new})
		}
	}
	return out, nil
}

type joinedView struct {
	now, next repolock.View
	dir       string
}

func (v *joinedView) join(ctx context.Context) error {
	var err error
	if v.dir, err = repolock.WorkDir("compare"); err != nil {
		return err
	}
	if _, err := gitBytes(ctx, v.dir, "init", "--quiet", "--bare"); err != nil {
		return err
	}
	both := filepath.Join(v.now.Dir(), "objects") + "\n" + filepath.Join(v.next.Dir(), "objects") + "\n"
	return os.WriteFile(filepath.Join(v.dir, "objects", "info", "alternates"), []byte(both), 0o600)
}

func (v *joinedView) Dir() string { return v.dir }

func (v *joinedView) Recover(ctx context.Context, err error) bool { return v.now.Recover(ctx, err) }

func (v *joinedView) Close() {
	if v.dir != "" {
		os.RemoveAll(v.dir)
	}
	if v.next != nil {
		v.next.Close()
	}
	v.now.Close()
}

// RewriteCommits implements gitserver.Rewrites.
func (s *Server) RewriteCommits(ctx context.Context, req gitserver.RewriteCommitsRequest) ([]gitserver.RewrittenBranch, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.RewriteCommits")
	defer endSpan()
	p, admin, sw, err := s.rewriteParts(req.Repo)
	if err != nil {
		return nil, err
	}
	rec := store.Repo{ID: req.Repo.ID, Bare: p}
	raw, err := findRewrite(ctx, admin, rec, req.ID)
	if err != nil {
		return nil, err
	}
	v, err := s.viewNewHistory(ctx, sw, req.Repo, raw)
	if err != nil || v == nil {
		return nil, err
	}
	defer v.Close()
	full, err := admin.LoadRewrite(ctx, rec, req.ID)
	if err != nil {
		return nil, err
	}
	list, err := rewriteCommits(ctx, v.Dir(), full, req)
	if err != nil {
		return nil, err
	}
	s.nameLandedReviews(ctx, req.Repo, rewriteWaits(raw), list)
	return list, nil
}

func rewriteCommits(ctx context.Context, dir string, rw store.NewRewrite, req gitserver.RewriteCommitsRequest) ([]gitserver.RewrittenBranch, error) {
	_, head, err := refsAndHead(ctx, dir)
	if err != nil {
		return nil, err
	}
	refs, err := rewrittenRefs(rw, head)
	if err != nil {
		return nil, err
	}
	olds := map[string][]string{}
	for _, old := range slices.Sorted(maps.Keys(rw.Commits)) {
		to := rw.Commits[old].SHA
		olds[to] = append(olds[to], old)
	}
	branches, err := groupCommits(ctx, dir, refs, olds)
	if err != nil {
		return nil, err
	}
	if req.Ref != "" {
		i := slices.IndexFunc(branches, func(b gitserver.RewrittenBranch) bool { return b.Ref == req.Ref })
		if i < 0 {
			return nil, nil
		}
		branches = branches[i : i+1]
	}
	left := req.Limit
	for i := range branches {
		b := &branches[i]
		b.Commits = b.Commits[min(req.Skip, len(b.Commits)):]
		b.Commits = b.Commits[:min(left, len(b.Commits))]
		left -= len(b.Commits)
	}
	return branches, nameCommits(ctx, dir, branches)
}

// rewrittenRef is a ref whose commits a rewrite changed, at its new value.
type rewrittenRef struct{ name, tip, review string }

// rewrittenRefs is every one of them, in the order commits are listed.
func rewrittenRefs(rw store.NewRewrite, head string) ([]rewrittenRef, error) {
	var report gitserver.RewriteReport
	if err := json.Unmarshal(rw.Report, &report); err != nil {
		return nil, fmt.Errorf("rewrite %s: its report: %w", rw.ID, err)
	}
	var out []rewrittenRef
	for _, r := range report.Refs {
		out = append(out, rewrittenRef{name: r.Name, tip: r.New})
	}
	for name, old := range rw.Refs {
		rest, ok := strings.CutPrefix(name, gitserver.RewrittenInReviews+"/")
		if to, changed := rw.Commits[old]; ok && changed {
			id, _, _ := strings.Cut(rest, "/")
			out = append(out, rewrittenRef{name: name, tip: to.SHA, review: id})
		}
	}
	rank := func(name string) int {
		switch {
		case name == "refs/heads/"+head:
			return 0
		case strings.HasPrefix(name, "refs/heads/"):
			return 1
		case strings.HasPrefix(name, "refs/lanes/"):
			return 2
		case strings.HasPrefix(name, "refs/tags/"):
			return 3
		}
		return 4
	}
	slices.SortFunc(out, func(a, b rewrittenRef) int {
		if d := rank(a.name) - rank(b.name); d != 0 {
			return d
		}
		return strings.Compare(a.name, b.name)
	})
	return out, nil
}

// groupCommits lists the commits of olds that refs reach, each under the
// first ref that does, newest first. A ref that is gone since is passed
// over.
func groupCommits(ctx context.Context, dir string, refs []rewrittenRef, olds map[string][]string) ([]gitserver.RewrittenBranch, error) {
	var tips strings.Builder
	for _, r := range refs {
		tips.WriteString(r.tip + "\n")
	}
	out, err := gitBytesIn(ctx, dir, tips.String(), "rev-list", "--topo-order", "--parents", "--ignore-missing", "--stdin")
	if err != nil {
		return nil, err
	}
	var order []string
	parents := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		// Above a commit that kept its id, none changed.
		if f := strings.Fields(line); olds[f[0]] != nil {
			order, parents[f[0]] = append(order, f[0]), f[1:]
		}
	}
	peeled, err := peelTags(ctx, dir, refs)
	if err != nil {
		return nil, err
	}
	under, review := map[string]int{}, map[string]string{}
	var branches []gitserver.RewrittenBranch
	for _, r := range refs {
		name := r.name
		if r.review != "" {
			name = gitserver.RewrittenInReviews
		}
		tip := r.tip
		if to := peeled[tip]; to != "" {
			tip = to
		}
		if r.review != "" && review[tip] == "" {
			review[tip] = r.review
		}
		at := len(branches) - 1
		if at < 0 || branches[at].Ref != name {
			branches, at = append(branches, gitserver.RewrittenBranch{Ref: name}), at+1
		}
		for next := []string{tip}; len(next) > 0; {
			sha := next[len(next)-1]
			next = next[:len(next)-1]
			if _, seen := under[sha]; seen || parents[sha] == nil {
				continue
			}
			under[sha] = at
			next = append(next, parents[sha]...)
		}
	}
	for _, sha := range order {
		at, ok := under[sha]
		if !ok {
			continue
		}
		b := &branches[at]
		for _, old := range olds[sha] {
			b.Commits = append(b.Commits, gitserver.RewrittenCommit{Old: old, New: sha, ReviewID: review[sha]})
		}
		b.Total = len(b.Commits)
	}
	return slices.DeleteFunc(branches, func(b gitserver.RewrittenBranch) bool { return b.Total == 0 }), nil
}

// peelTags gives the commit of each annotated tag among refs.
func peelTags(ctx context.Context, dir string, refs []rewrittenRef) (map[string]string, error) {
	var ask strings.Builder
	var tags []string
	for _, r := range refs {
		if strings.HasPrefix(r.name, "refs/tags/") {
			tags = append(tags, r.tip)
			ask.WriteString(r.tip + "^{commit}\n")
		}
	}
	if len(tags) == 0 {
		return nil, nil
	}
	out, err := gitBytesIn(ctx, dir, ask.String(), "cat-file", "--batch-check=%(objectname) %(objecttype)")
	if err != nil {
		return nil, err
	}
	peeled := map[string]string{}
	for i, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if oid, kind, _ := strings.Cut(line, " "); i < len(tags) && kind == "commit" {
			peeled[tags[i]] = oid
		}
	}
	return peeled, nil
}

// nameCommits fills in the titles.
func nameCommits(ctx context.Context, dir string, branches []gitserver.RewrittenBranch) error {
	var ask strings.Builder
	for _, b := range branches {
		for _, c := range b.Commits {
			ask.WriteString(c.New + "\n")
		}
	}
	if ask.Len() == 0 {
		return nil
	}
	out, err := gitBytesIn(ctx, dir, ask.String(), "log", "--no-walk=unsorted", "--stdin", "--format=%H %s")
	if err != nil {
		return err
	}
	titles := map[string]string{}
	for line := range strings.Lines(string(out)) {
		sha, title, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		titles[sha] = title
	}
	for _, b := range branches {
		for i := range b.Commits {
			b.Commits[i].Title = titles[b.Commits[i].New]
		}
	}
	return nil
}

// nameLandedReviews fills in the review each commit landed with, which the
// records name by its old id until the switch. Without them the list only
// lacks some links.
func (s *Server) nameLandedReviews(ctx context.Context, repo gitserver.RepoID, waits bool, branches []gitserver.RewrittenBranch) {
	var at []*gitserver.RewrittenCommit
	var reqs []gitserver.LandedRequest
	for _, b := range branches {
		for i := range b.Commits {
			c := &b.Commits[i]
			sha := c.New
			if waits {
				sha = c.Old
			}
			at, reqs = append(at, c), append(reqs, gitserver.LandedRequest{Repo: repo, SHA: sha})
		}
	}
	landed, err := s.LandedReviewsOf(ctx, reqs)
	if err != nil {
		log.WarnContext(ctx, "rewrite: the reviews of its commits could not be read", "repo", repo.String(), "err", err)
		return
	}
	for i, recs := range landed {
		if len(recs) > 0 {
			at[i].ReviewID = recs[0].Review.ReviewID
		}
	}
}

// gitBytesIn is gitBytes for a command that reads in.
func gitBytesIn(ctx context.Context, dir, in string, args ...string) ([]byte, error) {
	return gitBytesEnvDir(ctx, dir, "", nil, []byte(in), args...)
}
