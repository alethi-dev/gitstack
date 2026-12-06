package autorevert

import (
	"strings"
)

// The comments the watcher posts. Markdown, plain and short: what broke,
// where, and what the server did about it.

func short(sha string) string {
	if len(sha) > 10 {
		return sha[:10]
	}
	return sha
}

// checkList renders the failing checks, each linked to its run when GitHub
// gave a link.
func checkList(runs []CheckRun) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString("- ")
		if r.URL != "" && (strings.HasPrefix(r.URL, "https://") || strings.HasPrefix(r.URL, "http://")) {
			b.WriteString("[" + r.Name + "](" + r.URL + ")")
		} else {
			b.WriteString("`" + r.Name + "`")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// failedLine says where the checks failed.
func failedLine(red Red, confirmed bool) string {
	line := "Checks that revert on failure failed on `" + red.Data.BaseBranch + "` at `" + short(red.TopSHA) + "` after this review landed"
	if confirmed {
		line += ", and failed again when they were run once more"
	}
	return line + ":\n\n" + checkList(red.Data.Failing) + setupFilesLine(red)
}

// setupFilesLine says, for a land that changes files CI setup reads, that
// a failure while setting up counted against it.
func setupFilesLine(red Red) string {
	files := red.Data.SetupFiles
	if len(files) == 0 {
		return ""
	}
	more := ""
	if len(files) > 5 {
		files, more = files[:5], ", ..."
	}
	return "\nThis land changes files CI reads while setting up (`" + strings.Join(files, "`, `") + "`" + more +
		"), so a failure while setting up counts against it.\n"
}

// revertedBody is the comment on each review the watcher reverted.
// revertLink is the revert review, as a Markdown link.
func revertedBody(red Red, revertLink string) string {
	var b strings.Builder
	b.WriteString("**Reverted automatically.** ")
	b.WriteString(failedLine(red, true))
	b.WriteString("\nThe server reverted this review")
	if revertLink != "" {
		b.WriteString(" in " + revertLink)
	}
	b.WriteString(" and landed the revert on `" + red.Data.BaseBranch + "`. ")
	b.WriteString("To bring the change back, fix it and land it again.")
	return b.String()
}

// notifyBody is the comment when the watcher does not revert. confirmed
// says the failure was confirmed by a re-run.
func notifyBody(red Red, reason string, confirmed bool) string {
	return "**`" + red.Data.BaseBranch + "` is red.** " + failedLine(red, confirmed) + "\nNothing was reverted: " + reason
}

// searchBody is the comment when a search first has to ask CI about an
// earlier commit.
func searchBody(red Red) string {
	return "**`" + red.Data.BaseBranch + "` is red.** " + failedLine(red, true) +
		"\nThe commit before this land has no confirmed CI result, so the server is re-running CI on earlier lands to find the one that broke `" +
		red.Data.BaseBranch + "`. Nothing is reverted yet."
}

// healedBody is the comment when a newer commit fixed the branch before the
// revert landed.
func healedBody(red Red) string {
	return "**`" + red.Data.BaseBranch + "` is green again.** " + failedLine(red, true) +
		"\nA newer commit on `" + red.Data.BaseBranch + "` passes them, so the branch was fixed forward and nothing was reverted."
}
