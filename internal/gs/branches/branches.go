// Package branches implements `gs branch`, a branch overview with GitStack
// stack context: local branches by default, remote-tracking branches with
// Remotes, both with All.
package branches

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

type Options struct {
	Workdir string
	// Remote is the remote local branches are compared against when they
	// have no configured upstream.
	Remote string
	// Remotes lists remote-tracking branches instead of local ones (git -r).
	Remotes bool
	// All lists local branches followed by remote-tracking ones (git -a).
	All bool
}

type Branch struct {
	Name        string `json:"name"`
	Current     bool   `json:"current"`
	SHA         string `json:"sha"`
	Subject     string `json:"subject,omitempty"`
	ReviewCount int    `json:"review_count"`
	Upstream    string `json:"upstream,omitempty"`
	Track       string `json:"track,omitempty"`
	// Remote marks a remote-tracking branch; Name is then "<remote>/<branch>".
	Remote bool `json:"remote,omitempty"`
}

func Run(ctx context.Context, r *render.Renderer, opts Options) error {
	rows, err := Collect(ctx, opts)
	if err != nil {
		return err
	}
	return RenderBranches(r, rows, emptyMessage(opts))
}

func emptyMessage(opts Options) string {
	switch {
	case opts.All:
		return "no branches"
	case opts.Remotes:
		return "no remote branches"
	default:
		return "no local branches"
	}
}

// Collect returns the rows Run renders: local branches (current first, then by
// name) unless Remotes is set, then remote-tracking branches by name when
// Remotes or All is set.
func Collect(ctx context.Context, opts Options) ([]Branch, error) {
	wd := opts.Workdir
	if wd == "" {
		var err error
		wd, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	var rows []Branch
	if opts.All || !opts.Remotes {
		local, err := collectLocal(ctx, wd, opts.Remote)
		if err != nil {
			return nil, err
		}
		rows = append(rows, local...)
	}
	if opts.All || opts.Remotes {
		remote, err := collectRemote(ctx, wd)
		if err != nil {
			return nil, err
		}
		rows = append(rows, remote...)
	}
	return rows, nil
}

func collectLocal(ctx context.Context, wd, remote string) ([]Branch, error) {
	if remote == "" {
		remote = "origin"
	}
	current, _ := gitOut(ctx, wd, "symbolic-ref", "--quiet", "--short", "HEAD")
	raw, err := gitOut(ctx, wd, "for-each-ref", "--format=%(refname:short)%09%(objectname:short)%09%(subject)", "refs/heads")
	if err != nil {
		return nil, fmt.Errorf("list branches: %w", err)
	}
	var rows []Branch
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		for len(parts) < 3 {
			parts = append(parts, "")
		}
		name := parts[0]
		row := Branch{
			Name:        name,
			Current:     name == current,
			SHA:         parts[1],
			Subject:     parts[2],
			ReviewCount: reviewCount(ctx, wd, name, name == current),
		}
		row.Upstream = upstreamFor(ctx, wd, remote, name)
		if row.Upstream != "" {
			row.Track = track(ctx, wd, name, row.Upstream)
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Current != rows[j].Current {
			return rows[i].Current
		}
		return rows[i].Name < rows[j].Name
	})
	return rows, nil
}

// collectRemote lists remote-tracking branches across every remote, skipping
// symbolic refs such as <remote>/HEAD. Review counts come from the local copy
// of the branch's manifest ref, which gs fetches alongside the branch.
func collectRemote(ctx context.Context, wd string) ([]Branch, error) {
	raw, err := gitOut(ctx, wd, "for-each-ref", "--sort=refname",
		"--format=%(refname)%09%(symref)%09%(objectname:short)%09%(subject)", "refs/remotes")
	if err != nil {
		return nil, fmt.Errorf("list remote branches: %w", err)
	}
	var rows []Branch
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 4)
		for len(parts) < 4 {
			parts = append(parts, "")
		}
		if parts[1] != "" {
			continue
		}
		name := strings.TrimPrefix(parts[0], "refs/remotes/")
		_, branch, ok := strings.Cut(name, "/")
		if !ok {
			continue
		}
		rows = append(rows, Branch{
			Name:        name,
			SHA:         parts[2],
			Subject:     parts[3],
			ReviewCount: reviewCount(ctx, wd, branch, false),
			Remote:      true,
		})
	}
	return rows, nil
}

