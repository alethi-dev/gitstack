package stack

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/gs/render"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
)

type reviewRow struct {
	ID    string
	Title string
	Tag   string // wip|review|approved|unknown|merged|abandoned (stale future)
	// Ready says whether the open review is at or below the stack's ready
	// line; nil when the server has no ready lines. A review above the
	// line shows as draft, in place of its Tag (shownTag).
	Ready       *bool
	Patch       int
	LGTMCount   signalCount
	OpenThreads signalCount
	ChecksState string
	// Approval is what the review still needs under the repo's approval
	// policy beyond one plain LGTM ("needs 1 more LGTM (1 of 2)"); "" when
	// approved or when one LGTM is all it needs.
	Approval string
	// OwnerLand: no one else can approve the review, but the caller may
	// land it as an owner (ownerLands).
	OwnerLand bool
	// Approved: the review meets the approval policy, though its Tag may
	// say draft (open threads); a land may go through it.
	Approved bool
	// MayLand: the caller's access lets them land the review (a repo
	// owner, or its author with write); nil from a server too old to say.
	MayLand *bool
	// ApproveHint is who can give what the unapproved review lacks
	// (approveHint); "" when no LGTM would approve it.
	ApproveHint string
	// SoleOwnerFix: the caller is the repo's only owner and may land the
	// review, their own change to an owner-controlled file, without
	// another owner's LGTM.
	SoleOwnerFix bool
	// PolicyWarnings are the repo's policy.star warn() messages for the
	// review, one "warning:" line each under its row.
	PolicyWarnings []string
	// SelfApproved are the handles of authors whose own LGTM counted on
	// what their agent pushed (lgtms(self = True)), one line each under
	// the row.
	SelfApproved []string
	// PolicyNeeds are what the review lacks, one line each under its row,
	// when there is more than the row's note can say (policyNeeds).
	PolicyNeeds []reviewclient.Need
	// LaneCI is where CI stands on the open top of a contributor's lane,
	// which runs only on a maintainer's approval, and CIApproval the
	// newest approval; both unset on any other row.
	LaneCI     reviewclient.LaneCIState
	CIApproval *reviewclient.CIApproval
}

// aboveLine reports whether the row is above the stack's ready line.
func (r reviewRow) aboveLine() bool { return r.Ready != nil && !*r.Ready }

// shownTag is the state word the row shows: draft for a review above the
// stack's ready line, else its Tag.
func (r reviewRow) shownTag() string {
	if r.aboveLine() {
		return "draft"
	}
	return r.Tag
}

// readyDivider is the dashed line gs stack draws between the drafts above
// the ready line and the ready reviews below it, as wide as the widest
// row of lines.
func readyDivider(rd *render.Renderer, lines []string) string {
	w := 0
	for _, ln := range lines {
		w = max(w, render.VisibleWidth(ln))
	}
	return "  " + rd.Dim(strings.Repeat("╌", w)) + "\n"
}

// signalsUnknown reports whether either per-review signal is missing, so the
// row's counts (and its tag) cannot be trusted.
func (r reviewRow) signalsUnknown() bool {
	return r.LGTMCount.Unknown() || r.OpenThreads.Unknown()
}

type view struct {
	Branch string
	// Lane is the stack's lane as users see it (@handle/branch), "" for an
	// owner branch.
	Lane         string
	Banner       string
	Description  string // stack-level description; "" when unset
	BaseBranch   string
	OffTrunk     bool // BaseBranch is not the remote's default branch
	BaseSHA      string
	HeadReviewID string
	Reviews      []reviewRow // top → bottom
	Fixes        []string    // stack-scoped linked issues (references) from the manifest
	// IssueRequired: the landing policy refuses the stack's land until it
	// names an issue.
	IssueRequired bool
	// IssueBypass: the caller may land without the issue anyway (owner
	// bypass).
	IssueBypass bool
	// Automerge is the server's automerge flag for the branch; nil when the
	// server did not report it. AutomergePending is a local request waiting
	// for the next push to turn it on.
	Automerge        *bool
	AutomergePending bool
	// ReadyThrough is the stack's top ready review, "" when nothing is
	// ready; nil when the server has no ready lines.
	ReadyThrough  *string
	Warnings      []string // one line per review with a missing signal
	NextHint      string
	NoReviews     bool
	BranchMissing bool
}

