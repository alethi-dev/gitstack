package reporead

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

// The human (and --plain) output of the read commands. Results go to the
// renderer's writer in a grep-like, one-item-per-line form; notes about
// cut-off answers go to notes (stderr), so a script reading stdout sees
// only results.

// PrintTree lists a folder, one name per line, folders with a trailing
// slash.
func PrintTree(r *render.Renderer, t *Tree) {
	for _, e := range t.Entries {
		name := render.SafeLine(e.Name)
		if e.Kind == "tree" {
			name = r.ID(name + "/")
		}
		fmt.Fprintln(r.Out(), name)
	}
}

// PrintSearch prints each match as path:line:text.
func PrintSearch(r *render.Renderer, notes io.Writer, res *SearchResult) {
	for _, f := range res.Files {
		for _, l := range f.Lines {
			fmt.Fprintf(r.Out(), "%s:%s:%s\n", r.ID(render.SafeLine(f.Path)), r.Dim(strconv.Itoa(l.Line)), render.SafeLine(l.Text))
		}
	}
	switch {
	case res.FileCount == 0:
		fmt.Fprintln(notes, "no matches")
	case res.TimedOut:
		fmt.Fprintf(notes, "search timed out: %d matches in %d files so far; narrow it with --path\n", res.MatchCount, res.FileCount)
	case res.Truncated:
		fmt.Fprintf(notes, "showing the first %d matches in %d files; more may exist (raise --limit or narrow with --path)\n", res.MatchCount, res.FileCount)
	}
}

// PrintSymbols prints each declaration as path:line: kind name.
func PrintSymbols(r *render.Renderer, notes io.Writer, res *Symbols) {
	for _, s := range res.Symbols {
		fmt.Fprintf(r.Out(), "%s:%s: %s %s\n", r.ID(render.SafeLine(s.Path)), r.Dim(strconv.Itoa(s.Line)), render.SafeLine(s.Kind), r.Bold(render.SafeLine(s.Name)))
	}
	switch {
	case len(res.Symbols) == 0:
		fmt.Fprintln(notes, "no symbols match")
	case res.Total > len(res.Symbols):
		fmt.Fprintf(notes, "showing %d of %d matching symbols (raise --limit)\n", len(res.Symbols), res.Total)
	}
	if res.Truncated {
		fmt.Fprintln(notes, "the symbol index for this commit is incomplete; some declarations may be missing")
	}
}

// PrintRefs prints each definition and use as "def|use path:line: text",
// definitions first.
func PrintRefs(r *render.Renderer, notes io.Writer, res *References) {
	for _, d := range res.Definitions {
		fmt.Fprintf(r.Out(), "%s %s:%s: %s\n", r.OK("def"), r.ID(render.SafeLine(d.Path)), r.Dim(strconv.Itoa(d.Line.Line)), render.SafeLine(d.Text))
	}
	for _, d := range res.OtherDefinitions {
		fmt.Fprintf(r.Out(), "%s %s:%s: %s\n", r.Dim("other-def"), r.ID(render.SafeLine(d.Path)), r.Dim(strconv.Itoa(d.Line.Line)), render.SafeLine(d.Text))
	}
	for _, f := range res.Files {
		for _, u := range f.Uses {
			fmt.Fprintf(r.Out(), "%s %s:%s: %s\n", "use", r.ID(render.SafeLine(f.Path)), r.Dim(strconv.Itoa(u.Line)), render.SafeLine(u.Text))
		}
	}
	if res.External != "" {
		fmt.Fprintf(notes, "%s is defined outside this repo, in %s\n", render.SafeLine(res.Name), render.SafeLine(res.External))
	}
	switch {
	case res.DefinitionCount == 0 && res.UseCount == 0:
		fmt.Fprintf(notes, "no mentions of %s\n", render.SafeLine(res.Name))
	case res.TimedOut:
		fmt.Fprintln(notes, "lookup timed out; the list may be incomplete")
	case res.Truncated:
		fmt.Fprintf(notes, "showing some of %d uses in %d files\n", res.UseCount, res.FileCount)
	}
}

// PrintLog prints one commit per line: short id, date, author, subject.
func PrintLog(r *render.Renderer, notes io.Writer, l *Log) {
	t := render.NewTable(r.Width())
	t.Flexible(3)
	for _, c := range l.Commits {
		date, _, _ := strings.Cut(c.CommittedAt, "T")
		t.Row(r.ID(render.SafeLine(shortSHA(c.SHA))), r.Dim(render.SafeLine(date)), render.SafeLine(c.AuthorName), render.SafeLine(c.Subject))
	}
	for _, line := range t.Lines() {
		fmt.Fprintln(r.Out(), line)
	}
	if l.More {
		fmt.Fprintln(notes, "more commits are older than these (raise --limit)")
	}
}

// PrintDiff prints the compare's patches, one file after another, as one
// unified diff.
func PrintDiff(r *render.Renderer, notes io.Writer, c *Compare, again func(path string) string) {
	for _, f := range c.Files {
		patch := f.Patch
		if r.Terminal() {
			patch = render.Safe(patch)
		}
		fmt.Fprint(r.Out(), patch)
		switch {
		case f.PatchOmitted:
			fmt.Fprintf(notes, "diff of %s left out (the diff is large); see it with: %s\n", render.SafeLine(f.Path), render.SafeLine(again(f.Path)))
		case f.PatchTruncated:
			fmt.Fprintf(notes, "diff of %s cut short (too large to show whole)\n", render.SafeLine(f.Path))
		}
	}
	if len(c.Files) == 0 {
		fmt.Fprintln(notes, "no changes")
	}
}

// PrintDiffStat prints one changed file per line: status, line counts,
// path (old -> new for a rename or copy).
func PrintDiffStat(r *render.Renderer, c *Compare) {
	t := render.NewTable(r.Width())
	t.Flexible(2)
	for _, f := range c.Files {
		counts := r.OK("+"+strconv.Itoa(f.Added)) + " " + r.Bad("-"+strconv.Itoa(f.Removed))
		if f.Binary {
			counts = r.Dim("binary")
		}
		path := render.SafeLine(f.Path)
		if f.OldPath != "" {
			path = render.SafeLine(f.OldPath) + " -> " + path
		}
		t.Row(render.SafeLine(f.Status), counts, path)
	}
	for _, line := range t.Lines() {
		fmt.Fprintln(r.Out(), line)
	}
}

// PrintNames prints the changed files' paths, one per line.
func PrintNames(r *render.Renderer, c *Compare) {
	for _, f := range c.Files {
		fmt.Fprintln(r.Out(), render.SafeLine(f.Path))
	}
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