// RenderBranches writes the branch overview: a bold `*` marks the current
// branch, the state column is colored by meaning (review count / sync state),
// the SHA is dim, and the commit subject is the single flexible column that
// gets truncated to fit the terminal.
func RenderBranches(r *render.Renderer, rows []Branch, empty string) error {
	if r.JSON() {
		if rows == nil {
			rows = []Branch{}
		}
		return json.NewEncoder(r.Out()).Encode(rows)
	}
	if len(rows) == 0 {
		_, err := io.WriteString(r.Out(), empty+"\n")
		return err
	}

	// The 2-char marker prefix ("* " / "  ") sits outside the aligned table
	// so the data columns line up regardless of which row is current.
	tableWidth := r.Width()
	if tableWidth > 0 {
		tableWidth -= 2
	}
	tb := render.NewTable(tableWidth)
	tb.Flexible(3) // subject (index 3 within the table cells)

	markers := make([]string, 0, len(rows))
	for _, row := range rows {
		marker := "  "
		name := row.Name
		if row.Current {
			marker = r.Bold("* ")
			name = r.Bold(row.Name)
		}
		markers = append(markers, marker)
		cells := []string{name, r.State(branchState(row)), r.Dim(row.SHA)}
		if row.Subject != "" {
			cells = append(cells, r.Dim(row.Subject))
		}
		tb.Row(cells...)
	}

	var sb strings.Builder
	for i, ln := range tb.Lines() {
		sb.WriteString(markers[i])
		sb.WriteString(ln)
		sb.WriteByte('\n')
	}
	_, err := io.WriteString(r.Out(), sb.String())
	return err
}

// branchState collapses the old reviews + upstream columns into one state
// word: review count when the branch has reviews, otherwise its sync state
// ("remote" for a remote-tracking branch, which has no upstream of its own).
func branchState(b Branch) string {
	if b.ReviewCount > 0 {
		return reviewLabel(b.ReviewCount)
	}
	if b.Remote {
		return "remote"
	}
	switch b.Track {
	case "=":
		return "synced"
	case "":
		if b.Upstream == "" {
			return "no upstream"
		}
		return "synced"
	default:
		return b.Track
	}
}

func reviewCount(ctx context.Context, wd, branch string, isCurrent bool) int {
	if isCurrent {
		if m, err := manifest.LoadForBranch(wd, branch); err == nil {
			return len(m.Reviews)
		}
	}
	m, err := manifestFromRef(ctx, wd, branch)
	if err == nil && m != nil && (m.Branch == "" || m.Branch == branch) {
		return len(m.Reviews)
	}
	return 0
}

func manifestFromRef(ctx context.Context, wd, branch string) (*manifest.Manifest, error) {
	ref := "refs/gitstack/branches/" + branch + "/manifest"
	out, err := exec.CommandContext(ctx, "git", "-C", wd, "cat-file", "blob", ref).Output()
	if err != nil {
		return nil, err
	}
	return manifest.UnmarshalValid(out)
}

func upstreamFor(ctx context.Context, wd, remote, branch string) string {
	if up, err := gitOut(ctx, wd, "rev-parse", "--abbrev-ref", "--symbolic-full-name", branch+"@{upstream}"); err == nil {
		return up
	}
	candidate := remote + "/" + branch
	if err := exec.CommandContext(ctx, "git", "-C", wd, "rev-parse", "--verify", "--quiet", candidate+"^{commit}").Run(); err == nil {
		return candidate
	}
	return ""
}

func track(ctx context.Context, wd, branch, upstream string) string {
	out, err := gitOut(ctx, wd, "rev-list", "--left-right", "--count", branch+"..."+upstream)
	if err != nil {
		return ""
	}
	fields := strings.Fields(out)
	if len(fields) != 2 {
		return ""
	}
	ahead, aerr := strconv.Atoi(fields[0])
	behind, berr := strconv.Atoi(fields[1])
	if aerr != nil || berr != nil {
		return ""
	}
	switch {
	case ahead == 0 && behind == 0:
		return "="
	case ahead > 0 && behind == 0:
		return fmt.Sprintf("ahead %d", ahead)
	case ahead == 0 && behind > 0:
		return fmt.Sprintf("behind %d", behind)
	default:
		return fmt.Sprintf("diverged +%d/-%d", ahead, behind)
	}
}

func reviewLabel(n int) string {
	if n == 1 {
		return "1 review"
	}
	if n > 1 {
		return fmt.Sprintf("%d reviews", n)
	}
	return "no reviews"
}

func gitOut(ctx context.Context, wd string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", wd}, args...)...).Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("%s", strings.TrimSpace(string(ee.Stderr)))
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}
