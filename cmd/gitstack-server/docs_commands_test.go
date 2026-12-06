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

// commandsPage is the self-hosting reference for the server's commands.
const commandsPage = "marketing/content/docs/32-self-host-commands.md"

// commandExclusions are the gitstack-server commands (a group covers every
// command under it) and flags ("<command> --<flag>") the commands page
// leaves out on purpose, each with the reason.
var commandExclusions = map[string]string{
	// Internal: git's hooks, which the server installs itself (the page
	// says so).
	"hook": "internal",
	// Internal: the child process the server evaluates policy.star in.
	"policy-eval": "internal",
	// Development only: refused without GITSTACK_DEV_AUTH=true (the page
	// says so).
	"dev": "dev",
	// The hosted service: checks as a server on Railway.
	"check-config --railway": "hosted",
}

// The commands page must have a "## gitstack-server <command>" section for
// every command newCommand builds, apart from commandExclusions, and a row
// in that section's flag table for each of the command's flags; and it
// must not document a command or flag that no longer exists.
func TestCommandsPageCoversServerCommands(t *testing.T) {
	page, err := os.ReadFile(filepath.Join("..", "..", commandsPage))
	if err != nil {
		t.Fatal(err)
	}
	documented := pageCommandSections(string(page))
	code := map[string][]string{} // command path -> flag names
	var walk func(path string, c *cli.Command)
	walk = func(path string, c *cli.Command) {
		if c.Name == "help" {
			return
		}
		if len(c.Commands) == 0 {
			var flags []string
			for _, f := range c.Flags {
				if name := f.Names()[0]; name != "help" {
					flags = append(flags, name)
				}
			}
			code[path] = flags
			return
		}
		for _, sub := range c.Commands {
			walk(strings.TrimSpace(path+" "+sub.Name), sub)
		}
	}
	walk("", newCommand())

	excluded := func(key string) bool {
		for k := range commandExclusions {
			if key == k || strings.HasPrefix(key, k+" ") {
				return true
			}
		}
		return false
	}
	for _, path := range sortedKeys(code) {
		flags, ok := documented[path]
		if !ok {
			if !excluded(path) {
				t.Errorf("gitstack-server %s has no section in %s: add a \"## gitstack-server %s\" section (what it does, how to run it in compose, a flag table), "+
					"or, if operators never run it, add %q to commandExclusions with the reason", path, commandsPage, path, path)
			}
			continue
		}
		for _, f := range code[path] {
			if !flags[f] && !excluded(path+" --"+f) {
				t.Errorf("gitstack-server %s takes --%s, which its section in %s does not list: add a row for `--%s` to the section's flag table, "+
					"or add %q to commandExclusions with the reason", path, f, commandsPage, f, path+" --"+f)
			}
		}
		for f := range flags {
			if !slices.Contains(code[path], f) {
				t.Errorf("%s lists --%s under gitstack-server %s, which takes no such flag: remove its row", commandsPage, f, path)
			}
		}
	}
	for _, path := range sortedKeys(documented) {
		if _, ok := code[path]; !ok {
			t.Errorf("%s has a section for gitstack-server %s, which is no longer a command: remove the section", commandsPage, path)
		}
	}
	for _, key := range sortedKeys(commandExclusions) {
		path, flag, isFlag := strings.Cut(key, " --")
		known := false
		for p, flags := range code {
			if isFlag && p == path && slices.Contains(flags, flag) || !isFlag && (p == path || strings.HasPrefix(p, path+" ")) {
				known = true
			}
		}
		switch {
		case !known:
			t.Errorf("commandExclusions lists %q, which gitstack-server no longer has: drop it from the list", key)
		case !isFlag && documented[path] != nil, isFlag && documented[path][flag]:
			t.Errorf("commandExclusions lists %q, which %s documents: drop it from the list", key, commandsPage)
		}
	}
}

// pageCommandSections is each "## gitstack-server <command>" section of
// the page, with the flags in its tables' first column.
func pageCommandSections(page string) map[string]map[string]bool {
	sections := map[string]map[string]bool{}
	var cur map[string]bool
	for _, line := range strings.Split(page, "\n") {
		if strings.HasPrefix(line, "#") {
			cur = nil
			if path, ok := strings.CutPrefix(line, "## gitstack-server "); ok {
				cur = map[string]bool{}
				sections[strings.TrimSpace(path)] = cur
			}
			continue
		}
		if cur == nil || !strings.HasPrefix(line, "|") {
			continue
		}
		first := strings.TrimSpace(strings.Split(strings.Trim(line, "|"), "|")[0])
		if m := flagCell.FindStringSubmatch(first); m != nil {
			cur[m[1]] = true
		}
	}
	return sections
}

var flagCell = regexp.MustCompile("^`--([a-z0-9-]+)")