// renderStack is the compact, single-line stack view: a bold `>` marks where
// HEAD sits, the review id is cyan, the state word is colored by meaning, the
// title is the single flexible column (truncated to fit), and the patch + the
// most salient metric (open threads or LGTMs) trail in dim/colored columns.
func renderStack(rd *render.Renderer, v view) string {
	var sb strings.Builder
	if v.Banner != "" {
		sb.WriteString(rd.Bad(strings.TrimRight(v.Banner, "\n")))
		sb.WriteByte('\n')
	}
	if v.Description != "" {
		for _, line := range strings.Split(strings.TrimRight(v.Description, "\n"), "\n") {
			sb.WriteString(rd.Dim(render.Safe(line)))
			sb.WriteByte('\n')
		}
		sb.WriteByte('\n')
	}
	if v.NoReviews {
		fmt.Fprintf(&sb, "On %s - no reviews yet.\n", v.Branch)
		if v.BranchMissing {
			sb.WriteString("Use 'gs push' to publish this branch, then 'gs review create [range] -t \"...\"'.\n")
		} else {
			sb.WriteString("Use 'gs review create [range] -t \"...\"' to start one.\n")
		}
		return sb.String()
	}

	// The 2-char marker prefix ("> " / "  ") sits outside the aligned table.
	tableWidth := rd.Width()
	if tableWidth > 0 {
		tableWidth -= 2
	}
	tb := render.NewTable(tableWidth)
	tb.Flexible(2) // title

	markers := make([]string, 0, len(v.Reviews))
	for _, r := range v.Reviews {
		marker := "  "
		if r.ID == v.HeadReviewID {
			marker = rd.Bold("> ")
		}
		markers = append(markers, marker)
		cells := []string{
			rd.ID(r.ID),
			rd.State(r.shownTag()),
			render.SafeLine(r.Title),
			rd.Dim(patchLabel(r)),
			metricLabel(rd, r),
		}
		// Drop empty trailing cells (patch/metric are often blank) so lines
		// never end in gutter whitespace.
		for len(cells) > 0 && cells[len(cells)-1] == "" {
			cells = cells[:len(cells)-1]
		}
		tb.Row(cells...)
	}
	lines := tb.Lines()
	for i, ln := range lines {
		if i > 0 && v.Reviews[i-1].aboveLine() && !v.Reviews[i].aboveLine() {
			sb.WriteString(readyDivider(rd, lines))
		}
		sb.WriteString(markers[i])
		sb.WriteString(ln)
		sb.WriteByte('\n')
		for _, n := range v.Reviews[i].PolicyNeeds {
			sb.WriteString("    ")
			if n.Block {
				sb.WriteString(rd.Bad("blocked: " + render.SafeLine(n.Text)))
			} else {
				sb.WriteString(rd.Warn(render.SafeLine(n.Text)))
			}
			sb.WriteByte('\n')
		}
		for _, w := range v.Reviews[i].PolicyWarnings {
			sb.WriteString("    ")
			sb.WriteString(rd.Warn("warning: " + render.SafeLine(w)))
			sb.WriteByte('\n')
		}
		for _, h := range v.Reviews[i].SelfApproved {
			sb.WriteString("    ")
			sb.WriteString(rd.Dim("approved by " + render.SafeLine(h) + " (self, agent-written)"))
			sb.WriteByte('\n')
		}
	}

	// Missing signals are reported next to the rows they degraded, right where
	// the "?" markers are. The renderer writes one stream, so this is also the
	// only place a warning is guaranteed to be seen.
	if len(v.Warnings) > 0 {
		for _, w := range v.Warnings {
			sb.WriteString(rd.Warn("! " + render.SafeLine(w)))
			sb.WriteByte('\n')
		}
		sb.WriteString(rd.Dim("  unknown counts are never zero; retry, or check that your server supports stack signals"))
		sb.WriteByte('\n')
	}

	// Only render the fixes line under active review rows: once every review
	// is landed/abandoned the loop above rendered nothing, and the close note
	// would be false in both terminal states (already closed after a full
	// land; never closes for an all-abandoned stack). JSON output still
	// exposes the manifest's fixes verbatim.
	if len(v.Fixes) > 0 && len(v.Reviews) > 0 {
		fixes := make([]string, len(v.Fixes))
		for i, f := range v.Fixes {
			fixes[i] = render.SafeLine(f)
		}
		fmt.Fprintf(&sb, "  fixes %s %s\n", strings.Join(fixes, ", "),
			rd.Dim("(closes when the whole stack lands)"))
	}
	if v.IssueRequired && len(v.Fixes) == 0 && len(v.Reviews) > 0 {
		why := "(the landing policy requires --fixes)"
		if v.IssueBypass {
			why = "(the landing policy requires --fixes; as owner you may land without it)"
		}
		fmt.Fprintf(&sb, "  needs a linked issue %s\n", rd.Dim(why))
	}
	if v.Lane != "" {
		fmt.Fprintf(&sb, "  lane %s %s\n", render.SafeLine(v.Lane), rd.Dim("(a maintainer lands it)"))
	}
	if v.OffTrunk && v.BaseBranch != "" && len(v.Reviews) > 0 {
		fmt.Fprintf(&sb, "  lands into %s\n", render.SafeLine(v.BaseBranch))
	}
	if len(v.Reviews) > 0 {
		switch {
		case v.Automerge != nil && *v.Automerge:
			fmt.Fprintf(&sb, "  automerge on %s\n", rd.Dim("(lands once every review is approved and CI is green)"))
		case v.AutomergePending:
			fmt.Fprintf(&sb, "  automerge %s\n", rd.Dim("turns on at the next push"))
		}
	}
	if rd.Verbose() && v.BaseBranch != "" {
		fmt.Fprintf(&sb, "  base %s  %s\n", render.SafeLine(v.BaseBranch), rd.Dim(render.SafeLine(v.BaseSHA)))
	}
	if v.NextHint != "" {
		sb.WriteString(rd.Dim("next: " + v.NextHint))
		sb.WriteByte('\n')
	}
	return sb.String()
}

