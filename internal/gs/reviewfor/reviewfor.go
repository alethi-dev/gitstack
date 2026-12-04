// Package reviewfor implements `gs review for <commit>`: the review that
// landed a commit, so a SHA from git log, git blame or the GitHub mirror
// leads straight to its review instead of a guess from the commit log.
package reviewfor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

// Options names the commit to look up.
type Options struct {
	// Repo is the server repo, ns/name.
	Repo string
	// Rev is the commit: a SHA (full or abbreviated) or, when the local
	// clone has it, any revision git resolves (HEAD~2, a tag).
	Rev string
	// Workdir is the local clone Rev resolves in; "" skips that.
	Workdir string
}

// response is the server's answer.
type response struct {
	Commit string `json:"commit"`
	Match  string `json:"match"`
	URL    string `json:"url"`
	Review struct {
		ReviewID        string `json:"review_id"`
		Title           string `json:"title"`
		Status          string `json:"status"`
		BranchName      string `json:"branch_name"`
		BaseBranch      string `json:"base_branch"`
		LandedAt        string `json:"landed_at"`
		LandedMergeKind string `json:"landed_merge_kind"`
		LandedCommitSHA string `json:"landed_commit_sha"`
	} `json:"review"`
}

// jsonOut is what --json prints.
type jsonOut struct {
	Commit          string `json:"commit"`
	ReviewID        string `json:"review_id"`
	Title           string `json:"title"`
	Status          string `json:"status"`
	URL             string `json:"url"`
	Match           string `json:"match"`
	Branch          string `json:"branch,omitempty"`
	BaseBranch      string `json:"base_branch,omitempty"`
	MergeKind       string `json:"merge_kind,omitempty"`
	LandedAt        string `json:"landed_at,omitempty"`
	LandedCommitSHA string `json:"landed_commit_sha,omitempty"`
}

// Run looks the commit up and prints its review.
func Run(ctx context.Context, cfg *config.Config, opts Options, r *render.Renderer) error {
	sha, err := resolve(ctx, opts.Workdir, opts.Rev)
	if err != nil {
		return err
	}
	var out response
	path := "/repos/" + opts.Repo + "/commit/" + url.PathEscape(sha) + "/review"
	if err := reviewclient.New(cfg).Do(ctx, "GET", path, nil, &out); err != nil {
		switch {
		case reviewclient.IsErrorCode(err, "not_landed"):
			return fmt.Errorf("commit %s was not landed through a GitStack review: it was pushed straight to the branch, or predates the repo's move to GitStack", short(sha))
		case reviewclient.IsErrorCode(err, "commit_not_found"):
			return fmt.Errorf("%s has no single commit matching %s; check the id, or push the commit first", opts.Repo, sha)
		}
		var apiErr *reviewclient.APIError
		if errors.As(err, &apiErr) && apiErr.Status == 404 && apiErr.Code == "" {
			return fmt.Errorf("this server cannot look up commits yet; gs review for needs a newer server")
		}
		return err
	}
	rv := out.Review
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(jsonOut{
			Commit: out.Commit, ReviewID: rv.ReviewID, Title: rv.Title, Status: rv.Status,
			URL: out.URL, Match: out.Match, Branch: rv.BranchName, BaseBranch: rv.BaseBranch,
			MergeKind: rv.LandedMergeKind, LandedAt: rv.LandedAt, LandedCommitSHA: rv.LandedCommitSHA,
		})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", r.ID(render.SafeLine(rv.ReviewID)), render.SafeLine(rv.Title))
	status := rv.Status
	if rv.LandedMergeKind != "" {
		status += " (" + rv.LandedMergeKind + ")"
	}
	if rv.LandedAt != "" {
		status += " " + rv.LandedAt
	}
	fmt.Fprintf(&b, "status: %s\n", render.SafeLine(status))
	fmt.Fprintf(&b, "url: %s\n", render.SafeLine(out.URL))
	if out.Match == "landed_commit" {
		fmt.Fprintf(&b, "commit: %s is the review's landed commit\n", render.SafeLine(short(out.Commit)))
	} else {
		fmt.Fprintf(&b, "commit: %s landed with the review (landed commit %s)\n", render.SafeLine(short(out.Commit)), render.SafeLine(short(rv.LandedCommitSHA)))
	}
	_, err = r.Out().Write([]byte(b.String()))
	return err
}

// resolve turns rev into a commit id with the local clone when it can, so
// HEAD~2 or a tag work too. A hex rev the clone lacks (a SHA copied from
// the GitHub mirror before a fetch) goes to the server as typed.
func resolve(ctx context.Context, wd, rev string) (string, error) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "", fmt.Errorf("usage: gs review for <commit>")
	}
	if wd != "" {
		cmd := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
		if out, err := cmd.Output(); err == nil {
			if sha := strings.TrimSpace(string(out)); sha != "" {
				return sha, nil
			}
		}
	}
	if !isHex(rev) || len(rev) < 4 || len(rev) > 64 {
		return "", fmt.Errorf("%q is not a commit here; pass a commit id (at least 4 hex digits)", rev)
	}
	return strings.ToLower(rev), nil
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return false
		}
	}
	return true
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
