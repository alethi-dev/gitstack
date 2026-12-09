// Package statuscmd implements `gs status` — short, local-only output
// answering "where am I and what's in my working tree?". No server calls.
package statuscmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/gsstate"
	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type view struct {
	Banner         string // pre-rendered "! ...\n  next: ...\n"; empty when clean
	Branch         string
	DetachedAt     string // short HEAD commit, when no branch is known (a paused operation)
	ReviewID       string
	ReviewTotal    int
	NoReviews      bool
	NoCommits      bool // the branch is unborn: nothing committed yet
	PorcelainLines []string
}

type statusJSON struct {
	Branch      string   `json:"branch"`
	Review      string   `json:"review,omitempty"`
	ReviewTotal int      `json:"review_total,omitempty"`
	Clean       bool     `json:"clean"`
	Changes     []string `json:"changes,omitempty"`
}

// render collapses status to a single line: "on <branch> · <review> of N ·
// clean|<n> changed". The recovery banner (a problem state) still prints
// above it, and -v expands the working-tree detail.
func renderStatus(r *render.Renderer, v view) string {
	var sb strings.Builder
	if v.Banner != "" {
		sb.WriteString(r.Bad(strings.TrimRight(v.Banner, "\n")))
		sb.WriteByte('\n')
	}

	parts := []string{"on " + r.Bold(v.Branch)}
	if v.Branch == "" && v.DetachedAt != "" {
		parts = []string{"detached at " + r.Bold(v.DetachedAt)}
	}
	switch {
	case v.NoCommits:
		parts = append(parts, r.Dim("no commits yet"))
	case v.NoReviews:
		parts = append(parts, r.Dim("no reviews"))
	case v.ReviewID != "" && v.ReviewTotal > 0:
		parts = append(parts, r.ID(v.ReviewID)+r.Dim(fmt.Sprintf(" of %d", v.ReviewTotal)))
	case v.ReviewID != "":
		parts = append(parts, r.ID(v.ReviewID))
	}
	if len(v.PorcelainLines) == 0 {
		parts = append(parts, r.State("clean"))
	} else {
		parts = append(parts, r.Warn(changedLabel(len(v.PorcelainLines))))
	}
	sb.WriteString(strings.Join(parts, " · "))
	sb.WriteByte('\n')

	if r.Verbose() {
		for _, l := range v.PorcelainLines {
			sb.WriteString(l)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func changedLabel(n int) string {
	if n == 1 {
		return "1 changed"
	}
	return fmt.Sprintf("%d changed", n)
}

func Run(ctx context.Context, r *render.Renderer, workdir string) error {
	v, err := collect(ctx, workdir)
	if err != nil {
		return err
	}
	if r.JSON() {
		return json.NewEncoder(r.Out()).Encode(statusJSON{
			Branch:      v.Branch,
			Review:      v.ReviewID,
			ReviewTotal: v.ReviewTotal,
			Clean:       len(v.PorcelainLines) == 0,
			Changes:     v.PorcelainLines,
		})
	}
	_, err = io.WriteString(r.Out(), renderStatus(r, v))
	return err
}

func collect(ctx context.Context, workdir string) (view, error) {
	v := view{}

	if b, err := exec.CommandContext(ctx, "git", "-C", workdir, "symbolic-ref", "--quiet", "--short", "HEAD").Output(); err == nil {
		v.Branch = strings.TrimSpace(string(b))
	} else {
		// A rebase paused on a conflict detaches HEAD; the paused
		// operation's state names its branch.
		if st, err := gsstate.Read(workdir); err == nil {
			v.Branch = st.PausedBranch()
		}
		if v.Branch == "" {
			if b, err := manifest.LoadLastBranch(workdir); err == nil {
				v.Branch = b
			}
		}
		// A bisect detaches HEAD; it records the branch it started on.
		if start, ok := gsstate.BisectStart(workdir); ok && v.Branch == "" {
			v.Branch = start
		}
	}

	if rs, derr := repostate.Detect(ctx, repostate.Opts{Workdir: workdir, SkipServer: true}); derr == nil {
		if recErr := rs.MustBeClean(); recErr != nil {
			v.Banner = "! " + recErr.Error() + "\n"
		}
	}
	if v.Branch == "" {
		// With a banner to show, the detached commit is enough to say
		// where HEAD is; without one there is nothing to report.
		if v.Banner == "" {
			return v, fmt.Errorf("not on a branch and no recorded gs checkout")
		}
		if out, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--short", "HEAD").Output(); err == nil {
			v.DetachedAt = strings.TrimSpace(string(out))
		}
	}

	headSHA, err := exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "HEAD").Output()
	if err != nil {
		if exec.CommandContext(ctx, "git", "-C", workdir, "rev-parse", "--git-dir").Run() != nil {
			return v, fmt.Errorf("rev-parse HEAD: %w", err)
		}
		v.NoCommits = true
	}
	head := strings.TrimSpace(string(headSHA))

	m, err := manifest.Load(workdir)
	switch {
	case err == manifest.ErrNotFound:
		v.NoReviews = true
	case err != nil:
		return v, fmt.Errorf("manifest: %w", err)
	default:
		v.ReviewTotal = len(m.Reviews)
		for _, row := range m.Reviews {
			if row.TipSHA == head {
				v.ReviewID = row.ReviewID
				break
			}
		}
	}

	pout, err := exec.CommandContext(ctx, "git", "-C", workdir, "status", "--porcelain=v1").Output()
	if err != nil {
		return v, fmt.Errorf("git status: %w", err)
	}
	for _, l := range strings.Split(strings.TrimRight(string(pout), "\n"), "\n") {
		if l == "" {
			continue
		}
		v.PorcelainLines = append(v.PorcelainLines, l)
	}

	return v, nil
}