// patchLabel renders the latest patchset as "psN" (empty when unknown).
func patchLabel(r reviewRow) string {
	if r.Patch <= 0 {
		return ""
	}
	return fmt.Sprintf("ps%d", r.Patch)
}

// metricLabel picks the single most salient metric: an unknown signal
// (yellow) wins over open threads (attention, yellow), which win over what
// the approval policy still needs (yellow), which wins over LGTMs (done,
// green). Empty when there's nothing to flag. An unknown count renders
// "?" rather than the 0 it would otherwise be indistinguishable from.
//
// A checks state outranks an unknown marker: the row is already stamped
// [unknown] and named in a warning line, so "checks missing" is the more
// actionable thing to spend the column on.
//
// On the open top of a contributor's lane, a tip CI has not run on says
// it needs a maintainer's approval, and an approved one whose checks have
// not reported yet says who approved it.
func metricLabel(rd *render.Renderer, r reviewRow) string {
	switch {
	case r.LaneCI == reviewclient.LaneCINeedsApproval || r.LaneCI == reviewclient.LaneCIWaiting:
		return rd.Warn("needs CI approval")
	case r.LaneCI == reviewclient.LaneCIApproved && r.ChecksState == "missing" && r.CIApproval != nil:
		return rd.Warn("CI approved by " + render.SafeLine(r.CIApproval.By))
	case r.ChecksState == "failure":
		return rd.Bad("checks failed")
	case r.ChecksState == "pending":
		return rd.Warn("checks pending")
	case r.ChecksState == "missing":
		return rd.Warn("checks missing")
	case r.OpenThreads.Unknown() && r.LGTMCount.Unknown():
		return rd.Warn("threads ?  LGTM ?")
	case r.OpenThreads.Unknown():
		return rd.Warn("threads ?")
	case r.OpenThreads.Value() == 1:
		return rd.Warn("1 thread")
	case r.OpenThreads.Value() > 1:
		return rd.Warn(fmt.Sprintf("%d threads", r.OpenThreads.Value()))
	case r.Approval != "":
		return rd.Warn(render.SafeLine(r.Approval))
	case r.LGTMCount.Unknown():
		return rd.Warn("LGTM ?")
	case r.LGTMCount.Value() > 0:
		return rd.OK(fmt.Sprintf("LGTM %d", r.LGTMCount.Value()))
	default:
		return ""
	}
}

