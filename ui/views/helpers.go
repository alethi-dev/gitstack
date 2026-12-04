package views

import (
	"net/url"
	"strconv"
)

func itoa(n int) string { return strconv.Itoa(n) }

func pluralCommits(n int) string {
	if n == 1 {
		return "1 commit"
	}
	return strconv.Itoa(n) + " commits"
}

func uncoveredSummary(u UncoveredCommitSegment) string {
	switch {
	case u.LatestSubject != "" && u.ShortSHA != "":
		return u.LatestSubject + " / " + u.ShortSHA
	case u.LatestSubject != "":
		return u.LatestSubject
	case u.ShortSHA != "":
		return u.ShortSHA
	default:
		return "branch tip is ahead of the reviewed stack"
	}
}

func uncoveredURL(ns, name, branch string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/branches/" + url.PathEscape(branch) + "/uncovered"
}

func uncoveredReviewCreateURL(ns, name, branch string) string {
	return uncoveredURL(ns, name, branch) + "/reviews"
}

func branchDeltaCreateURL(ns, name string) string {
	return "/" + url.PathEscape(ns) + "/" + url.PathEscape(name) + "/reviews/from-branches"
}

func branchDeltaPreviewURL(ns, name string) string {
	return branchDeltaCreateURL(ns, name) + "/preview"
}

func uncoveredReviewTitle(u UncoveredCommitSegment) string {
	if u.LatestSubject != "" {
		return u.LatestSubject
	}
	return "Uncovered commits"
}

func titleOrUntitled(s string) string {
	if s == "" {
		return "(untitled)"
	}
	return s
}

func shortSHA(sha string) string {
	if len(sha) >= 7 {
		return sha[:7]
	}
	return sha
}
