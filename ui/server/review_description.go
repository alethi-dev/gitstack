package server

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
)

// A review has no description field of its own: its header shows the
// bodies of its commits (everything after each subject line), in commit
// order, without their git trailers.

// trailerLine matches one git trailer ("Signed-off-by: A <a@x>",
// "Reviewed-on: https://...") or the line git cherry-pick -x appends.
var trailerLine = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9-]*: .*|\(cherry picked from commit [0-9a-f]+\))$`)

// reviewDescriptionText joins the commits' bodies, oldest first, into one
// Markdown text: each body without its trailer block, blank ones left out,
// separated by a blank line. "" when no commit has a body.
func reviewDescriptionText(msgs []gitserver.CommitMessage) string {
	var parts []string
	for _, m := range msgs {
		if body := withoutTrailers(m.Body); body != "" {
			parts = append(parts, body)
		}
	}
	return strings.Join(parts, "\n\n")
}

// withoutTrailers drops a body's trailer block, which git reads as the
// last paragraph when every line in it is a trailer, and trims what is
// left.
func withoutTrailers(body string) string {
	body = strings.TrimSpace(strings.ReplaceAll(body, "\r\n", "\n"))
	paras := strings.Split(body, "\n\n")
	last := paras[len(paras)-1]
	trailers := last != ""
	for _, line := range strings.Split(last, "\n") {
		if !trailerLine.MatchString(strings.TrimSpace(line)) {
			trailers = false
			break
		}
	}
	if trailers {
		paras = paras[:len(paras)-1]
	}
	return strings.TrimSpace(strings.Join(paras, "\n\n"))
}

// reviewDescription renders the viewed patchset's description (see
// reviewDescriptionText) with the comment renderer and sanitizer, and
// whether it is long enough to clamp behind a "more" toggle. A review
// whose commits carry no body has none: ("", false, nil).
func reviewDescription(
	ctx context.Context, history gitserver.History, repo gitserver.RepoID, reviewID string, patchset int, shas []string,
) (html string, clamp bool, err error) {
	if len(shas) == 0 {
		return "", false, nil
	}
	msgs, err := history.CommitMessages(ctx, repo, shas)
	if err != nil {
		return "", false, err
	}
	text := reviewDescriptionText(msgs)
	if text == "" {
		return "", false, nil
	}
	key := fmt.Sprintf("review:%s/%s/%s/%d", repo.Namespace, repo.Name, reviewID, patchset)
	html, err = markdown.Render(key, text)
	if err != nil {
		return "", false, fmt.Errorf("render review description: %w", err)
	}
	return html, reviewDescriptionNeedsClamp(text), nil
}

// reviewDescriptionFirstChars is the length past which a first paragraph
// no longer fits the three lines the collapsed description shows (about
// 115 characters a line at the header's width).
const reviewDescriptionFirstChars = 330

// reviewDescriptionNeedsClamp reports whether the collapsed description,
// which shows only the first paragraph and at most three lines of it,
// hides anything: a second block, or a long first paragraph.
func reviewDescriptionNeedsClamp(text string) bool {
	first, rest, _ := strings.Cut(strings.TrimSpace(text), "\n\n")
	return strings.TrimSpace(rest) != "" || len(first) > reviewDescriptionFirstChars
}

// stackDescriptionView is the stack's description as the review page's
// rail shows it: its first line as a heading when it reads as one, then
// the rest, rendered and sanitized, and whether the rest clamps.
type stackDescriptionView struct {
	HeadHTML string
	HTML     string
	Clamp    bool
}

// stackDescriptionHeadMax is the longest first line the rail sets as the
// description's heading; a longer one is the start of a paragraph.
const stackDescriptionHeadMax = 120

// stackDescriptionHeadline splits a stack description into its first line,
// when that reads as a heading (short, followed by more text, not a list
// item, quote, table row or code fence), and the rest. A description that
// opens with a paragraph has no heading: ("", raw).
func stackDescriptionHeadline(raw string) (head, rest string) {
	raw = strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	first, after, ok := strings.Cut(raw, "\n")
	after = strings.TrimSpace(after)
	if !ok || after == "" {
		return "", raw
	}
	head = strings.TrimSpace(strings.TrimLeft(first, "#"))
	for _, lead := range []string{"- ", "* ", "+ ", "> ", "|", "```", "~~~"} {
		if strings.HasPrefix(first, lead) {
			return "", raw
		}
	}
	if head == "" || len(head) > stackDescriptionHeadMax {
		return "", raw
	}
	return head, after
}

// loadStackDescriptionView reads and renders the branch's stack
// description for the review page's rail (see stackDescriptionView); the
// zero view when it has none.
func loadStackDescriptionView(
	ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, branch string,
) (stackDescriptionView, error) {
	raw, html, err := loadStackDescription(ctx, reviews, repo, branch)
	if err != nil || raw == "" {
		return stackDescriptionView{}, err
	}
	head, rest := stackDescriptionHeadline(raw)
	if head == "" {
		return stackDescriptionView{HTML: html, Clamp: railDescriptionNeedsClamp(raw)}, nil
	}
	key := "stack:" + repo.Namespace + "/" + repo.Name + "/" + branch
	headHTML, err := markdown.Render(key+":head", head)
	if err != nil {
		return stackDescriptionView{}, fmt.Errorf("render stack description: %w", err)
	}
	restHTML, err := markdown.Render(key+":rest", rest)
	if err != nil {
		return stackDescriptionView{}, fmt.Errorf("render stack description: %w", err)
	}
	return stackDescriptionView{HeadHTML: headHTML, HTML: restHTML, Clamp: railDescriptionNeedsClamp(rest)}, nil
}

// railDescriptionClampChars is the text length past which the rail's
// narrow column (about 40 characters a line) clamps the description at its
// three lines.
const railDescriptionClampChars = 130

func railDescriptionNeedsClamp(text string) bool {
	text = strings.TrimSpace(text)
	return len(text) > railDescriptionClampChars || strings.Count(text, "\n")+1 > stackDescriptionClampLines
}
