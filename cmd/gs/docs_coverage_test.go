package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// docsDir holds the docs site's markdown (marketing/README.md).
const docsDir = "../../marketing/content/docs"

// undocumentedCommands are the visible gs commands the reference pages do
// not cover yet, each with why. Remove an entry once its command has a
// heading or a backticked mention on a reference page.
var undocumentedCommands = map[string]string{
	"help workflow":  "help topic; gs help prints it, and the reference covers gs help itself",
	"help refs":      "help topic; gs help prints it, and the reference covers gs help itself",
	"cla":            "only in the lane guides (contributing-through-a-lane, taking-contributions)",
	"lane leave":     "only in the contributing-through-a-lane guide",
	"vouch add":      "only in the vouching-for-contributors guide's code block",
	"vouch denounce": "only in the vouching-for-contributors guide's code block",
	"vouch remove":   "only in the vouching-for-contributors guide's code block",
	"vouch check":    "only in the vouching-for-contributors guide's code block",
	"vouch list":     "only in the vouching-for-contributors guide's code block",
}

// gitPassthroughs are the read-only git verbs gs hands to git unchanged.
var gitPassthroughs = []string{"diff", "log", "show", "blame", "grep", "fetch"}

// TestEveryCommandIsDocumented fails when a visible gs command has no
// documentation. A command counts as documented when a reference page
// (section: reference) names it outside a code block, either in a
// heading (## gs review ci, or one part of
// "## gs repo archive and gs repo unarchive") or in inline code
// (`gs review ci` or `gs review ci R12`). A mention documents the deepest
// command it names: `gs review ci R12` covers gs review ci, not gs review.
func TestEveryCommandIsDocumented(t *testing.T) {
	root := newCommand()
	mentioned := map[string]bool{}
	for _, m := range referenceMentions(t) {
		if path := resolveCommandPath(root, m); path != "" {
			mentioned[path] = true
		}
	}

	visible := visibleCommandPaths(root)
	for _, path := range visible {
		_, allowed := undocumentedCommands[path]
		switch {
		case mentioned[path] && allowed:
			t.Errorf("gs %s is documented now; remove it from undocumentedCommands", path)
		case !mentioned[path] && !allowed:
			t.Errorf("gs %s has no documentation. Add a ## gs %s section to the reference page "+
				"for its area in marketing/content/docs/ (section: reference), or name it as `gs %s` "+
				"in a reference page's prose or table, and pin any new heading in "+
				"marketing/testdata/heading-ids.json", path, path, path)
		}
	}
	for path := range undocumentedCommands {
		if !slices.Contains(visible, path) {
			t.Errorf("undocumentedCommands lists gs %s, which needs no documentation of its own (hidden, a group of subcommands, or gone); remove it", path)
		}
	}
}

// visibleCommandPaths lists every visible command and subcommand below
// root as a space-separated path ("review ci"), skipping hidden commands
// and the git passthroughs. A command that only groups subcommands (no
// action of its own, such as gs auth) is documented by them and is left
// out; its subcommands are listed.
func visibleCommandPaths(root *cli.Command) []string {
	var out []string
	var walk func(prefix string, c *cli.Command)
	walk = func(prefix string, c *cli.Command) {
		for _, sub := range c.Commands {
			if sub.Hidden || (prefix == "" && slices.Contains(gitPassthroughs, sub.Name)) {
				continue
			}
			path := strings.TrimSpace(prefix + " " + sub.Name)
			if sub.Action != nil || len(sub.Commands) == 0 {
				out = append(out, path)
			}
			walk(path, sub)
		}
	}
	walk("", root)
	return out
}

// resolveCommandPath walks mention ("gs review ci R12") down the command
// tree and returns the path of the deepest command it names ("review
// ci"), or "" when it names none.
func resolveCommandPath(root *cli.Command, mention string) string {
	words := strings.Fields(mention)
	if len(words) == 0 || words[0] != "gs" {
		return ""
	}
	var path []string
	c := root
	for _, w := range words[1:] {
		next := c.Command(w)
		if next == nil || next.Hidden {
			break
		}
		path = append(path, next.Name)
		c = next
	}
	return strings.Join(path, " ")
}

var (
	inlineGS      = regexp.MustCompile("`(gs [^`]+)`")
	headingLine   = regexp.MustCompile(`^#{2,3} (.+)$`)
	headingJoiner = regexp.MustCompile(`\s+and\s+|\s*/\s*|,\s*`)
)

// referenceMentions returns every heading part and inline code span that
// starts with "gs " on the reference pages, outside fenced code blocks.
func referenceMentions(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(docsDir, "*.md"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no docs under %s (err %v)", docsDir, err)
	}
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !isReferencePage(string(b)) {
			continue
		}
		inFence := false
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "```") {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			if m := headingLine.FindStringSubmatch(line); m != nil {
				for _, part := range headingJoiner.Split(m[1], -1) {
					if strings.HasPrefix(part, "gs ") {
						out = append(out, part)
					}
				}
			}
			for _, m := range inlineGS.FindAllStringSubmatch(line, -1) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

// isReferencePage reports whether a doc's frontmatter puts it in the
// reference section.
func isReferencePage(doc string) bool {
	front, _, ok := strings.Cut(strings.TrimPrefix(doc, "---\n"), "\n---")
	if !ok {
		return false
	}
	for _, line := range strings.Split(front, "\n") {
		if strings.TrimSpace(line) == "section: reference" {
			return true
		}
	}
	return false
}