// commitsLayout computes display parameters for RenderCommits based on
// terminal width. width==0 means non-TTY / flat mode (treated as wide).
type commitsLayout struct {
	subjectMax  int
	titleMax    int
	showSHA     bool
	showTitle   bool
	showBracket bool
}

// Per-line column costs shared by computeCommitsLayout and the base-row
// alignment in renderCommits. All figures are display columns.
const (
	commitsPrefixSHA   = 18 // "  " + gutter + " " + %-4s commit num + " " + 7-char SHA + "  "
	commitsPrefixNoSHA = 9  // same prefix without the SHA column
	commitsBracketCost = 6  // "  " + 2-column bracket art + "  "
	commitsTagCost     = 12 // "  " + "[approved]", the widest state tag
	commitsTitleGap    = 2  // gap between the tag and the review title
)

// computeCommitsLayout picks the richest line form that fits the terminal,
// dropping elements (review title, then SHA, then the bracket/label) as width
// shrinks. idWidth is the display width of the widest review ID rendered
// (e.g. 6 for "R10000"); the label budget scales with it, so growing IDs
// shrink the subject/title columns instead of pushing lines past the
// terminal edge.
func computeCommitsLayout(width, idWidth int) commitsLayout {
	const (
		minSubject       = 20
		maxSubject       = 50
		minSubjectNarrow = 12
		minTitle         = 12
		maxTitle         = 30
	)
	if width == 0 {
		return commitsLayout{subjectMax: maxSubject, titleMax: maxTitle, showSHA: true, showTitle: true, showBracket: true}
	}
	// Full form: SHA + bracket + "R<n>  [tag]  title" label.
	if avail := width - commitsPrefixSHA - commitsBracketCost - idWidth - commitsTagCost - commitsTitleGap; avail >= minSubject+minTitle {
		title := min(max(avail-maxSubject, minTitle), maxTitle)
		return commitsLayout{
			subjectMax:  min(avail-title, maxSubject),
			titleMax:    title,
			showSHA:     true,
			showTitle:   true,
			showBracket: true,
		}
	}
	// No room for the title: SHA + bracket + "R<n>  [tag]" label.
	if avail := width - commitsPrefixSHA - commitsBracketCost - idWidth - commitsTagCost; avail >= minSubject {
		return commitsLayout{subjectMax: min(avail, maxSubject), showSHA: true, showBracket: true}
	}
	// Drop the SHA too: bracket + "R<n>  [tag]" label.
	if avail := width - commitsPrefixNoSHA - commitsBracketCost - idWidth - commitsTagCost; avail >= minSubjectNarrow {
		return commitsLayout{subjectMax: min(avail, maxSubject), showBracket: true}
	}
	// Bare: commit number + subject only.
	return commitsLayout{subjectMax: max(width-commitsPrefixNoSHA, 10)}
}

// bracketArt returns the bracket character(s) for a commit within its run.
// isFirst and isLast refer to position within the contiguous review group;
// hasChip means this row carries the review label (so it gets the tee `├─`
// instead of a bare vertical `│`).
func bracketArt(isFirst, isLast, single, hasChip bool) string {
	if single {
		return "──"
	}
	if isFirst {
		return "┐"
	}
	if isLast {
		return "┘"
	}
	if hasChip {
		return "├─"
	}
	return "│ "
}

// RenderCommits renders the --commits view through the shared renderer. Width
// and color both come from r: a plain / non-TTY renderer reports width 0
// (flat/wide mode) and paints nothing, so the output is byte-identical to the
// previous uncolored layout when piped. Commits are expected oldest-first (c1
// at index 0). The reviews slice provides metadata (title, tag) keyed by
// ReviewID for the bracket labels. baseBranch/baseSHA drive the base row and
// headSHA is the full SHA HEAD currently points to.
func RenderCommits(r *render.Renderer, reviews []reviewRow, commits []CommitInfo, baseBranch, baseSHA, headSHA string) string {
	return renderCommits(r, r.Width(), reviews, commits, baseBranch, baseSHA, headSHA)
}

