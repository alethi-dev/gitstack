package socket

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
)

// A tag is a release marker that people and tools treat as permanent, so a
// tag push is held to these rules (docs/design/2026-11-22-tags-and-git-verbs.md):
//
//   - it carries only tags, at most maxTagsPerPush (preprocessTags);
//   - a tag is created, never moved: an update of an existing tag is
//     refused (tag_exists), and fixing a wrong tag is a delete, which the
//     app allows repo owners only (gitcallbacks.refAccess), then a create;
//   - its target peels to a commit (tag_not_commit), and that commit has
//     landed: it is on the default branch or on a branch that carries no
//     stack (tag_unlanded), since a commit only in an open review changes
//     its id on the next restack.
//
// A tag push takes no repo lock and writes no review state; the checks read
// the repo as it stands, with the push's quarantined objects (req.GitEnv).

// checkTagBatch judges a tag batch's creates against the repo. Deletes
// pass: who may delete is the app's question. Returns nil when the push
// may go in.
func checkTagBatch(ctx context.Context, req Request, batch Batch, baseBranch string) *refusal {
	existing, err := existingTags(ctx, req, batch.Tags)
	if err != nil {
		return tagReadRefusal(ctx, req, err)
	}
	var landed *landedBranches
	for _, u := range batch.Tags {
		name := strings.TrimPrefix(u.Ref, tagPrefix)
		if u.New == zeroSHA {
			continue
		}
		if have := existing[u.Ref]; u.Old != zeroSHA || have != "" {
			if have == "" {
				have = u.Old
			}
			return &refusal{code: "tag_exists", status: http.StatusConflict, msg: fmt.Sprintf(
				"remote: error: tag_exists: tag %s already exists at %s, and tags never move; a repo owner can delete it with gs tag -d %s, then create it again\n",
				name, shortObj(have), name)}
		}
		commit, ok, err := peelToCommit(ctx, req, u.New)
		if err != nil {
			return tagReadRefusal(ctx, req, err)
		}
		if !ok {
			return &refusal{code: "tag_not_commit", status: http.StatusUnprocessableEntity, msg: fmt.Sprintf(
				"remote: error: tag_not_commit: tag %s points at %s, which is not a commit; a tag must name a commit\n",
				name, shortObj(u.New))}
		}
		if landed == nil {
			if landed, err = readLandedBranches(ctx, req, baseBranch); err != nil {
				return tagReadRefusal(ctx, req, err)
			}
		}
		ok, err = landed.contains(ctx, req, commit)
		if err != nil {
			return tagReadRefusal(ctx, req, err)
		}
		if !ok {
			return &refusal{code: "tag_unlanded", status: http.StatusUnprocessableEntity, msg: fmt.Sprintf(
				"remote: error: tag_unlanded: tag %s points at %s, which has not landed on %s or on a branch with no open stack;\n"+
					"remote: a commit in an open review changes on the next restack. Land the review, then tag the landed commit (gs tag %s origin/%s tags %s's tip)\n",
				name, shortObj(commit), baseBranch, name, baseBranch, baseBranch)}
		}
	}
	return nil
}

// tagReadRefusal refuses a tag push whose checks could not read the repo.
// Nothing was written; a retry may succeed.
func tagReadRefusal(ctx context.Context, req Request, err error) *refusal {
	log.ErrorContext(ctx, "pre-receive: tag checks", "repo", req.RepoPath, "err", err)
	return &refusal{code: "tag_check_failed", status: http.StatusServiceUnavailable,
		msg: "remote: error: the tag could not be checked; push again in a moment\n"}
}

// existingTags returns the current object of each of updates' tags that
// exists in the repo, by full ref.
func existingTags(ctx context.Context, req Request, updates []Update) (map[string]string, error) {
	args := []string{"for-each-ref", "--format=%(refname) %(objectname)"}
	want := make(map[string]bool, len(updates))
	for _, u := range updates {
		want[u.Ref] = true
		args = append(args, u.Ref)
	}
	out, err := gitOutput(ctx, req.RepoPath, nil, args...)
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// A pattern also matches refs below it (refs/tags/v1/x for
		// refs/tags/v1); only the exact ref counts.
		if ref, sha, ok := strings.Cut(line, " "); ok && want[ref] {
			have[ref] = sha
		}
	}
	return have, nil
}

// peelToCommit peels obj (a commit, or a tag object, possibly of another
// tag) to the commit it names. ok is false when it names no commit: a tree,
// a blob, or a tag of one.
func peelToCommit(ctx context.Context, req Request, obj string) (string, bool, error) {
	typ, err := gitOutput(ctx, req.RepoPath, req.GitEnv, "cat-file", "-t", obj)
	if err != nil {
		return "", false, err
	}
	switch strings.TrimSpace(string(typ)) {
	case "commit":
		return obj, true, nil
	case "tag":
	default:
		return "", false, nil
	}
	// rev-parse fails, rather than erring, when the chain ends at a tree
	// or a blob: that is a tag of no commit.
	out, err := gitOutput(ctx, req.RepoPath, req.GitEnv, "rev-parse", "--verify", "--quiet", obj+"^{commit}")
	if err != nil {
		return "", false, nil
	}
	return strings.TrimSpace(string(out)), true, nil
}

// landedBranches is where a tag may point: the default branch and every
// branch that carries no stack (a release branch, which can be a stack's
// base but never holds one). A branch carries a stack when it has a
// manifest ref.
type landedBranches struct {
	base    string
	stacked map[string]bool
}

func readLandedBranches(ctx context.Context, req Request, baseBranch string) (*landedBranches, error) {
	out, err := gitOutput(ctx, req.RepoPath, nil, "for-each-ref", "--format=%(refname)", "refs/gitstack/branches/")
	if err != nil {
		return nil, err
	}
	lb := &landedBranches{base: baseBranch, stacked: map[string]bool{}}
	for _, ref := range strings.Fields(string(out)) {
		if branch, ok := strings.CutSuffix(strings.TrimPrefix(ref, "refs/gitstack/branches/"), "/manifest"); ok {
			lb.stacked[branch] = true
		}
	}
	return lb, nil
}

// contains reports whether commit is reachable from the default branch or
// from a branch with no stack.
func (lb *landedBranches) contains(ctx context.Context, req Request, commit string) (bool, error) {
	// The common case, a tag on the default branch, in one ancestry check.
	if base, err := readRefTip(ctx, req.RepoPath, "refs/heads/"+lb.base); err == nil && base != "" {
		ok, err := isAncestor(ctx, req.RepoPath, req.GitEnv, commit, base)
		if err != nil || ok {
			return ok, err
		}
	}
	out, err := gitOutput(ctx, req.RepoPath, req.GitEnv, "for-each-ref", "--format=%(refname)", "--contains", commit, "refs/heads/")
	if err != nil {
		return false, err
	}
	for _, ref := range strings.Fields(string(out)) {
		branch := strings.TrimPrefix(ref, "refs/heads/")
		if branch == lb.base || !lb.stacked[branch] {
			return true, nil
		}
	}
	return false, nil
}

// shortObj is an object id cut to the length people read.
func shortObj(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
