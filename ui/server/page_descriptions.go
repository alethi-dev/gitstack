package server

import (
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/ui/views"
)

// The meta descriptions of the console pages worth indexing: search results
// and link previews show them (views.WithPageDescription). Each states what
// the page holds from its own data, so no two pages share one. A repo's or
// account's page describes that repo or account, never GitStack.

// demoNamespaceDescription describes the demo namespace's repo list.
const demoNamespaceDescription = "The GitStack demo: sample repositories with open review stacks and landed history, " +
	"browsable without an account. See one branch carved into small reviews that land in order."

// namespaceDescription describes a user's or org's page, /handle.
func namespaceDescription(handle string) string {
	return fmt.Sprintf("Repositories from %s.", handle)
}

// repoHomeDescription describes a repo's home page; branch is its default
// branch, "" for an empty repo. It stands in for a repo with no tagline
// of its own (registry.Repo.Tagline), naming what the page shows.
func repoHomeDescription(ns, name string, openReviews int, branch string) string {
	reviews := "no open reviews"
	switch {
	case openReviews == 1:
		reviews = "1 open review"
	case openReviews > 1:
		reviews = fmt.Sprintf("%d open reviews", openReviews)
	}
	code := "the code"
	if branch != "" {
		code += " on " + branch
	}
	return fmt.Sprintf("%s/%s: %s, recently landed reviews, and %s.", ns, name, reviews, code)
}

// reviewPageDescription describes one review's page.
func reviewPageDescription(d views.ReviewPageData) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review %s in %s: %s.", d.ReviewID, d.Repo, strings.TrimSuffix(d.Title, "."))
	var facts []string
	if d.Status != "" {
		facts = append(facts, strings.ToUpper(d.Status[:1])+d.Status[1:])
	}
	if d.StackSize > 1 && d.PositionInStack > 0 {
		facts = append(facts, fmt.Sprintf("review %d of %d in its stack", d.PositionInStack, d.StackSize))
	}
	switch n := d.DiffSummary.Files; {
	case n == 1:
		facts = append(facts, "1 file changed")
	case n > 1:
		facts = append(facts, fmt.Sprintf("%d files changed", n))
	}
	if len(facts) > 0 {
		b.WriteString(" " + strings.Join(facts, ", ") + ".")
	}
	return b.String()
}