// renderCommits is the width-explicit core. Splitting width out of the renderer
// lets tests pin the responsive layout at a chosen width while still exercising
// the color helpers; the public RenderCommits simply passes r.Width().
func renderCommits(r *render.Renderer, width int, reviews []reviewRow, commits []CommitInfo, baseBranch, baseSHA, headSHA string) string {
	// The floor of 2 covers "R1" and branches whose commits are all uncovered.
	idWidth := 2
	for _, rv := range reviews {
		idWidth = max(idWidth, utf8.RuneCountInString(rv.ID))
	}
	layout := computeCommitsLayout(width, idWidth)

	// Build a lookup from ReviewID to reviewRow for title/tag display.
	revByID := make(map[string]reviewRow, len(reviews))
	for _, r := range reviews {
		revByID[r.ID] = r
	}

	// Render commits top-to-bottom (newest first) to match stack convention.
	// commits slice is oldest-first, so we iterate in reverse.
	type renderedLine struct {
		commitNum int    // 0 means base row
		sha7      string // 7-char short sha
		subject   string
		bracket   string // bracket art, or "" if not shown
		label     string // review chip + tag + title, or ""
		isHEAD    bool
	}

	// Group commits by ReviewID (contiguous runs) for bracket art.
	// We process top-to-bottom (newest first), so reverse the commits slice index.
	n := len(commits)
	lines := make([]renderedLine, n)
	for i := 0; i < n; i++ {
		// Index in commits (oldest-first) is n-1-i for the top-down display.
		c := commits[n-1-i]
		sha7 := c.SHA
		if len(sha7) > 7 {
			sha7 = sha7[:7]
		}
		lines[i] = renderedLine{
			commitNum: c.Num,
			sha7:      sha7,
			subject:   render.Truncate(render.SafeLine(c.Subject), layout.subjectMax),
			isHEAD:    headSHA != "" && strings.HasPrefix(c.SHA, headSHA) || (headSHA != "" && strings.HasPrefix(headSHA, c.SHA)),
		}
	}

	// Identify runs of the same ReviewID (in display order, top-to-bottom).
	// For each run, set bracket art and label on the appropriate lines.
	i := 0
	for i < n {
		rid := commits[n-1-i].ReviewID // ReviewID for this display row
		j := i
		// Extend run as long as ReviewID matches
		for j < n && commits[n-1-j].ReviewID == rid {
			j++
		}
		runLen := j - i
		single := runLen == 1

		// Place the review label on one line of its contiguous commit run:
		// a single commit gets it on its only line; a run of two on the first
		// (┐) line; a longer run on the second line (the ├─ chip row).
		var label string
		if rid == "" {
			label = "uncovered"
		} else {
			rv := revByID[rid]
			tag := ""
			if t := rv.shownTag(); t != "" {
				// Color only the state word; the brackets stay neutral.
				tag = "[" + r.State(t) + "]"
			}
			title := ""
			if layout.showTitle && rv.Title != "" {
				title = render.Truncate(render.SafeLine(rv.Title), layout.titleMax)
			}
			parts := []string{r.ID(rid)}
			if tag != "" {
				parts = append(parts, tag)
			}
			if title != "" {
				parts = append(parts, title)
			}
			label = strings.Join(parts, "  ")
		}

		for k := i; k < j; k++ {
			isFirst := k == i
			isLast := k == j-1
			// Decide which row carries the label, then pass that to bracketArt
			// so non-chip middle rows render as `│ ` instead of an orphan `├─`.
			var lineLabel string
			switch {
			case single:
				lineLabel = label
			case runLen == 2:
				if isFirst {
					lineLabel = label
				}
			default:
				if k == i+1 {
					lineLabel = label
				}
			}
			lines[k].label = lineLabel
			lines[k].bracket = bracketArt(isFirst, isLast, single, lineLabel != "")
		}
		i = j
	}

	// Determine actual subject column width: don't pad short subjects out to
	// layout.subjectMax — use the longest observed subject in this render,
	// capped at the layout max.
	subjectColWidth := 0
	for _, line := range lines {
		if w := utf8.RuneCountInString(line.subject); w > subjectColWidth {
			subjectColWidth = w
		}
	}
	if subjectColWidth > layout.subjectMax {
		subjectColWidth = layout.subjectMax
	}

	var sb strings.Builder

	// Blank line at the top.
	sb.WriteString("\n")

	// prevGroupLabel tracks the ReviewID of the group last rendered so we
	// can insert blank lines between review groups. We use a sentinel that
	// cannot match any real ReviewID to avoid a blank line before the first row.
	const noGroup = "\x00"
	prevGroupLabel := noGroup

	for idx, line := range lines {
		// Determine the group id for blank-line insertion.
		cIdx := n - 1 - idx // index in commits slice (oldest-first)
		groupID := commits[cIdx].ReviewID

		// Insert blank line when we transition to a new group.
		if prevGroupLabel != noGroup && groupID != prevGroupLabel {
			sb.WriteString("\n")
		}
		prevGroupLabel = groupID

		// Gutter: HEAD marker or space.
		gutter := " "
		if line.isHEAD {
			gutter = "@"
		}

		// Commit number column.
		cNum := fmt.Sprintf("c%d", line.commitNum)

		// Color the SHA and bracket art. Both print via plain %s (never a
		// width verb), so the zero-width ANSI escapes can't shift any column;
		// in plain mode these are identity and the bytes are unchanged.
		sha := r.Dim(line.sha7)
		bracket := r.Dim(line.bracket)

		// Build the line.
		if layout.showSHA {
			if layout.showBracket {
				subjectPad := fmt.Sprintf("%-*s", subjectColWidth, line.subject)
				if line.label != "" {
					fmt.Fprintf(&sb, "  %s %-4s %s  %s  %s  %s\n",
						gutter, cNum, sha, subjectPad, bracket, line.label)
				} else {
					fmt.Fprintf(&sb, "  %s %-4s %s  %s  %s\n",
						gutter, cNum, sha, subjectPad, bracket)
				}
			} else {
				fmt.Fprintf(&sb, "  %s %-4s %s  %s\n",
					gutter, cNum, sha, line.subject)
			}
		} else {
			if layout.showBracket {
				subjectPad := fmt.Sprintf("%-*s", subjectColWidth, line.subject)
				if line.label != "" {
					fmt.Fprintf(&sb, "  %s %-4s %s  %s  %s\n",
						gutter, cNum, subjectPad, bracket, line.label)
				} else {
					fmt.Fprintf(&sb, "  %s %-4s %s  %s\n",
						gutter, cNum, subjectPad, bracket)
				}
			} else {
				fmt.Fprintf(&sb, "  %s %-4s %s\n",
					gutter, cNum, line.subject)
			}
		}
	}

	// Blank line before base row.
	sb.WriteString("\n")

	// Base row (═══). The bracket art and base SHA are dim; the branch name
	// stays neutral. origin/<branch> is padded out to the label column so it
	// sits under the review labels regardless of branch-name or SHA width.
	art := r.Dim("═══")
	if layout.showBracket || layout.showSHA {
		if baseSHA != "" {
			prefix := commitsPrefixNoSHA
			if layout.showSHA {
				prefix = commitsPrefixSHA
			}
			labelCol := prefix + subjectColWidth + commitsBracketCost
			used := 6 + max(utf8.RuneCountInString(baseBranch), 4) + 2 + utf8.RuneCountInString(baseSHA)
			pad := max(labelCol-used, 2)
			fmt.Fprintf(&sb, "  %s %-4s  %s%*sorigin/%s\n",
				art, baseBranch, r.Dim(baseSHA), pad, "", baseBranch)
		} else {
			fmt.Fprintf(&sb, "  %s %s\n", art, baseBranch)
		}
	} else {
		if baseSHA != "" {
			fmt.Fprintf(&sb, "  %s %s  %s\n", art, baseBranch, r.Dim(baseSHA))
		} else {
			fmt.Fprintf(&sb, "  %s %s\n", art, baseBranch)
		}
	}

	return sb.String()
}
