package landing

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// ReviewedOnKey is the git trailer a land commit the server creates carries,
// naming the review that landed it (the Gerrit convention):
//
//	Reviewed-on: https://gitstack.sh/acme/api/reviews/R12
const ReviewedOnKey = "Reviewed-on"

// trailerLine matches a git trailer line ("Token: value"). A continuation
// line of a folded trailer starts with whitespace and is matched separately.
var trailerLine = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*:[ \t]`)

// reviewedOn is the Reviewed-on URL for reviewID under prefix, or "" when
// the land has no prefix (the server's public URL is unknown).
func reviewedOn(prefix, reviewID string) string {
	if prefix == "" {
		return ""
	}
	return prefix + reviewID
}

// WithReviewedOn appends a "Reviewed-on: <url>" trailer to msg. It joins an
// existing trailer block (the message's last paragraph, when every line in
// it is a trailer or a trailer's continuation and it is not the subject),
// else starts one after a blank line. A message that already carries the
// exact trailer, or a url of "", comes back unchanged apart from trailing
// whitespace.
func WithReviewedOn(msg, url string) string {
	msg = strings.TrimRight(msg, " \t\r\n")
	if url == "" {
		return msg
	}
	line := ReviewedOnKey + ": " + url
	paras := strings.Split(msg, "\n\n")
	last := paras[len(paras)-1]
	for _, l := range strings.Split(last, "\n") {
		if strings.TrimSpace(l) == line {
			return msg
		}
	}
	if msg == "" {
		return line
	}
	if len(paras) > 1 && isTrailerBlock(last) {
		return msg + "\n" + line
	}
	return msg + "\n\n" + line
}

// isTrailerBlock reports whether para is made of trailer lines only (a
// folded trailer's continuation lines included).
func isTrailerBlock(para string) bool {
	lines := strings.Split(strings.Trim(para, "\n"), "\n")
	if len(lines) == 0 || !trailerLine.MatchString(lines[0]) {
		return false
	}
	for _, l := range lines[1:] {
		if trailerLine.MatchString(l) || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") {
			continue
		}
		return false
	}
	return true
}

// addReviewedOnToRange rewrites the commits base..tip (a linear run, as a
// rebase leaves them) so each message carries the Reviewed-on trailer. Each
// commit keeps its tree and author; the committer is the land's. It returns
// the new tip. Only commits the land already rewrote come through here: a
// review that fast-forwards keeps its SHAs, which local branches reconcile
// against.
func addReviewedOnToRange(ctx context.Context, bare, base, tip, url string, opts gitcmd.CommitOptions) (string, error) {
	list, err := refs.GitOut(ctx, bare, "rev-list", "--reverse", "--topo-order", base+".."+tip)
	if err != nil {
		return "", fmt.Errorf("list rebased commits: %w", err)
	}
	parent := base
	for _, sha := range refs.SplitLines(strings.TrimSpace(list)) {
		c, err := readCommit(ctx, bare, sha)
		if err != nil {
			return "", err
		}
		if len(c.parents) != 1 {
			return "", fmt.Errorf("rebased commit %s has %d parents; want 1", sha, len(c.parents))
		}
		author := c.author
		next, err := commitTreeWithParents(ctx, bare, c.tree, WithReviewedOn(c.message, url), opts, &author, parent)
		if err != nil {
			return "", err
		}
		parent = next
	}
	return parent, nil
}

// rawCommit is the part of a commit object addReviewedOnToRange carries over.
type rawCommit struct {
	tree    string
	parents []string
	author  commitAuthor
	message string
}

// commitAuthor is a commit's author line, split for GIT_AUTHOR_* (the date
// in git's internal "<unix seconds> <tz offset>" form).
type commitAuthor struct {
	name, email, date string
}

// readCommit parses `git cat-file commit sha`.
func readCommit(ctx context.Context, bare, sha string) (rawCommit, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "cat-file", "commit", sha)
	out, err := cmd.Output()
	if err != nil {
		return rawCommit{}, fmt.Errorf("cat-file commit %s: %w", sha, err)
	}
	header, message, _ := strings.Cut(string(out), "\n\n")
	var c rawCommit
	c.message = message
	for _, l := range strings.Split(header, "\n") {
		key, val, _ := strings.Cut(l, " ")
		switch key {
		case "tree":
			c.tree = val
		case "parent":
			c.parents = append(c.parents, val)
		case "author":
			a, ok := parseAuthorLine(val)
			if !ok {
				return rawCommit{}, fmt.Errorf("commit %s: unparsable author line", sha)
			}
			c.author = a
		}
	}
	if c.tree == "" {
		return rawCommit{}, fmt.Errorf("commit %s: no tree", sha)
	}
	return c, nil
}

// parseAuthorLine splits "Name <email> 1700000000 +0000".
func parseAuthorLine(val string) (commitAuthor, bool) {
	lt := strings.LastIndex(val, " <")
	gt := strings.LastIndex(val, "> ")
	if lt < 0 || gt < lt {
		return commitAuthor{}, false
	}
	return commitAuthor{
		name:  val[:lt],
		email: val[lt+2 : gt],
		date:  strings.TrimSpace(val[gt+2:]),
	}, true
}
