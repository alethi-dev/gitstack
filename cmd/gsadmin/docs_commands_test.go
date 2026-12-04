package main

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/urfave/cli/v3"
)

// commandsPage is the self-hosting reference that covers gsadmin.
const commandsPage = "marketing/content/docs/32-self-host-commands.md"

// commandExclusions are the gsadmin commands (a group covers every command
// under it) and global flags ("--<flag>") the commands page leaves out on
// purpose, each with the reason.
var commandExclusions = map[string]string{
	// A drill from the move to the storage core: it reads Postgres and the
	// bucket directly and builds a repo from them alone.
	"storage rebuild": "drill",
	// One-time cleanups for data from before a change: review records
	// imported before #253 and chart rows for the days before the
	// contribution chart shipped.
	"repo review-audit":          "legacy",
	"repo prune-invalid-reviews": "legacy",
	"activity backfill":          "legacy",
}

// The commands page must name every gsadmin command newCommand builds, in
// a code span or a code block (`gsadmin <command> ...`), and every global
// flag, apart from commandExclusions; and every gsadmin command it names
// must exist. A group the page names as a whole (the hosted-only plan,
// billing, errors, events and demo) covers the commands under it.
func TestCommandsPageCoversGsadmin(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", commandsPage))
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	root := newCommand()
	named := pageGsadminCommands(page)

	var leaves []string
	var walk func(path string, c *cli.Command)
	walk = func(path string, c *cli.Command) {
		if len(c.Commands) == 0 {
			leaves = append(leaves, path)
			return
		}
		for _, sub := range c.Commands {
			walk(strings.TrimSpace(path+" "+sub.Name), sub)
		}
	}
	walk("", root)

	for _, path := range leaves {
		if named[path] || excludedOrNamedGroup(path, named) {
			continue
		}
		t.Errorf("%s does not name gsadmin %s: add it to the table for its group (`gsadmin %s ...` and what it does), "+
			"or, if a self-host never runs it, add %q to commandExclusions with the reason", commandsPage, path, path, path)
	}
	for _, path := range slices.Sorted(maps.Keys(named)) {
		if !hasCommand(root, path) && path != "help" {
			t.Errorf("%s names `gsadmin %s`, which is not a gsadmin command: remove it or correct the name", commandsPage, path)
		}
	}
	i := strings.Index(page, "\n## gsadmin")
	if i < 0 {
		t.Fatalf("%s has no ## gsadmin section", commandsPage)
	}
	gsadminPart := page[i:]
	for _, f := range root.Flags {
		name := f.Names()[0]
		if strings.Contains(gsadminPart, "`--"+name) {
			if _, ok := commandExclusions["--"+name]; ok {
				t.Errorf("commandExclusions lists --%s, which %s documents: drop it from the list", name, commandsPage)
			}
			continue
		}
		if _, ok := commandExclusions["--"+name]; !ok {
			t.Errorf("%s does not list gsadmin's global flag --%s: add a row for it to the global flags table, "+
				"or add %q to commandExclusions with the reason", commandsPage, name, "--"+name)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(commandExclusions)) {
		if flag, ok := strings.CutPrefix(key, "--"); ok {
			if !slices.ContainsFunc(root.Flags, func(f cli.Flag) bool { return f.Names()[0] == flag }) {
				t.Errorf("commandExclusions lists %s, which is not a gsadmin global flag: drop it from the list", key)
			}
			continue
		}
		switch {
		case !hasCommand(root, key):
			t.Errorf("commandExclusions lists %q, which gsadmin no longer has: drop it from the list", key)
		case named[key]:
			t.Errorf("commandExclusions lists %q, which %s names: drop it from the list", key, commandsPage)
		}
	}
}

// excludedOrNamedGroup reports whether a group above path, or path itself,
// is excluded, or a group above it is named as a whole.
func excludedOrNamedGroup(path string, named map[string]bool) bool {
	if _, ok := commandExclusions[path]; ok {
		return true
	}
	for p, ok := cutLastWord(path); ok; p, ok = cutLastWord(p) {
		if _, ex := commandExclusions[p]; ex || named[p] {
			return true
		}
	}
	return false
}

func cutLastWord(path string) (string, bool) {
	i := strings.LastIndex(path, " ")
	if i < 0 {
		return "", false
	}
	return path[:i], true
}

func hasCommand(root *cli.Command, path string) bool {
	c := root
	for _, word := range strings.Fields(path) {
		i := slices.IndexFunc(c.Commands, func(s *cli.Command) bool { return s.Name == word })
		if i < 0 {
			return false
		}
		c = c.Commands[i]
	}
	return true
}

// pageGsadminCommands is every command the page names as `gsadmin <words>`
// in a code span or at the start of a code block line: the leading words
// up to the first argument or flag.
func pageGsadminCommands(page string) map[string]bool {
	named := map[string]bool{}
	var spans []string
	inFence := false
	for _, line := range strings.Split(page, "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if inFence {
			spans = append(spans, line)
			continue
		}
		for _, m := range codeSpan.FindAllStringSubmatch(line, -1) {
			spans = append(spans, m[1])
		}
	}
	for _, s := range spans {
		rest, ok := strings.CutPrefix(strings.TrimSpace(s), "gsadmin ")
		if !ok {
			continue
		}
		var words []string
		for _, w := range strings.Fields(rest) {
			if !commandWord.MatchString(w) {
				break
			}
			words = append(words, w)
		}
		if len(words) > 0 {
			named[strings.Join(words, " ")] = true
		}
	}
	return named
}

var (
	codeSpan    = regexp.MustCompile("`([^`]+)`")
	commandWord = regexp.MustCompile(`^[a-z][a-z-]*$`)
)
