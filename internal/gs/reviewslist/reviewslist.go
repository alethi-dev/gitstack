// Package reviewslist implements `gs review list`, a flat list of reviews across
// the repo with optional author/branch/status filters. State tags are limited
// in this first cut to open|merged|abandoned (richer derivation deferred —
// would require per-review LGTM/thread fetches).
package reviewslist

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/lane"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

type row struct {
	ID     string `json:"id"`
	Branch string `json:"branch"`
	Title  string `json:"title"`
	Tag    string `json:"status"`
}

type Options struct {
	All        bool
	Mine       bool
	Reviewing  bool
	Branch     string
	Author     string
	StatusFlag string
	Repo       string
	// Me is the authenticated user's ULID; required for the default filter
	// and the --mine / --reviewing flags. Empty disables those filters.
	Me string
}

func Run(ctx context.Context, cfg *config.Config, opts Options, r *render.Renderer) error {
	c := reviewclient.New(cfg)
	q := url.Values{}
	if opts.Branch != "" {
		q.Set("branch", lane.Key(ctx, opts.Branch))
	}
	if opts.Author != "" {
		q.Set("author", opts.Author)
	}
	switch {
	case opts.StatusFlag == "merged":
		q.Set("status", "landed")
	case opts.StatusFlag == "abandoned":
		q.Set("status", "abandoned")
	case opts.All:
		// no status filter
	default:
		q.Set("status", "open")
	}

	var out struct {
		Reviews []reviewclient.ReviewSummary `json:"reviews"`
	}
	path := "/repos/" + opts.Repo + "/reviews"
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	if err := c.Do(ctx, "GET", path, nil, &out); err != nil {
		return err
	}

	rows := make([]row, 0, len(out.Reviews))
	for _, rs := range out.Reviews {
		if !keep(rs, opts) {
			continue
		}
		tag := "open"
		switch rs.Status {
		case "landed":
			tag = "merged"
		case "abandoned":
			tag = "abandoned"
		}
		rows = append(rows, row{ID: rs.ReviewID, Branch: rs.BranchName, Title: rs.Title, Tag: tag})
	}
	return renderList(r, rows)
}

// keep reports whether a review passes the client-side author/reviewer filter.
// By default every review is listed regardless of the caller, mirroring the web
// UI; --mine and --reviewing narrow to reviews the caller authored or reviews.
// --all, or a missing caller ULID (opts.Me == ""), disables the narrowing.
func keep(r reviewclient.ReviewSummary, opts Options) bool {
	if opts.All || opts.Me == "" {
		return true
	}
	isMine := r.Author.ULID == opts.Me
	isReviewer := hasReviewer(r.Reviewers, opts.Me)
	switch {
	case opts.Mine && !isMine:
		return false
	case opts.Reviewing && !isReviewer:
		return false
	}
	return true
}

func hasReviewer(reviewers []reviewclient.Identity, me string) bool {
	for _, r := range reviewers {
		if r.ULID == me {
			return true
		}
	}
	return false
}

// renderList writes the review list: cyan id, branch, the title as the single
// flexible column (dim, truncated to fit the terminal), and a state-colored
// status word (open=yellow, merged=green, abandoned=red). --json emits the rows.
func renderList(r *render.Renderer, rows []row) error {
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(rows)
	}
	if len(rows) == 0 {
		_, err := io.WriteString(r.Out(), "no reviews match the current filter.\n")
		return err
	}
	tb := render.NewTable(r.Width())
	tb.Flexible(2) // title
	for _, rw := range rows {
		tb.Row(r.ID(rw.ID), rw.Branch, r.Dim(render.SafeLine(rw.Title)), r.State(rw.Tag))
	}
	var sb strings.Builder
	for _, ln := range tb.Lines() {
		sb.WriteString(ln)
		sb.WriteByte('\n')
	}
	_, err := io.WriteString(r.Out(), sb.String())
	return err
}
